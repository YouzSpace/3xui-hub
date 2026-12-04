package task

// REALITY 死目标自动切备用（xray:reality-failover，issue #174-A）。
//
// 背景：REALITY 入站的 realitySettings.dest 写死一个外部站，目标一挂，所有基于它的
// 入站握手全部失败，面板只能等每日巡检报警。这里按 3x-ui 的「tested spare」思路补齐：
//
//  1. 每次探测所有启用 REALITY 入站当前的 dest；
//  2. 连续失败达到阈值（默认 3 次，site_configs 可调）后，从该入站的
//     realitySettings.targetSpares 里按顺序挑第一个「当前探测通过」的备用目标；
//  3. 切换 = 改 stream_settings.realitySettings.dest + bump 节点 config_version
//     + 写 operation_logs（type=system，action=reality-failover，写明 from/to）；
//  4. 主目标恢复后**默认不自动切回**；站点配置开关 + 冷却时间（默认关 / 30 分钟）。
//
// 失败计数与切换记录都按入站维度存内存（进程重启清零，需求明确允许），不新建表。
// 探测函数在 CommandDeps.ProbeRealityTarget 上是可替换的接缝：单测用桩，不连外网。

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

// ── 配置键（site_configs；缺省值即需求默认）──

const (
	// realityFailoverThresholdKey 是「连续失败多少次才切换」。
	realityFailoverThresholdKey = "reality_failover_fail_threshold"
	// realityFailoverFailbackKey 是「主目标恢复后是否自动切回」，默认关。
	realityFailoverFailbackKey = "reality_failover_failback_enabled"
	// realityFailoverCooldownKey 是切换后的冷却时间（分钟），默认 30。
	realityFailoverCooldownKey = "reality_failover_cooldown_minutes"

	defaultRealityFailoverThreshold      = 3
	defaultRealityFailoverCooldownMinute = 30
	// realityFailoverAlertDedupe 是「备用全不可用」告警的同文案去重窗口。
	realityFailoverAlertDedupe = time.Hour
)

// 评估结果的动作。
const (
	realityFailoverNone     = "none"
	realityFailoverSwitch   = "switch"
	realityFailoverFailback = "failback"
	realityFailoverWarn     = "warn"
)

// realitySpare 是一条备用目标（realitySettings.targetSpares 元素）。
type realitySpare struct {
	Dest       string
	ServerName string
}

// realityFailoverConfig 是本次运行的配置快照。
type realityFailoverConfig struct {
	// Threshold 是连续失败阈值（<=0 时按默认 3）。
	Threshold int
	// FailbackEnabled 为真才在主目标恢复后自动切回。
	FailbackEnabled bool
	// Cooldown 是切换后的冷却时间（<=0 时按默认 30 分钟）。
	Cooldown time.Duration
}

// effective 补齐非法配置为默认值。
func (c realityFailoverConfig) effective() realityFailoverConfig {
	if c.Threshold <= 0 {
		c.Threshold = defaultRealityFailoverThreshold
	}
	if c.Cooldown <= 0 {
		c.Cooldown = defaultRealityFailoverCooldownMinute * time.Minute
	}
	return c
}

// realityProbeFunc 探测一条 dest 是否可用（TCP + TLS 握手）；返回 nil 表示可用。
type realityProbeFunc func(dest string) error

// realityFailoverTarget 是一条待评估的 REALITY 入站。
type realityFailoverTarget struct {
	NodeID   int64
	InboundID int64
	NodeName string
	Tag      string
	// Dest 是库里的当前目标；备用切换后这里就是备用目标。
	Dest        string
	ServerNames []string
	Spares      []realitySpare
	// streamSettings 是原始 JSON，切换时整体重写（保持其它字段不动）。
	streamSettings string
}

// key 返回内存状态的键（入站维度）。
func (t realityFailoverTarget) key() string {
	return fmt.Sprintf("node#%d/inbound#%d", t.NodeID, t.InboundID)
}

