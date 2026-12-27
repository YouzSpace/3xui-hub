package subscription

// 订阅分发（前置入口）设置的进程内缓存。
//
// 1919 中继监听器与 8080 的 PanelGuard 共用同一份设置：读 site_configs 的 9 个键，
// ttl 内走内存缓存，避免每个订阅请求都查一次库（1919 可能面对大量前置机回源）。
//
// 读失败（表不存在 / 查询出错）时按空表处理、只缓存 relaySettingsErrorTTL 这么短：
// 开机第一秒 schema 可能还没建完，长缓存会让开关迟迟不生效，不缓存又会把日志/数据库打爆。
//
// 并发语义：缓存整体替换、从不原地修改；reloadMu 把真实加载串行化（兼作 single-flight），
// 并发未命中同一个过期缓存只会打一次库。

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// site_configs 里与订阅分发相关的 9 个键（与 admin site.go 的 subscriptionSettingKeys 一致）。
const (
	relayCfgEnabled     = "sub_relay_enabled"
	relayCfgPanel       = "sub_panel_enabled"
	relayCfgPublicURL   = "sub_public_url"
	relayCfgKey         = "sub_relay_key"
	relayCfgListen      = "sub_relay_listen"
	relayCfgTunnelPort  = "sub_relay_tunnel_port"
	relayCfgConnectHost = "sub_relay_tunnel_connect_host"
	relayCfgConnectPort = "sub_relay_tunnel_connect_port"
	relayCfgOriginHost  = "sub_relay_tunnel_origin_host"
)

const (
	// defaultRelayListenAddr 是 sub_relay_listen 缺省时的监听地址。
	defaultRelayListenAddr = "0.0.0.0:1919"
	// defaultRelayTunnelPort 是 sub_relay_tunnel_port 缺省值（gost 服务端端口）。
	defaultRelayTunnelPort = 11919
	// relayKeyBytes 是自动生成的 X-Relay-Key 的随机字节数（hex 后 40 位）。
	relayKeyBytes = 20
	// relaySettingsErrorTTL 是「读库失败」时缓存空结果的时长（别打爆日志/数据库）。
	relaySettingsErrorTTL = 5 * time.Second
	// defaultRelaySettingsTTL 是调用方传的 ttl <= 0 时的兜底缓存时长。
	defaultRelaySettingsTTL = 30 * time.Second
)

// RelaySettings 是订阅分发设置的带缓存读取器。
//
// 所有导出的读取方法都只依赖内存快照：调用方（HTTP 请求路径）不会被数据库延迟拖住；
// 缓存过期后的那次请求承担一次真实加载。
type RelaySettings struct {
	ttl  time.Duration
	load func(context.Context) (map[string]string, error)
	save func(ctx context.Context, key, value string) error
	now  func() time.Time

	// reloadMu 串行化真实加载（并发未命中只打一次库）。
	reloadMu sync.Mutex
	// ensureMu 串行化 EnsureRelayKey 的「读-生成-写」，避免同进程内生成两把密钥互相覆盖。
	ensureMu sync.Mutex

	mu        sync.Mutex
	cache     map[string]string
	expiresAt time.Time
}

// NewRelaySettings 构造生产实现：load/save 都直连 MySQL 的 site_configs。
func NewRelaySettings(db *sql.DB, ttl time.Duration) *RelaySettings {
	return &RelaySettings{
		ttl:  normalizeRelaySettingsTTL(ttl),
		load: relaySettingsLoader(db),
		save: relaySettingsSaver(db),
		now:  time.Now,
	}
}

// NewRelaySettingsWithLoader 构造测试实现：只注入读函数。
//
// 写函数（EnsureRelayKey 用）默认为空 —— 测试可在包内直接给 save 字段赋值，
// 不会误写真实数据库。
func NewRelaySettingsWithLoader(load func(context.Context) (map[string]string, error), ttl time.Duration) *RelaySettings {
	return &RelaySettings{
		ttl:  normalizeRelaySettingsTTL(ttl),
		load: load,
		now:  time.Now,
	}
}

func normalizeRelaySettingsTTL(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		return defaultRelaySettingsTTL
	}
	return ttl
}

// clock 返回当前时刻（测试替换 now 后立即生效）。
func (s *RelaySettings) clock() time.Time {
	if s.now == nil {
		return time.Now()
	}
	return s.now()
}

// Reload 强制刷新缓存并返回最新设置（管理端保存后调用，使新值立即生效）。
func (s *RelaySettings) Reload(ctx context.Context) (map[string]string, error) {
	return s.refresh(ctx, true)
}

