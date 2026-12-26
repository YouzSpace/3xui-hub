package admin

// 订阅分发（前置入口）管理端 B2：设置读写、前置机 CRUD、安装命令、删除。
//
// 背景：面板域名被墙后，用户可以用自己买的前置机（一台装 nginx 的机器）回源到
// 面板 1919 端口拉订阅。面板只负责「生成安装命令 / 记录前置机 / 探测在线」，
// 不碰那台机器（见 docs/sub-relay-design.md）。
//
// 本文件只做管理端 + 数据访问；探测在 sub_relay_probe.go，安装脚本渲染在
// sub_relay_script.go。表 sub_relays 由 cmd/server/schema.go 的 ensureSchema 建好。
//
// 与既有 admin 域的区别：这里用独立的 SubRelayDomain（而不是 Handler 的方法），
// 依赖显式注入，测试可以不连数据库（SubRelayStore 接口 + NewSubRelayDomainWithStore）。

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"controlhub-server/internal/httpx"
	"controlhub-server/internal/subscription"

	"github.com/gin-gonic/gin"
	"github.com/go-sql-driver/mysql"
)

// 前置机模式 / 状态 / 配置版本：与 sub_relays 表注释和前端保持一致。
const (
	subRelayModeDirect    = "direct"
	subRelayModeTunnel    = "tunnel"
	subRelayStatusNew     = "unknown"
	subRelayStatusOnline  = "online"
	subRelayStatusOffline = "offline"

	// subRelayConfigVersion 是本版安装脚本的能力版本：探测到的 X-Relay-Config
	// 与它不一致时前端标「已过期」（旧脚本没有隧道转发等新规则）。
	subRelayConfigVersion = "v1"

	// subRelayDefaultPort 是新增前置机不传 port 时的对外端口（域名 + 证书场景）。
	subRelayDefaultPort = 443
	// subRelayDefaultListenPort 是 panel 1919 的兜底端口（解析 sub_relay_listen 失败时用）。
	subRelayDefaultListenPort = 1919
	// subRelayTokenBytes 是安装 token 的随机字节数（hex 后 40 位，与共享密钥同长）。
	subRelayTokenBytes = 20
	// subRelayMaxAddrLen / subRelayMaxNoteLen 对齐表结构 varchar(128)。
	subRelayMaxAddrLen = 128
	subRelayMaxNoteLen = 128
)

// subRelaySettingKeys 是 PUT /sub-relay-settings 的白名单（顺序即 GET 输出顺序）。
// 与 subscription 包 relay_settings.go 的 6 个键、site.go 的 subscriptionSettingKeys 一致。
var subRelaySettingKeys = []string{
	"sub_relay_enabled", "sub_panel_enabled", "sub_public_url",
	"sub_relay_key", "sub_relay_listen", "sub_relay_tunnel_port",
}

// errSubRelayAddrExists 是 addr 唯一键冲突的业务错误（SQL 1062 翻译而来）。
var errSubRelayAddrExists = errors.New("该地址已存在")

// SubRelay 是 sub_relays 表的一行。
type SubRelay struct {
	ID            int64
	Addr          string
	Mode          string
	Port          int
	Note          string
	Status        string
	ConfigVersion string
	InstallToken  string
	LastCheckAt   *time.Time
	LastError     string
	CreatedAt     *time.Time
	UpdatedAt     *time.Time
}

// SubRelayStore 是本域对 sub_relays 的全部数据库依赖。
type SubRelayStore interface {
	List(ctx context.Context) ([]SubRelay, error)
	Get(ctx context.Context, id int64) (*SubRelay, error)
	GetByToken(ctx context.Context, token string) (*SubRelay, error)
	Create(ctx context.Context, row SubRelay, now time.Time) (int64, error)
	UpdateInstallToken(ctx context.Context, id int64, token string, now time.Time) error
	UpdateProbe(ctx context.Context, id int64, status, configVersion string, lastError string, checkedAt time.Time) error
	Delete(ctx context.Context, id int64) error
}