// realityFailoverOutcome 是一次评估的决定。
type realityFailoverOutcome struct {
	// Action 取 realityFailoverNone / Switch / Failback / Warn。
	Action string
	// From / To 是切换前后的目标（from → to）。
	From string
	To   string
	// SetServerNames 为真时把 NewServerNames 写进 realitySettings.serverNames。
	SetServerNames bool
	NewServerNames []string
	// Reason 是给人看的原因（未达阈值 / 冷却期 / 备用全不可用）。
	Reason string
}

// switched 判断本次评估是否改动了目标。
func (o realityFailoverOutcome) switched() bool {
	return o.Action == realityFailoverSwitch || o.Action == realityFailoverFailback
}

// realityFailoverOrigin 记录入站切换前的原始目标（切回用）。
type realityFailoverOrigin struct {
	// Dest / ServerNames 是切换前的原始配置。
	Dest        string
	ServerNames []string
	// Switched 为真表示当前 dest 是备用目标。
	Switched bool
	// SwitchedAt 是最近一次切换时间（冷却判定用）。
	SwitchedAt time.Time
}

// realityFailoverStore 是跨轮次保留的内存状态（失败计数 / 原始目标 / 冷却）。
type realityFailoverStore struct {
	mu       sync.Mutex
	failures map[string]int
	origins  map[string]realityFailoverOrigin
}

func newRealityFailoverState() *realityFailoverStore {
	return &realityFailoverStore{
		failures: map[string]int{},
		origins:  map[string]realityFailoverOrigin{},
	}
}

// state 惰性构造命令运行器的内存状态（NewCommandRunner 直接构造时也能用）。
func (r *commandRunner) state() *realityFailoverStore {
	r.realityStateOnce.Do(func() {
		if r.deps.RealityFailoverState != nil {
			r.realityState = r.deps.RealityFailoverState
			return
		}
		r.realityState = newRealityFailoverState()
	})
	return r.realityState
}