// refresh 是读取入口：force=false 时 ttl 内直接命中缓存。
func (s *RelaySettings) refresh(ctx context.Context, force bool) (map[string]string, error) {
	if s == nil {
		return map[string]string{}, errors.New("订阅分发设置未初始化")
	}
	if s.load == nil {
		return map[string]string{}, errors.New("订阅分发设置读取函数未配置")
	}

	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()

	s.mu.Lock()
	if !force && s.cache != nil && s.clock().Before(s.expiresAt) {
		cached := s.cache
		s.mu.Unlock()
		return cached, nil
	}
	s.mu.Unlock()

	loaded, err := s.load(ctx)
	if err != nil {
		// 读失败：回默认值 + 短缓存。这里只返回错误，不写日志 ——
		// 调用方（监督器/门禁）按需记录，避免每个请求刷一行。
		empty := map[string]string{}
		s.store(empty, relaySettingsErrorTTL)
		return empty, fmt.Errorf("读取订阅分发设置失败: %w", err)
	}
	if loaded == nil {
		loaded = map[string]string{}
	}
	s.store(loaded, s.ttl)
	return loaded, nil
}

// store 用新快照整体替换缓存（拷贝一份，调用方后续改动不会污染缓存）。
func (s *RelaySettings) store(values map[string]string, ttl time.Duration) {
	cp := make(map[string]string, len(values))
	for k, v := range values {
		cp[k] = v
	}
	s.mu.Lock()
	s.cache = cp
	s.expiresAt = s.clock().Add(ttl)
	s.mu.Unlock()
}

// mergeCache 在现有快照上合并一个键并顺延 ttl（EnsureRelayKey 写库成功后调用）。
func (s *RelaySettings) mergeCache(key, value string) {
	s.mu.Lock()
	cp := make(map[string]string, len(s.cache)+1)
	for k, v := range s.cache {
		cp[k] = v
	}
	cp[key] = value
	s.cache = cp
	s.expiresAt = s.clock().Add(s.ttl)
	s.mu.Unlock()
}

// Get 返回 key 的值；缺失时返回 def（空串是合法值，不会回落 def）。
func (s *RelaySettings) Get(ctx context.Context, key, def string) string {
	if s == nil {
		return def
	}
	values, _ := s.refresh(ctx, false)
	if v, ok := values[key]; ok {
		return v
	}
	return def
}

// Enabled 对应 sub_relay_enabled == '1'（默认关闭）。
func (s *RelaySettings) Enabled(ctx context.Context) bool {
	return strings.TrimSpace(s.Get(ctx, relayCfgEnabled, "0")) == "1"
}

// PanelEnabled 对应 sub_panel_enabled != '0'（缺省 true：老用户升级后行为不变）。
func (s *RelaySettings) PanelEnabled(ctx context.Context) bool {
	return strings.TrimSpace(s.Get(ctx, relayCfgPanel, "1")) != "0"
}

// ListenAddr 返回 1919 监听地址（缺省 0.0.0.0:1919）。
func (s *RelaySettings) ListenAddr(ctx context.Context) string {
	if v := strings.TrimSpace(s.Get(ctx, relayCfgListen, defaultRelayListenAddr)); v != "" {
		return v
	}
	return defaultRelayListenAddr
}

// RelayKey 返回前置机共享密钥（未配置时为空串）。
func (s *RelaySettings) RelayKey(ctx context.Context) string {
	return strings.TrimSpace(s.Get(ctx, relayCfgKey, ""))
}

// TunnelPort 返回面板本机 gost 服务端监听端口（缺省 11919；非法值回落默认）。
func (s *RelaySettings) TunnelPort(ctx context.Context) int {
	raw := strings.TrimSpace(s.Get(ctx, relayCfgTunnelPort, strconv.Itoa(defaultRelayTunnelPort)))
	return relayTunnelPort(raw, defaultRelayTunnelPort)
}

// TunnelConnectHost 返回前置机回连面板的公网主机（空 = 回退面板 upstreamHost）。
func (s *RelaySettings) TunnelConnectHost(ctx context.Context) string {
	return strings.TrimSpace(s.Get(ctx, relayCfgConnectHost, ""))
}

// TunnelConnectPortRaw 返回前置机回连公网端口的原始配置（空 = 未配置）。
func (s *RelaySettings) TunnelConnectPortRaw(ctx context.Context) string {
	return strings.TrimSpace(s.Get(ctx, relayCfgConnectPort, ""))
}