// SubRelayProbe 是一次探测的结果（POST /sub-relays/:id/probe 的 data）。
type SubRelayProbe struct {
	Status        string `json:"status"`
	ConfigVersion string `json:"config_version"`
	LatencyMS     int64  `json:"latency_ms"`
	Error         string `json:"error"`
}

// SubRelayDeps 是装配本域的依赖清单。
type SubRelayDeps struct {
	DB                *sql.DB
	Settings          *subscription.RelaySettings
	AssetRoot         string // assets/ 目录（模板在 <AssetRoot>/sub-relay-install.sh.tmpl）
	PanelURL          string // 面板公网地址（main 传 APP_URL）；空则按请求推断
	RelayUpstreamHost string // 直连模式上游主机；空则取 PanelURL 主机名
	Logger            *log.Logger
	Now               func() time.Time
	HTTPClient        *http.Client // 空则 5s 超时
}

// subRelayConfigStore 是 site_configs 的最小读写依赖（生产用 admin.NewSQLStore(db)）。
//
// 刻意不复用 RateLimitStore 等具名接口：本域只需要这两个方法，测试写 20 行 fake 就够，
// 不会因为别的域给接口加方法而被迫改测试。
type subRelayConfigStore interface {
	SiteConfigMany(ctx context.Context, keys []string) (map[string]string, error)
	SiteConfigSetMany(ctx context.Context, kv []KV) error
}

// SubRelayDomain 是订阅分发域的管理端 HTTP 入口。
type SubRelayDomain struct {
	store    SubRelayStore
	settings *subscription.RelaySettings
	cfgStore subRelayConfigStore

	assetRoot         string
	panelURL          string
	relayUpstreamHost string

	logger     *log.Logger
	now        func() time.Time
	httpClient *http.Client
}

// NewSubRelayDomain 组装生产实现：内部建 sub_relays 的 SQL store 与 site_configs 读写。
// DB 为空直接 panic —— 前置机列表是管理端页面，静默空列表比报错更难查。
func NewSubRelayDomain(d SubRelayDeps) *SubRelayDomain {
	if d.DB == nil {
		panic("admin: SubRelayDeps.DB 不能为空")
	}
	return newSubRelayDomain(d, newSubRelaySQLStore(d.DB), NewSQLStore(d.DB))
}

// NewSubRelayDomainWithStore 组装测试实现：只注入 SubRelayStore，不建 SQL store。
// DB 非空时仍会构造 site_configs 读写（设置类测试可以连库）。
func NewSubRelayDomainWithStore(d SubRelayDeps, store SubRelayStore) *SubRelayDomain {
	if store == nil {
		panic("admin: SubRelayStore 不能为空")
	}
	var cfg subRelayConfigStore
	if d.DB != nil {
		cfg = NewSQLStore(d.DB)
	}
	return newSubRelayDomain(d, store, cfg)
}

func newSubRelayDomain(d SubRelayDeps, store SubRelayStore, cfg subRelayConfigStore) *SubRelayDomain {
	settings := d.Settings
	if settings == nil && d.DB != nil {
		// 未显式接线时自建一份（5 秒 TTL 与 routes.go 的监听器一致）：
		// 单实例下多份缓存最多让设置晚 5 秒生效，不会读到不同的值。
		settings = subscription.NewRelaySettings(d.DB, 5*time.Second)
	}
	now := d.Now
	if now == nil {
		now = time.Now
	}
	logger := d.Logger
	if logger == nil {
		logger = log.Default()
	}
	client := d.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	return &SubRelayDomain{
		store:             store,
		settings:          settings,
		cfgStore:          cfg,
		assetRoot:         d.AssetRoot,
		panelURL:          d.PanelURL,
		relayUpstreamHost: d.RelayUpstreamHost,
		logger:            logger,
		now:               now,
		httpClient:        client,
	}
}