// evaluate 对一条入站做一次评估（纯逻辑 + 内存状态，不碰数据库）。
//
// 判定顺序：
//  1. 已切到备用时，先看主目标是否恢复（仅开关开启且冷却已过才切回）；
//  2. 当前目标探测通过 → 失败计数清零；
//  3. 当前目标失败 → 计数 +1；未达阈值不做动作；
//  4. 达阈值后：冷却期内不切换；否则按顺序挑第一个探测通过的备用；
//  5. 没有可用备用 → 动作 Warn（调用方落告警日志）。
func (s *realityFailoverStore) evaluate(
	t realityFailoverTarget,
	probe realityProbeFunc,
	cfg realityFailoverConfig,
	now time.Time,
) realityFailoverOutcome {
	cfg = cfg.effective()
	s.mu.Lock()
	defer s.mu.Unlock()

	key := t.key()
	orig, seen := s.origins[key]
	if !seen {
		orig = realityFailoverOrigin{Dest: t.Dest, ServerNames: t.ServerNames}
	}

	if orig.Switched {
		// 主目标恢复 → 自动切回（开关 + 冷却都满足时）。
		if cfg.FailbackEnabled && !withinCooldown(orig.SwitchedAt, now, cfg.Cooldown) {
			if err := probe(orig.Dest); err == nil {
				s.failures[key] = 0
				s.origins[key] = realityFailoverOrigin{Dest: orig.Dest, ServerNames: orig.ServerNames}
				return realityFailoverOutcome{
					Action:         realityFailoverFailback,
					From:           t.Dest,
					To:             orig.Dest,
					SetServerNames: true,
					NewServerNames: orig.ServerNames,
				}
			}
		}
		// 当前备用仍可用 → 不动作。
		if err := probe(t.Dest); err == nil {
			s.failures[key] = 0
			return realityFailoverOutcome{Action: realityFailoverNone}
		}
		// 当前备用也挂了：计失败，冷却外再挑下一个备用。
		count := s.failures[key] + 1
		s.failures[key] = count
		if count < cfg.Threshold {
			return realityFailoverOutcome{
				Action: realityFailoverNone,
				Reason: fmt.Sprintf("备用目标探测失败 %d/%d 次，未达阈值", count, cfg.Threshold),
			}
		}
		if withinCooldown(orig.SwitchedAt, now, cfg.Cooldown) {
			return realityFailoverOutcome{Action: realityFailoverNone, Reason: "切换冷却期内，暂不重复切换"}
		}
		spare, ok := firstAvailableSpare(t.Spares, t.Dest, probe)
		if !ok {
			return realityFailoverOutcome{Action: realityFailoverWarn, From: t.Dest, Reason: "所有备用目标均探测失败，未切换"}
		}
		s.failures[key] = 0
		s.origins[key] = realityFailoverOrigin{
			Dest: orig.Dest, ServerNames: orig.ServerNames, Switched: true, SwitchedAt: now,
		}
		out := realityFailoverOutcome{Action: realityFailoverSwitch, From: t.Dest, To: spare.Dest}
		applySpareServerName(&out, t.ServerNames, spare)
		return out
	}

	// 正常态：探测当前目标。
	if err := probe(t.Dest); err == nil {
		s.failures[key] = 0
		return realityFailoverOutcome{Action: realityFailoverNone}
	}
	count := s.failures[key] + 1
	s.failures[key] = count
	if count < cfg.Threshold {
		return realityFailoverOutcome{
			Action: realityFailoverNone,
			Reason: fmt.Sprintf("探测失败 %d/%d 次，未达阈值", count, cfg.Threshold),
		}
	}
	// 未切换过（orig.Switched=false）意味着没有切到备用目标，冷却成立的前提
	// （最近一次切换时间）不存在，所以这里不需要冷却判定。
	spare, ok := firstAvailableSpare(t.Spares, t.Dest, probe)
	if !ok {
		return realityFailoverOutcome{Action: realityFailoverWarn, From: t.Dest, Reason: "所有备用目标均探测失败，未切换"}
	}
	s.failures[key] = 0
	s.origins[key] = realityFailoverOrigin{
		Dest: t.Dest, ServerNames: t.ServerNames, Switched: true, SwitchedAt: now,
	}
	out := realityFailoverOutcome{Action: realityFailoverSwitch, From: t.Dest, To: spare.Dest}
	applySpareServerName(&out, t.ServerNames, spare)
	return out
}

// applySpareServerName 按需求「serverNames 不动，除非备用自带 server_name 且当前为空」。
func applySpareServerName(out *realityFailoverOutcome, current []string, spare realitySpare) {
	if spare.ServerName == "" || len(current) > 0 {
		return
	}
	out.SetServerNames = true
	out.NewServerNames = []string{spare.ServerName}
}

// withinCooldown 判断冷却期内（零值 / 非法冷却 → 不在冷却）。
func withinCooldown(last, now time.Time, cooldown time.Duration) bool {
	if last.IsZero() || cooldown <= 0 {
		return false
	}
	return now.Sub(last) < cooldown
}

// firstAvailableSpare 按顺序返回第一个探测通过的备用目标。
//
// 跳过与当前目标相同的条目（切换到自己没有意义，也避免同一目标反复写库）。
func firstAvailableSpare(spares []realitySpare, current string, probe realityProbeFunc) (realitySpare, bool) {
	cur := strings.ToLower(strings.TrimSpace(current))
	for _, sp := range spares {
		if sp.Dest == "" {
			continue
		}
		if strings.ToLower(strings.TrimSpace(sp.Dest)) == cur {
			continue
		}
		if err := probe(sp.Dest); err != nil {
			continue
		}
		return sp, true
	}
	return realitySpare{}, false
}

// ── 命令体 ─────────────────────────────────────────────────────────