// TunnelConnectPort 返回前置机回连面板的公网端口（空/非法值回退面板监听端口）。
func (s *RelaySettings) TunnelConnectPort(ctx context.Context) int {
	raw := s.TunnelConnectPortRaw(ctx)
	if raw == "" {
		return s.TunnelPort(ctx)
	}
	port := relayTunnelPort(raw, s.TunnelPort(ctx))
	return port
}

// TunnelOriginHost 返回 CNIX 清单展示用的回源主机（空 = 回退面板 upstreamHost）。
func (s *RelaySettings) TunnelOriginHost(ctx context.Context) string {
	return strings.TrimSpace(s.Get(ctx, relayCfgOriginHost, ""))
}

func relayTunnelPort(raw string, fallback int) int {
	port, err := strconv.Atoi(raw)
	if err != nil || port <= 0 || port > 65535 {
		return fallback
	}
	return port
}

// PublicURL 返回展示给用户的订阅地址（空 = 沿用现状）。
func (s *RelaySettings) PublicURL(ctx context.Context) string {
	return strings.TrimSpace(s.Get(ctx, relayCfgPublicURL, ""))
}

// EnsureRelayKey 确保 sub_relay_key 存在：已有值原样返回，不覆盖；
// 缺失时生成 40 位小写 hex（crypto/rand 20 字节）并 upsert 到 site_configs。
//
// 先强制 Reload 再判断「是否存在」：多实例/多进程同时启动时以库里已有的值为准，
// 只有确实没有才生成。save 失败时返回错误，不把未落库的密钥交给调用方。
func (s *RelaySettings) EnsureRelayKey(ctx context.Context) (string, error) {
	if s == nil {
		return "", errors.New("订阅分发设置未初始化")
	}
	s.ensureMu.Lock()
	defer s.ensureMu.Unlock()

	values, err := s.refresh(ctx, true)
	if err != nil {
		return "", err
	}
	if key := strings.TrimSpace(values[relayCfgKey]); key != "" {
		return key, nil
	}
	if s.save == nil {
		return "", errors.New("订阅分发密钥写入函数未配置")
	}

	buf := make([]byte, relayKeyBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成订阅分发密钥失败: %w", err)
	}
	key := hex.EncodeToString(buf)
	if err := s.save(ctx, relayCfgKey, key); err != nil {
		return "", fmt.Errorf("保存订阅分发密钥失败: %w", err)
	}
	s.mergeCache(relayCfgKey, key)
	return key, nil
}

// relaySettingsLoader 返回生产读函数：一次读全 9 个键（NULL 值视为缺失 → 走默认）。
func relaySettingsLoader(db *sql.DB) func(context.Context) (map[string]string, error) {
	return func(ctx context.Context) (map[string]string, error) {
		if db == nil {
			return nil, errors.New("数据库未初始化")
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()

		rows, err := db.QueryContext(ctx,
			"SELECT `key`, `value` FROM site_configs WHERE `key` IN (?,?,?,?,?,?,?,?,?)",
			relayCfgEnabled, relayCfgPanel, relayCfgPublicURL,
			relayCfgKey, relayCfgListen, relayCfgTunnelPort,
			relayCfgConnectHost, relayCfgConnectPort, relayCfgOriginHost)
		if err != nil {
			return nil, fmt.Errorf("查询 site_configs 失败: %w", err)
		}
		defer rows.Close()

		out := map[string]string{}
		for rows.Next() {
			var (
				key   string
				value sql.NullString
			)
			if err := rows.Scan(&key, &value); err != nil {
				return nil, fmt.Errorf("扫描 site_configs 失败: %w", err)
			}
			if !value.Valid {
				continue
			}
			out[key] = value.String
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("遍历 site_configs 失败: %w", err)
		}
		return out, nil
	}
}

// relaySettingsSaver 返回生产写函数：upsert 单个键。
//
// upsert 语法（MySQL 官方文档）：`ON DUPLICATE KEY UPDATE value=VALUES(value)` 在
// 8.0 / 9.x 均可用（9.x 只是提示 VALUES() 写法后续会移除，当前仍生效）。
// site_configs 的 `key` 上有唯一索引，故按 key 命中重复行。
func relaySettingsSaver(db *sql.DB) func(context.Context, string, string) error {
	return func(ctx context.Context, key, value string) error {
		if db == nil {
			return errors.New("数据库未初始化")
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()

		_, err := db.ExecContext(ctx,
			"INSERT INTO site_configs (`key`,value,created_at,updated_at) VALUES(?,?,NOW(),NOW()) "+
				"ON DUPLICATE KEY UPDATE value=VALUES(value), updated_at=NOW()", key, value)
		if err != nil {
			return fmt.Errorf("写入 site_configs(%s) 失败: %w", key, err)
		}
		return nil
	}
}