// Register 挂管理端路由（由调用方套 /admin-api 前缀与 AdminAuth 中间件）。
func (d *SubRelayDomain) Register(r gin.IRouter) {
	r.GET("/sub-relay-settings", d.showSettings)
	r.PUT("/sub-relay-settings", d.updateSettings)
	r.GET("/sub-relays", d.listRelays)
	r.POST("/sub-relays", d.createRelay)
	r.GET("/sub-relays/:id/command", d.relayCommand)
	r.POST("/sub-relays/:id/probe", d.probeRelay)
	r.DELETE("/sub-relays/:id", d.deleteRelay)
}

// ---- 响应封装（与 DomainsDomain 同口径）----

func (d *SubRelayDomain) success(c *gin.Context, data any, msg ...string) {
	m := "ok"
	if len(msg) > 0 && msg[0] != "" {
		m = msg[0]
	}
	writeJSON(c, phpEncode(jo("code", 0, "msg", m, "data", data)))
}

func (d *SubRelayDomain) fail(c *gin.Context, msg string, code int) {
	writeJSONStatus(c, phpEncode(jo("code", code, "msg", msg, "data", nil)), code)
}

func (d *SubRelayDomain) failServer(c *gin.Context, what string, err error) {
	d.logger.Printf("admin %s 失败: %v", what, err)
	c.Set(httpx.OpLogErrorKey, what+": "+err.Error())
	d.fail(c, "服务器错误", 500)
}

func (d *SubRelayDomain) clock() time.Time {
	if d.now == nil {
		return time.Now()
	}
	return d.now()
}

// ---- 设置读写 ----

// showSettings 返回 6 个设置键的生效值（缺省值在读取方兜底）。
func (d *SubRelayDomain) showSettings(c *gin.Context) {
	d.success(c, d.settingsPayload(ctxOf(c)))
}

func (d *SubRelayDomain) settingsPayload(ctx context.Context) *jsObj {
	enabled, panel, publicURL, key := "0", "1", "", ""
	listen, tunnelPort := "0.0.0.0:1919", "11919"

	if d.settings != nil {
		// 先确保共享密钥存在：GET 是管理员第一次打开页面的入口，
		// 这里生成一次后安装命令/安装脚本都能直接用。失败只记日志，不影响其它键。
		if k, err := d.settings.EnsureRelayKey(ctx); err != nil {
			d.logger.Printf("admin 生成订阅分发密钥失败: %v", err)
		} else {
			key = k
		}
		if key == "" {
			key = d.settings.RelayKey(ctx)
		}
		if d.settings.Enabled(ctx) {
			enabled = "1"
		}
		if !d.settings.PanelEnabled(ctx) {
			panel = "0"
		}
		publicURL = d.settings.PublicURL(ctx)
		listen = d.settings.ListenAddr(ctx)
		tunnelPort = strconv.Itoa(d.settings.TunnelPort(ctx))
	}

	return jo(
		"sub_relay_enabled", enabled,
		"sub_panel_enabled", panel,
		"sub_public_url", publicURL,
		"sub_relay_key", key,
		"sub_relay_listen", listen,
		"sub_relay_tunnel_port", tunnelPort,
	)
}