// runXrayRealityFailover 对齐需求交付 2：探测 → 计数 → 达阈值切换 → 落审计。
func (r *commandRunner) runXrayRealityFailover(ctx context.Context, _ map[string]string) error {
	cfg := r.realityFailoverConfig(ctx)
	targets, err := r.realityFailoverTargets(ctx)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		r.logf("没有启用中的 REALITY 入站")
		return nil
	}

	probe := r.realityProbe()
	now := r.now()
	switched := 0
	for _, t := range targets {
		out := r.state().evaluate(t, probe, cfg, now)
		switch out.Action {
		case realityFailoverNone:
			if out.Reason != "" {
				r.logf("%s：%s", t.label(), out.Reason)
			}
		case realityFailoverWarn:
			r.realityFailoverWarn(ctx, t, out)
		case realityFailoverSwitch, realityFailoverFailback:
			if err := r.applyRealityFailover(ctx, t, out); err != nil {
				r.logf("%s：切换失败：%v", t.label(), err)
				continue
			}
			switched++
			r.logf("%s：%s", t.label(), out.describe())
		}
	}
	if switched == 0 {
		r.logf("REALITY 目标探测完成，无需切换")
	} else {
		r.logf("REALITY 目标探测完成，已切换 %d 条入站", switched)
	}
	return nil
}

func (t realityFailoverTarget) label() string {
	return fmt.Sprintf("节点 %s（入站 %s）", t.NodeName, t.Tag)
}

// describe 生成审计/日志文案（写明 from/to）。
func (o realityFailoverOutcome) describe() string {
	if o.Action == realityFailoverFailback {
		return fmt.Sprintf("主目标 %s 已恢复，自动切回（%s → %s）", o.To, o.From, o.To)
	}
	return fmt.Sprintf("主目标 %s 连续探测失败，已切换到备用目标 %s（%s → %s）", o.From, o.To, o.From, o.To)
}

// realityProbe 返回本次使用的探测函数（依赖注入优先，方便测试）。
func (r *commandRunner) realityProbe() realityProbeFunc {
	if r.deps.ProbeRealityTarget != nil {
		return r.deps.ProbeRealityTarget
	}
	return probeRealityTarget
}

// realityFailoverConfig 读取本次运行的配置（缺省即需求默认值）。
func (r *commandRunner) realityFailoverConfig(ctx context.Context) realityFailoverConfig {
	return realityFailoverConfig{
		Threshold:       r.siteConfigInt(ctx, realityFailoverThresholdKey, defaultRealityFailoverThreshold),
		FailbackEnabled: r.siteConfig(ctx, realityFailoverFailbackKey, "") == "1",
		Cooldown:        time.Duration(r.siteConfigInt(ctx, realityFailoverCooldownKey, defaultRealityFailoverCooldownMinute)) * time.Minute,
	}
}