// updateSettings 只认 6 个白名单键：开关存 '1'/'0'，其余按校验后的字符串存。
//
// 保存成功后 Settings.Reload 让 1919 监听器/8080 门禁立即看到新值（它们各自 5 秒 TTL，
// 强刷一次避免「保存了但还要等几秒」的错觉）。
func (d *SubRelayDomain) updateSettings(c *gin.Context) {
	input := jsonInput(c)
	values := make(map[string]string, len(subRelaySettingKeys))

	// 两个开关：只接受 bool / 0 / 1 / "0" / "1"（前端传字符串，兼容 JSON 布尔）。
	for _, key := range []string{"sub_relay_enabled", "sub_panel_enabled"} {
		raw, present := input[key]
		if !present {
			continue
		}
		v, ok := subRelayToggleValue(raw)
		if !ok {
			d.fail(c, key+" 只接受 0 或 1", 400)
			return
		}
		values[key] = v
	}

	// 对外展示地址：空（清空）或 http(s):// 开头。
	if raw, present := input["sub_public_url"]; present {
		v := ""
		if raw != nil {
			s, ok := inputString(raw)
			if !ok {
				d.fail(c, "订阅展示地址格式不正确", 400)
				return
			}
			v = strings.TrimSpace(s)
		}
		if !subRelayPublicURLValid(v) {
			d.fail(c, "订阅展示地址必须以 http:// 或 https:// 开头", 400)
			return
		}
		values["sub_public_url"] = v
	}

	// 共享密钥：不传或空 = 不改（前端整包 PUT 时可能带空串）。
	if raw, present := input["sub_relay_key"]; present && raw != nil {
		v := strings.TrimSpace(phpScalarString(raw))
		if v != "" {
			if !subRelayKeyValid(v) {
				d.fail(c, "共享密钥长度必须为 8 ~ 64，且只能包含字母、数字和 . _ ~ -", 400)
				return
			}
			values["sub_relay_key"] = v
		}
	}

	// 1919 监听地址：必须是 host:port（host 允许为空 = 全部地址）。
	if raw, present := input["sub_relay_listen"]; present {
		if raw == nil {
			d.fail(c, "监听地址必须是 host:port", 400)
			return
		}
		v, ok := subRelayListenValue(phpScalarString(raw))
		if !ok {
			d.fail(c, "监听地址必须是 host:port（端口 1 ~ 65535）", 400)
			return
		}
		values["sub_relay_listen"] = v
	}

	// 隧道端口：1 ~ 65535 的整数（接受数字或数字字符串）。
	if raw, present := input["sub_relay_tunnel_port"]; present {
		if raw == nil {
			d.fail(c, "隧道端口必须在 1 ~ 65535 之间", 400)
			return
		}
		n := inputInt(raw)
		if n < 1 || n > 65535 {
			d.fail(c, "隧道端口必须在 1 ~ 65535 之间", 400)
			return
		}
		values["sub_relay_tunnel_port"] = strconv.FormatInt(n, 10)
	}

	kvs := make([]KV, 0, len(values))
	for _, key := range subRelaySettingKeys {
		v, ok := values[key]
		if !ok {
			continue
		}
		val := v
		kvs = append(kvs, KV{Key: key, Value: &val})
	}

	if len(kvs) > 0 {
		if d.cfgStore == nil {
			d.failServer(c, "保存订阅分发设置", errors.New("site_configs 读写未配置"))
			return
		}
		if err := d.cfgStore.SiteConfigSetMany(ctxOf(c), kvs); err != nil {
			d.failServer(c, "保存订阅分发设置", err)
			return
		}
	}
	if d.settings != nil {
		if _, err := d.settings.Reload(ctxOf(c)); err != nil {
			// 保存已经落库，Reload 失败只影响本进程的即时生效；下次 TTL 过期会自然刷新。
			d.logger.Printf("admin 保存后刷新订阅分发设置失败: %v", err)
		}
	}
	d.showSettings(c)
}

// subRelayToggleValue 把输入规整成 '1'/'0'；非法返回 false。
func subRelayToggleValue(raw any) (string, bool) {
	switch t := raw.(type) {
	case bool:
		if t {
			return "1", true
		}
		return "0", true
	case jsonNumber:
		switch string(t) {
		case "1":
			return "1", true
		case "0":
			return "0", true
		}
		return "", false
	case string:
		switch phpTrimSpaceOnly(t) {
		case "1":
			return "1", true
		case "0":
			return "0", true
		}
		return "", false
	}
	return "", false
}

// subRelayPublicURLValid 空值合法（= 沿用面板域名）；否则必须是 http(s) URL。
func subRelayPublicURLValid(v string) bool {
	if v == "" {
		return true
	}
	lower := strings.ToLower(v)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

// subRelayKeyValid 共享密钥只允许 URL 安全字符：它会被写进 nginx 头与 shell 脚本，
// 放开引号/$/分号会让安装脚本或 nginx 配置直接坏掉。
func subRelayKeyValid(key string) bool {
	if len(key) < 8 || len(key) > 64 {
		return false
	}
	for _, r := range key {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '_', r == '~', r == '-':
		default:
			return false
		}
	}
	return true
}

// subRelayListenValue 校验并规整 host:port。
func subRelayListenValue(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\n\r") {
		return "", false
	}
	_, port, err := net.SplitHostPort(s)
	if err != nil {
		return "", false
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", false
	}
	return s, true
}

// ---- 前置机列表 / 新增 / 命令 / 删除 ----

// listRelays 对齐 GET /sub-relays（按 id 升序）。
func (d *SubRelayDomain) listRelays(c *gin.Context) {
	rows, err := d.store.List(ctxOf(c))
	if err != nil {
		d.failServer(c, "查询前置机列表", err)
		return
	}
	items := make(jsArr, 0, len(rows))
	for i := range rows {
		items = append(items, subRelayPresent(&rows[i]))
	}
	d.success(c, jo("items", items))
}

// subRelayPresent 输出一行（last_check_at 用 RFC3339，前端按 ISO 解析）。
func subRelayPresent(row *SubRelay) *jsObj {
	status := row.Status
	if status == "" {
		status = subRelayStatusNew
	}
	return jo(
		"id", row.ID,
		"addr", row.Addr,
		"mode", row.Mode,
		"port", row.Port,
		"note", row.Note,
		"status", status,
		"config_version", row.ConfigVersion,
		"last_check_at", subRelayTimeISO(row.LastCheckAt),
		"last_error", row.LastError,
	)
}

func subRelayTimeISO(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(time.RFC3339)
}

// createRelay 对齐 POST /sub-relays。
func (d *SubRelayDomain) createRelay(c *gin.Context) {
	input := jsonInput(c)

	addrRaw, _ := inputString(input["addr"])
	addr := strings.TrimSpace(addrRaw)
	if addr == "" {
		d.fail(c, "请填写前置机地址", 400)
		return
	}
	if len(addr) > subRelayMaxAddrLen {
		d.fail(c, "地址不能超过 128 个字符", 400)
		return
	}
	// 地址只接受 IP / 域名：端口单独字段，带 scheme/路径/冒号的一律拒绝。
	if strings.Contains(addr, "://") || strings.ContainsAny(addr, "/:") || !subRelayAddrCharsetValid(addr) {
		d.fail(c, "地址只填 IP 或域名（不要带 http://、路径或端口）", 400)
		return
	}

	mode := subRelayModeDirect
	if raw, present := input["mode"]; present && raw != nil {
		mode = strings.TrimSpace(phpScalarString(raw))
	}
	if mode != subRelayModeDirect && mode != subRelayModeTunnel {
		d.fail(c, "模式只支持 direct 或 tunnel", 400)
		return
	}

	port := subRelayDefaultPort
	if raw, present := input["port"]; present && raw != nil {
		port = int(inputInt(raw))
		if port < 1 || port > 65535 {
			d.fail(c, "端口必须在 1 ~ 65535 之间", 400)
			return
		}
	}

	note := ""
	if raw, present := input["note"]; present && raw != nil {
		s, ok := inputString(raw)
		if !ok {
			d.fail(c, "备注格式不正确", 400)
			return
		}
		note = strings.TrimSpace(s)
		if phpMbStrlen(note) > subRelayMaxNoteLen {
			d.fail(c, "备注不能超过 128 个字符", 400)
			return
		}
	}

	token, err := subRelayNewToken()
	if err != nil {
		d.failServer(c, "生成安装 token", err)
		return
	}

	row := SubRelay{
		Addr:         addr,
		Mode:         mode,
		Port:         port,
		Note:         note,
		Status:       subRelayStatusNew,
		InstallToken: token,
	}
	id, err := d.store.Create(ctxOf(c), row, d.clock())
	if err != nil {
		if errors.Is(err, errSubRelayAddrExists) {
			d.fail(c, "该地址已存在", 400)
			return
		}
		d.failServer(c, "新增前置机", err)
		return
	}
	d.success(c, jo("id", id, "install_token", token), "添加成功")
}