// realityFailoverTargets 读出所有启用节点上的启用 REALITY 入站及其备用目标。
func (r *commandRunner) realityFailoverTargets(ctx context.Context) ([]realityFailoverTarget, error) {
	rows, err := r.deps.DB.QueryContext(ctx,
		`SELECT ib.id, ib.node_id, ib.tag, n.name, ib.stream_settings
		 FROM xray_inbounds ib
		 JOIN nodes n ON n.id = ib.node_id
		 WHERE ib.enabled = 1 AND n.enabled = 1 AND n.driver_type = 'xray'
		 ORDER BY ib.node_id, ib.sort, ib.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []realityFailoverTarget
	for rows.Next() {
		var (
			t        realityFailoverTarget
			stream   sql.NullString
			nodeName sql.NullString
		)
		if err := rows.Scan(&t.InboundID, &t.NodeID, &t.Tag, &nodeName, &stream); err != nil {
			return nil, err
		}
		t.NodeName = nodeName.String
		t.streamSettings = stream.String
		dest, names, spares, ok := parseRealityFailoverStream(stream.String)
		if !ok {
			continue // 非 REALITY 入站 / JSON 解析失败
		}
		t.Dest = dest
		t.ServerNames = names
		t.Spares = spares
		out = append(out, t)
	}
	return out, rows.Err()
}

// parseRealityFailoverStream 从 stream_settings 解析 REALITY 目标与备用列表。
//
// 第二个返回值 false = 不是 REALITY 入站或 JSON 非法（跳过，不当作故障）。
func parseRealityFailoverStream(stream string) (dest string, names []string, spares []realitySpare, ok bool) {
	if strings.TrimSpace(stream) == "" {
		return "", nil, nil, false
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(stream), &doc); err != nil {
		return "", nil, nil, false
	}
	if sec, _ := doc["security"].(string); sec != "reality" {
		return "", nil, nil, false
	}
	rs, _ := doc["realitySettings"].(map[string]any)
	if rs == nil {
		return "", nil, nil, false
	}
	dest, _ = rs["dest"].(string)
	dest = strings.TrimSpace(dest)
	if dest == "" {
		return "", nil, nil, false
	}
	if arr, isArr := rs["serverNames"].([]any); isArr {
		for _, v := range arr {
			if s, isStr := v.(string); isStr && strings.TrimSpace(s) != "" {
				names = append(names, s)
			}
		}
	}
	if arr, isArr := rs["targetSpares"].([]any); isArr {
		for _, raw := range arr {
			item, isObj := raw.(map[string]any)
			if !isObj {
				continue
			}
			sp := realitySpare{}
			sp.Dest, _ = item["dest"].(string)
			sp.Dest = strings.TrimSpace(sp.Dest)
			sp.ServerName, _ = item["serverName"].(string)
			sp.ServerName = strings.TrimSpace(sp.ServerName)
			if sp.Dest != "" {
				spares = append(spares, sp)
			}
		}
	}
	return dest, names, spares, true
}

// applyRealityFailover 执行切换：改 stream_settings + bump 配置版本 + 写审计。
func (r *commandRunner) applyRealityFailover(ctx context.Context, t realityFailoverTarget, out realityFailoverOutcome) error {
	rewritten, err := rewriteRealityDest(t.streamSettings, out.To, out.SetServerNames, out.NewServerNames)
	if err != nil {
		return fmt.Errorf("重写入站 stream_settings 失败: %w", err)
	}
	if _, err := r.deps.DB.ExecContext(ctx,
		"UPDATE xray_inbounds SET stream_settings = ?, updated_at = ? WHERE id = ? AND node_id = ?",
		rewritten, r.now().UTC(), t.InboundID, t.NodeID); err != nil {
		return fmt.Errorf("更新入站目标失败: %w", err)
	}

	// bump 配置版本让节点重拉（复用既有机制；未接实现时只记日志，不手写 SQL）。
	if r.deps.BumpConfigVersion != nil {
		if _, err := r.deps.BumpConfigVersion(ctx, uint64(t.NodeID)); err != nil {
			return fmt.Errorf("递增节点配置版本失败: %w", err)
		}
	} else {
		r.logf("节点 #%d 未接 BumpConfigVersion，跳过配置版本递增", t.NodeID)
	}

	r.writeRealityFailoverLog(ctx, out.describe()+"（节点 "+t.NodeName+"，入站 "+t.Tag+"）", 200)
	return nil
}

// rewriteRealityDest 把 stream_settings 里的 realitySettings.dest 换成 to；
// setNames 为真时同时替换 serverNames。其余字段原样保留。
func rewriteRealityDest(stream, to string, setNames bool, names []string) (string, error) {
	var doc map[string]any
	if err := json.Unmarshal([]byte(stream), &doc); err != nil {
		return "", err
	}
	rs, _ := doc["realitySettings"].(map[string]any)
	if rs == nil {
		return "", fmt.Errorf("realitySettings 缺失")
	}
	rs["dest"] = to
	if setNames {
		if len(names) == 0 {
			// 切回时原始配置本就没有 serverNames：删掉键，恢复「未设置」形态
			// （内核缺省回落 DefaultSNI），而不是留一个空数组。
			delete(rs, "serverNames")
		} else {
			arr := make([]any, 0, len(names))
			for _, n := range names {
				arr = append(arr, n)
			}
			rs["serverNames"] = arr
		}
	}
	buf, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return string(buf), nil
}

// realityFailoverWarn 记「备用全不可用」告警（同文案 1 小时内只留一条）。
func (r *commandRunner) realityFailoverWarn(ctx context.Context, t realityFailoverTarget, out realityFailoverOutcome) {
	msg := fmt.Sprintf("%s：%s（当前目标 %s）", t.label(), out.Reason, out.From)
	r.logf("[WARN] %s", msg)
	r.writeRealityFailoverLog(ctx, msg, 500)
}

// writeRealityFailoverLog 写 operation_logs（type=system，action=reality-failover）。
//
// status=200 是切换成功；status=500 是告警。同一文案在去重窗口内只写一条
// （与 REALITY 巡检的记录口径一致），避免每 10 分钟重复刷审计。
func (r *commandRunner) writeRealityFailoverLog(ctx context.Context, msg string, status int) {
	var n int
	err := r.deps.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM operation_logs
		 WHERE type = 'system' AND action = 'reality-failover' AND error = ?
		   AND created_at >= ?`,
		msg, r.now().UTC().Add(-realityFailoverAlertDedupe)).Scan(&n)
	if err != nil || n > 0 {
		return
	}
	_, _ = r.deps.DB.ExecContext(ctx,
		`INSERT INTO operation_logs (type, actor_name, action, method, path, status, error, created_at)
		 VALUES ('system', 'reality-failover', 'reality-failover', 'CLI', 'xray:reality-failover', ?, ?, ?)`,
		status, msg, r.now().UTC())
}