// subRelayAddrCharsetValid 限制地址字符集：地址会进 nginx 配置文件名与证书域名，
// 放开空白/引号/$ 会破坏生成的安装脚本。
func subRelayAddrCharsetValid(addr string) bool {
	for _, r := range addr {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// relayCommand 对齐 GET /sub-relays/:id/command：token 为空时现生成并落库。
func (d *SubRelayDomain) relayCommand(c *gin.Context) {
	row, ok := d.loadRelay(c)
	if !ok {
		return
	}
	token := row.InstallToken
	if token == "" {
		fresh, err := subRelayNewToken()
		if err != nil {
			d.failServer(c, "生成安装 token", err)
			return
		}
		if err := d.store.UpdateInstallToken(ctxOf(c), row.ID, fresh, d.clock()); err != nil {
			d.failServer(c, "保存安装 token", err)
			return
		}
		token = fresh
	}
	command := "curl -fsSL " + d.panelBase(c) + "/sub-relay/install.sh?t=" + token + " | sudo bash"
	d.success(c, jo("install_command", command, "install_token", token))
}

// deleteRelay 对齐 DELETE /sub-relays/:id。
func (d *SubRelayDomain) deleteRelay(c *gin.Context) {
	row, ok := d.loadRelay(c)
	if !ok {
		return
	}
	if err := d.store.Delete(ctxOf(c), row.ID); err != nil {
		d.failServer(c, "删除前置机", err)
		return
	}
	d.success(c, nil, "已删除")
}

// loadRelay 按路由参数取一行；非数字 / 不存在 → 404。
func (d *SubRelayDomain) loadRelay(c *gin.Context) (*SubRelay, bool) {
	id, ok := parseUint(c.Param("id"))
	if !ok {
		d.fail(c, "前置机不存在", 404)
		return nil, false
	}
	row, err := d.store.Get(ctxOf(c), int64(id))
	if err != nil {
		if NoRows(err) {
			d.fail(c, "前置机不存在", 404)
			return nil, false
		}
		d.failServer(c, "查询前置机", err)
		return nil, false
	}
	if row == nil {
		d.fail(c, "前置机不存在", 404)
		return nil, false
	}
	return row, true
}

// panelBase 返回安装命令里的面板地址：配置了 PanelURL 就用它，否则按请求推断。
func (d *SubRelayDomain) panelBase(c *gin.Context) string {
	if base := strings.TrimRight(strings.TrimSpace(d.panelURL), "/"); base != "" {
		return base
	}
	proto := "http"
	if v := strings.TrimSpace(c.GetHeader("X-Forwarded-Proto")); v != "" {
		if i := strings.IndexByte(v, ','); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		if p := strings.ToLower(v); p == "http" || p == "https" {
			proto = p
		}
	}
	host := strings.TrimSpace(c.Request.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	return proto + "://" + host
}

// subRelayNewToken 生成 40 位小写 hex 安装 token。
func subRelayNewToken() (string, error) {
	buf := make([]byte, subRelayTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成安装 token 失败: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// ---- SQL store ----

// newSubRelaySQLStore 用已有连接池构造 SubRelayStore。
func newSubRelaySQLStore(db *sql.DB) SubRelayStore {
	return &subRelaySQLStore{db: db}
}

type subRelaySQLStore struct {
	db *sql.DB
}

const subRelaySelectColumns = `id, addr, mode, port, note, status, config_version, install_token, ` +
	`last_check_at, last_error, created_at, updated_at`

func scanSubRelayRow(row interface{ Scan(...any) error }) (*SubRelay, error) {
	var (
		r         SubRelay
		note      sql.NullString
		cfgVer    sql.NullString
		token     sql.NullString
		lastErr   sql.NullString
		lastCheck sql.NullTime
		createdAt sql.NullTime
		updatedAt sql.NullTime
	)
	if err := row.Scan(&r.ID, &r.Addr, &r.Mode, &r.Port, &note, &r.Status,
		&cfgVer, &token, &lastCheck, &lastErr, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	r.Note = note.String
	r.ConfigVersion = cfgVer.String
	r.InstallToken = token.String
	r.LastError = lastErr.String
	r.LastCheckAt = nullTimePtr(lastCheck)
	r.CreatedAt = nullTimePtr(createdAt)
	r.UpdatedAt = nullTimePtr(updatedAt)
	return &r, nil
}

func (s *subRelaySQLStore) List(ctx context.Context) ([]SubRelay, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+subRelaySelectColumns+" FROM sub_relays ORDER BY id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SubRelay
	for rows.Next() {
		row, err := scanSubRelayRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *row)
	}
	return out, rows.Err()
}

func (s *subRelaySQLStore) Get(ctx context.Context, id int64) (*SubRelay, error) {
	return scanSubRelayRow(s.db.QueryRowContext(ctx,
		"SELECT "+subRelaySelectColumns+" FROM sub_relays WHERE id = ?", id))
}

func (s *subRelaySQLStore) GetByToken(ctx context.Context, token string) (*SubRelay, error) {
	return scanSubRelayRow(s.db.QueryRowContext(ctx,
		"SELECT "+subRelaySelectColumns+" FROM sub_relays WHERE install_token = ? LIMIT 1", token))
}

func (s *subRelaySQLStore) Create(ctx context.Context, row SubRelay, now time.Time) (int64, error) {
	status := row.Status
	if status == "" {
		status = subRelayStatusNew
	}
	res, err := s.db.ExecContext(ctx,
		"INSERT INTO sub_relays (addr, mode, port, note, status, config_version, install_token, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
		row.Addr, row.Mode, row.Port, subRelayNullString(row.Note), status,
		subRelayNullString(row.ConfigVersion), subRelayNullString(row.InstallToken),
		now.UTC().Truncate(time.Second), now.UTC().Truncate(time.Second))
	if err != nil {
		// 表上 addr 有唯一索引：并发下先查再插也会漏，最终以 1062 为准。
		if subRelayDuplicateKey(err) {
			return 0, errSubRelayAddrExists
		}
		return 0, err
	}
	return res.LastInsertId()
}

func (s *subRelaySQLStore) UpdateInstallToken(ctx context.Context, id int64, token string, now time.Time) error {
	_, err := s.db.ExecContext(ctx,
		"UPDATE sub_relays SET install_token = ?, updated_at = ? WHERE id = ?",
		token, now.UTC().Truncate(time.Second), id)
	return err
}

func (s *subRelaySQLStore) UpdateProbe(ctx context.Context, id int64, status, configVersion, lastError string, checkedAt time.Time) error {
	check := checkedAt.UTC().Truncate(time.Second)
	_, err := s.db.ExecContext(ctx,
		"UPDATE sub_relays SET status = ?, config_version = ?, last_error = ?, last_check_at = ?, updated_at = ? WHERE id = ?",
		status, subRelayNullString(configVersion), subRelayNullString(lastError), check, check, id)
	return err
}

func (s *subRelaySQLStore) Delete(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sub_relays WHERE id = ?", id)
	return err
}

// subRelayNullString 空串写 NULL（note/config_version/install_token/last_error 都可空）。
func subRelayNullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// subRelayDuplicateKey 判定 MySQL 唯一键冲突（error 1062）。
func subRelayDuplicateKey(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1062
}