// realityProbeTimeout 是单条目标探测（连接 + 握手）的总时限。
const realityProbeTimeout = 5 * time.Second

// probeRealityTarget 是默认探测：TCP 连接 + 带 SNI 的 TLS 握手（5 秒超时）。
//
// 与保存时的备用拨测同一口径（不校验信任链）：只看「连得上、能握手」。
func probeRealityTarget(dest string) error {
	host, port := splitDestHostPortTask(dest)
	if host == "" {
		return fmt.Errorf("目标地址为空或格式不正确")
	}
	return probeTLSHost(host, port, host)
}

// probeTLSHost 对 host:port 做一次带 SNI 的 TLS 握手（不校验信任链）。
func probeTLSHost(host, port, sni string) error {
	dialer := &net.Dialer{Timeout: realityProbeTimeout}
	conn, err := tls.DialWithDialer(dialer, "tcp", net.JoinHostPort(host, port), &tls.Config{
		ServerName:         sni,
		InsecureSkipVerify: true, //nolint:gosec // 只验证可达性，不做信任判定
		MinVersion:         tls.VersionTLS12,
	})
	if err != nil {
		return err
	}
	return conn.Close()
}

// splitDestHostPortTask 把 dest 拆成 host + port（缺省 443）；解析不出时 host 为空。
func splitDestHostPortTask(dest string) (string, string) {
	dest = strings.TrimSpace(dest)
	if dest == "" {
		return "", ""
	}
	if strings.HasPrefix(dest, "[") { // [v6] 或 [v6]:port
		end := strings.IndexByte(dest, ']')
		if end < 0 {
			return "", ""
		}
		host := strings.ToLower(dest[1:end])
		if rest := dest[end+1:]; strings.HasPrefix(rest, ":") && isAllDigitsASCII(rest[1:]) {
			return host, rest[1:]
		}
		return host, "443"
	}
	host, port := dest, "443"
	if i := strings.LastIndex(dest, ":"); i >= 0 && isAllDigitsASCII(dest[i+1:]) {
		host, port = dest[:i], dest[i+1:]
	}
	return strings.ToLower(strings.Trim(host, " \t\n\r\x00\x0B.")), port
}

// isAllDigitsASCII 判断字符串是否全为 ASCII 数字（空串 → false）。
func isAllDigitsASCII(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
