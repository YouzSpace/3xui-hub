package httpx

// 安全审计 6.2：应用层全局 per-IP 限流。
//
// 背景（报告实测线上）：单个 IP 一分钟打 762 次请求，全部到达应用层并被执行 ——
// nginx 只对登录接口挂了 limit_req，其它接口零兜底。任何不被单独限流的端点
// （/api/plans、/api/sub/*、/admin-api/monitor/*）都能这样消耗 CPU 与数据库连接。
//
// 为什么放应用层而不是只靠 nginx：
//   - 部署形态不同（有的用户直接暴露 Go 端口，前面没有 nginx）
//   - nginx 改配置要重载；应用层改 env 重启即生效
//   - 节点 agent 心跳必须排除在外（限了会让节点掉线），这个只有应用层知道
//
// 算法（2026-12 重写）：**进程内固定窗口计数**，每 IP 每 1 分钟一个窗口。
// 原实现是令牌桶，按 elapsed*rps 补令牌：4.5 次/秒的慢扫永远补得上，永不触发，
// 实测扫描器可以无限慢速刷接口。固定窗口只看「这一分钟已经来了多少次」，
// 慢扫同样会撞线。
//
// 超限即封禁：第 1、2 次各封 5 分钟，第 3 次起封 rate_ban_minutes（默认 30 分钟）。
// 封禁表同样在进程内存，过期自动失效。触发封禁的那一刻写一条审计（type=system）。

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	// 默认值：每 IP 每分钟 300 次。按 4.5 次/秒的慢扫算，40 秒左右撞线；
	// 正常用户（一次页面加载几十个请求）远到不了这个量级。
	defaultGlobalRatePerMinute = 300
	defaultGlobalRateMaxIP     = 20000 // IP 表硬上限，防内存被扫描器打爆
	defaultGlobalRateBanMinute = 30    // 第 3 次及以后封禁的默认时长（分钟）

	// rateWindowDuration 是固定窗口长度（契约：1 分钟窗口）。
	rateWindowDuration = time.Minute

	// firstBanDuration 是第 1、2 次触发封禁的时长。
	firstBanDuration = 5 * time.Minute

	// globalRateCfgTTL 是 DB 配置的内存缓存时长（契约 1.4：60 秒）。
	globalRateCfgTTL = 60 * time.Second

	// banStrikeRetention 是封禁累进记录的保留时长：超过这个时间没再犯，
	// 清理时直接丢掉（只影响内存回收，不改变「第几次封」的语义）。
	banStrikeRetention = 24 * time.Hour
)

// 审计动作文案（operation_logs.action）。
const (
	BanActionRateLimit = "限流封禁"
	BanActionProbe     = "404 探测封禁"
)

// RatePreset 是一档限流模板。
//
// PerMinute 写入 rate_ip_per_minute；BanMinutes 写入 rate_ban_minutes
// （第 3 次及以后封禁的时长；第 1、2 次固定 5 分钟）。
type RatePreset struct {
	PerMinute  int
	BanMinutes int
}

// ratePresets 是三档模板。键名即 rate_preset 的取值。
var ratePresets = map[string]RatePreset{
	"loose":    {PerMinute: 600, BanMinutes: 15},
	"standard": {PerMinute: 300, BanMinutes: 30},
	"strict":   {PerMinute: 120, BanMinutes: 60},
}

// RatePresetByName 按名字取模板；空串或未知名字返回 false。
func RatePresetByName(name string) (RatePreset, bool) {
	p, ok := ratePresets[strings.TrimSpace(name)]
	return p, ok
}

// globalRateCfgKeys 是 A4 从 site_configs 读的参数 + 开关。
//
// rate_global_rps 是旧键，只做读取兜底：per_minute = rps*60。
// rate_global_burst 属于令牌桶时代的参数，现在不再参与判定（保留在库里不删）。
var globalRateCfgKeys = []string{
	"rate_ip_per_minute",
	"rate_preset",
	"rate_ban_minutes",
	"rate_global_rps",
	"rate_global_max_ips",
	"rate_global_enabled",
}

// RateConfigSource 是 A4 读配置的接缝（cmd/server 注入一个查 site_configs 的闭包，
// 避免 httpx 依赖 handler/admin 包）。
type RateConfigSource func(ctx context.Context, keys []string) (map[string]string, error)

// BanEvent 描述一次「本次触发封禁」。
//
// 由限流器/探测守卫在判定封禁的那一刻构造并同步交给审计回调，
// 不在 Handler 里逐请求写库。
type BanEvent struct {
	Action      string
	IP          string
	Path        string
	Method      string
	WindowCount int
	Threshold   int
	Strike      int
	Duration    time.Duration
	At          time.Time
}

// Detail 是写进 operation_logs.error 的说明文案。
func (e BanEvent) Detail() string {
	return fmt.Sprintf("窗口内 %d 次请求，阈值 %d；第 %d 次封禁 %s",
		e.WindowCount, e.Threshold, e.Strike, humanBanDuration(e.Duration))
}

// BanAuditFunc 是封禁审计回调（cmd/server 注入 OperationLogMiddleware.RecordBan）。
type BanAuditFunc func(BanEvent)

// humanBanDuration 把封禁时长说成人话（300s → 5 分钟，1h → 1 小时），只用于文案。
func humanBanDuration(d time.Duration) string {
	if d >= time.Hour {
		if d%time.Hour == 0 {
			return fmt.Sprintf("%d 小时", int(d/time.Hour))
		}
		return fmt.Sprintf("%.1f 小时", d.Hours())
	}
	if d >= time.Minute {
		if d%time.Minute == 0 {
			return fmt.Sprintf("%d 分钟", int(d/time.Minute))
		}
		return fmt.Sprintf("%.1f 分钟", d.Minutes())
	}
	return fmt.Sprintf("%d 秒", int(d/time.Second))
}

// globalRateSkipPrefixes 不参与限流的路径前缀。
//
//   - /api/node-api/：节点 agent 的注册 / 拉配置 / 心跳 / 长轮询，限了会掉线
//   - /api/ping：健康检查（监控探活）
//   - /node-ws：节点长连接通道
var globalRateSkipPrefixes = []string{
	"/api/node-api/",
	"/api/ping",
	"/node-ws",
	"/assets/",
	"/images/",
	"/favicon",
	"/robots.txt",
}

// globalRateScopePrefixes 参与限流的路径前缀。
//
// 2026-12 起覆盖全站（"/" 匹配一切）：原设计只限 /api/ 和 /admin-api/，
// 扫描器把请求打到根路径（/admin123、/backup.zip）即可完全绕过限流 ——
// 实测一分钟 4986 次 404 全部进 Go 进程，写日志、走路由匹配，一个没拦。
// 现在统一过固定窗口，靠下面的 skip 清单排除不该限的（节点通道/健康检查/静态资源）。
var globalRateScopePrefixes = []string{
	"/",
}

// globalRateSkipExts 是静态资源扩展名：浏览器加载页面时会批量请求，
// 限流会把正常用户的首屏拖死。
var globalRateSkipExts = []string{
	".js", ".css", ".map", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".ico",
	".woff", ".woff2", ".ttf", ".webp", ".avif", ".mp4", ".webm",
}

// rateWindowEntry 是一个 IP 在固定窗口内的计数。
type rateWindowEntry struct {
	count     int
	windowEnd time.Time
}

// banRecord 是一个 IP 的封禁状态与累进次数。
//
// until 过期后记录不立刻删除：strikes 要留着，保证「第 3 次起封更久」的语义
// 在多次封禁之间连续（清理只在表满/超期时做）。
type banRecord struct {
	until   time.Time
	strikes int
}

// RateDecision 是一次限流判定的结果。
type RateDecision struct {
	Allowed bool
	// Banned 表示本次被拒是因为处于封禁期（RetryAfter > 0）。
	Banned bool
	// RetryAfter 是建议的重试间隔（封禁剩余时长）。
	RetryAfter time.Duration
}

// GlobalRateLimiter 是按客户端 IP 的固定窗口限流器。
//
// 零值不可用，用 NewGlobalRateLimiter 构造。
type GlobalRateLimiter struct {
	mu       sync.Mutex
	windows  map[string]*rateWindowEntry
	bans     map[string]*banRecord
	perMin   int
	banMin   int
	maxIPs   int
	now      func() time.Time
	logf     func(string, ...any)
	lastWarn map[string]time.Time // 每个 IP 的 429 日志节流
	audit    BanAuditFunc

	// enabled 是 rate_global_enabled 的运行时值（默认 true）；false 时全部放行。
	enabled bool
	// cfgSource 从 site_configs 读 rate_* 参数；nil 表示未接线（只用 env/默认）。
	cfgSource RateConfigSource
	// 配置缓存状态（RefreshFromConfig 读写）。
	cfgFetched bool
	cfgAt      time.Time
	cfgVersion uint64
}

// GlobalRateOptions 构造参数。零值字段走默认值。
type GlobalRateOptions struct {
	// PerMinute 是每 IP 每分钟请求上限。
	PerMinute int
	// BanMinutes 是第 3 次及以后封禁的时长（分钟）。
	BanMinutes int
	MaxIPs     int
	Now        func() time.Time
	Logf       func(string, ...any)
}

// NewGlobalRateLimiter 构造限流器。
func NewGlobalRateLimiter(opts GlobalRateOptions) *GlobalRateLimiter {
	l := &GlobalRateLimiter{
		windows:  make(map[string]*rateWindowEntry),
		bans:     make(map[string]*banRecord),
		perMin:   opts.PerMinute,
		banMin:   opts.BanMinutes,
		maxIPs:   opts.MaxIPs,
		now:      opts.Now,
		logf:     opts.Logf,
		lastWarn: make(map[string]time.Time),
		enabled:  true,
	}
	if l.perMin <= 0 {
		l.perMin = defaultGlobalRatePerMinute
	}
	if l.banMin <= 0 {
		l.banMin = defaultGlobalRateBanMinute
	}
	if l.maxIPs <= 0 {
		l.maxIPs = defaultGlobalRateMaxIP
	}
	if l.now == nil {
		l.now = time.Now
	}
	if l.logf == nil {
		l.logf = func(string, ...any) {}
	}
	return l
}

// NewGlobalRateLimiterFromEnv 按环境变量构造；RATE_LIMIT_DISABLED=1 时返回 nil。
//
// 可调参数（改完重启生效，不需要 nginx 重载）：
//
//	RATE_LIMIT_PER_MINUTE  每 IP 每分钟请求上限，默认 300
//	RATE_LIMIT_BAN_MINUTES 第 3 次及以后封禁时长（分钟），默认 30
//	RATE_LIMIT_MAX_IPS     IP 表上限，默认 20000
//
// 兼容旧变量：只配了 RATE_LIMIT_RPS 时按 rps*60 换算每分钟上限。
func NewGlobalRateLimiterFromEnv(logf func(string, ...any)) *GlobalRateLimiter {
	if envTruthy("RATE_LIMIT_DISABLED") {
		if logf != nil {
			logf("全局限流已通过 RATE_LIMIT_DISABLED 关闭")
		}
		return nil
	}
	perMinute := int(envFloat("RATE_LIMIT_PER_MINUTE", 0))
	if perMinute <= 0 {
		perMinute = int(envFloat("RATE_LIMIT_RPS", 0) * 60)
	}
	opts := GlobalRateOptions{
		PerMinute:  perMinute,
		BanMinutes: int(envFloat("RATE_LIMIT_BAN_MINUTES", defaultGlobalRateBanMinute)),
		MaxIPs:     int(envFloat("RATE_LIMIT_MAX_IPS", defaultGlobalRateMaxIP)),
		Logf:       logf,
	}
	return NewGlobalRateLimiter(opts)
}

// SetConfigSource 注入 DB 配置读取接缝（cmd/server 在装配时调用）。
// 设置后判定会按 60 秒缓存 / 版本号变化从 site_configs 刷新参数。
func (l *GlobalRateLimiter) SetConfigSource(src RateConfigSource) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.cfgSource = src
	l.cfgFetched = false
	l.mu.Unlock()
}

// SetBanAudit 注入封禁审计回调（cmd/server 装配时调用）。
func (l *GlobalRateLimiter) SetBanAudit(fn BanAuditFunc) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.audit = fn
	l.mu.Unlock()
}

// RefreshFromConfig 从 site_configs 重读限流参数。
//
// 60 秒内存缓存；httpx.BumpRateConfigVersion() 之后下一次调用立即重读。
// 读库失败保留当前值（不因一次抖动把所有 IP 关在门外）。参数 <= 0 视为非法，保留原值。
//
// 每分钟上限的取值顺序：rate_ip_per_minute → 旧键 rate_global_rps*60 → rate_preset 档位。
func (l *GlobalRateLimiter) RefreshFromConfig(ctx context.Context) {
	if l == nil {
		return
	}
	version := RateConfigVersion()

	l.mu.Lock()
	if l.cfgSource == nil {
		l.mu.Unlock()
		return
	}
	if l.cfgFetched && l.cfgVersion == version && l.now().Sub(l.cfgAt) < globalRateCfgTTL {
		l.mu.Unlock()
		return
	}
	src := l.cfgSource
	l.mu.Unlock()

	values, err := src(ctx, globalRateCfgKeys)
	if err != nil {
		l.mu.Lock()
		l.cfgFetched, l.cfgAt = true, l.now()
		l.mu.Unlock()
		return
	}

	l.mu.Lock()
	l.applyConfigLocked(values)
	l.cfgFetched, l.cfgAt, l.cfgVersion = true, l.now(), version
	l.mu.Unlock()
}

// applyConfigLocked 把 site_configs 的原始值落到运行参数上。调用方必须持有 l.mu。
func (l *GlobalRateLimiter) applyConfigLocked(values map[string]string) {
	perMinute := 0
	if v, ok := cfgInt(values["rate_ip_per_minute"]); ok && v > 0 {
		perMinute = v
	} else if v, ok := cfgInt(values["rate_global_rps"]); ok && v > 0 {
		// 旧键兜底：令牌桶时代按秒配，换算成每分钟。
		perMinute = v * 60
	} else if p, ok := RatePresetByName(values["rate_preset"]); ok {
		perMinute = p.PerMinute
	}
	if perMinute > 0 {
		l.perMin = perMinute
	}
	if v, ok := cfgInt(values["rate_ban_minutes"]); ok && v > 0 {
		l.banMin = v
	}
	if v, ok := cfgInt(values["rate_global_max_ips"]); ok && v > 0 {
		l.maxIPs = v
	}
	// 开关：空值 = 开启；只有 "0" 关闭。
	if raw, ok := values["rate_global_enabled"]; ok && raw != "" {
		l.enabled = raw != "0"
	}
}

// cfgInt 解析配置整数；空串/非法返回 false。
func cfgInt(raw string) (int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, false
	}
	return v, true
}

// Allow 判断该 IP 本次请求是否放行。
func (l *GlobalRateLimiter) Allow(ip string) bool {
	return l.Check(ip, "", "").Allowed
}

// Banned 只读查询该 IP 是否处于封禁期（不计数、不写审计、不续期）。
//
// 供节点鉴权等「只想在查库/解密前做一次封禁预检」的调用方使用：它们需要
// 失败计数，但不能把预检本身算作一次请求（否则封禁会被自己无限延期）。
func (l *GlobalRateLimiter) Banned(ip string) (time.Duration, bool) {
	if l == nil || ip == "" {
		return 0, false
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.enabled {
		return 0, false
	}
	if b, ok := l.bans[ip]; ok && now.Before(b.until) {
		return b.until.Sub(now), true
	}
	return 0, false
}

// Check 判断该 IP 本次请求是否放行；超阈值时触发一次封禁并写审计。
//
// path/method 只用于审计记录，可为空。
func (l *GlobalRateLimiter) Check(ip, path, method string) RateDecision {
	now := l.now()

	l.mu.Lock()
	// 开关关闭 = 全部放行（不查窗口、不计数）。
	if !l.enabled {
		l.mu.Unlock()
		return RateDecision{Allowed: true}
	}

	// 封禁期内直接拒，不计数、不续期。
	if b, ok := l.bans[ip]; ok && now.Before(b.until) {
		d := RateDecision{Allowed: false, Banned: true, RetryAfter: b.until.Sub(now)}
		l.mu.Unlock()
		return d
	}

	w, ok := l.windows[ip]
	if !ok || !now.Before(w.windowEnd) {
		if !ok && len(l.windows) >= l.maxIPs {
			l.evictLocked(now)
			// 清完还是满：放行（宁可漏限一次，也不能把正常用户挡在外面）
			if len(l.windows) >= l.maxIPs {
				l.mu.Unlock()
				return RateDecision{Allowed: true}
			}
		}
		// 固定窗口对齐到整分钟：now 所在分钟的下一个整点。
		w = &rateWindowEntry{windowEnd: now.Truncate(rateWindowDuration).Add(rateWindowDuration)}
		l.windows[ip] = w
	}
	w.count++
	if w.count <= l.perMin {
		l.mu.Unlock()
		return RateDecision{Allowed: true}
	}

	// 超阈值：本次触发封禁。第 1、2 次 5 分钟，第 3 次起按配置。
	strikes := 1
	if b, ok := l.bans[ip]; ok {
		strikes = b.strikes + 1
	}
	dur := firstBanDuration
	if strikes >= 3 {
		dur = time.Duration(l.banMin) * time.Minute
	}
	l.bans[ip] = &banRecord{until: now.Add(dur), strikes: strikes}
	ev := BanEvent{
		Action:      BanActionRateLimit,
		IP:          ip,
		Path:        path,
		Method:      method,
		WindowCount: w.count,
		Threshold:   l.perMin,
		Strike:      strikes,
		Duration:    dur,
		At:          now,
	}
	audit := l.audit
	l.mu.Unlock()

	// 审计写库放在锁外：一次 DB 抖动不能把所有 IP 的请求卡住。
	if audit != nil {
		audit(ev)
	}
	return RateDecision{Allowed: false, Banned: true, RetryAfter: dur}
}

// evictLocked 清理已过期的窗口，以及超过保留期的封禁累进记录。
// 调用方必须持有 l.mu。
func (l *GlobalRateLimiter) evictLocked(now time.Time) {
	for ip, w := range l.windows {
		if !now.Before(w.windowEnd) {
			delete(l.windows, ip)
		}
	}
	for ip, b := range l.bans {
		if now.Sub(b.until) > banStrikeRetention {
			delete(l.bans, ip)
		}
	}
}

// Handler 返回 gin 中间件。
func (l *GlobalRateLimiter) Handler() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		if !InGlobalRateScope(path) {
			c.Next()
			return
		}
		// 命中限流范围才刷新 DB 配置（60 秒缓存），节点心跳/静态资源不触发查库。
		l.RefreshFromConfig(c.Request.Context())
		ip := c.ClientIP()
		d := l.Check(ip, path, c.Request.Method)
		if d.Allowed {
			c.Next()
			return
		}
		l.warnThrottled(ip, path)
		retry := int(d.RetryAfter / time.Second)
		if retry < 1 {
			retry = 1
		}
		c.Header("Retry-After", strconv.Itoa(retry))
		msg := "请求过于频繁，请稍后再试"
		if d.RetryAfter > 0 {
			msg = fmt.Sprintf("请求过于频繁，已临时封禁，请在 %s后重试", humanBanDuration(d.RetryAfter))
		}
		c.AbortWithStatusJSON(http.StatusTooManyRequests,
			gin.H{"code": 429, "msg": msg, "data": nil})
	}
}

// InGlobalRateScope 判断路径是否参与全局限流（沿用原有豁免清单）。
func InGlobalRateScope(path string) bool {
	return inAnyPrefix(path, globalRateScopePrefixes) &&
		!inAnyPrefix(path, globalRateSkipPrefixes) &&
		!hasAnySuffix(path, globalRateSkipExts)
}

// warnThrottled 节流记录被限流的请求（同一 IP 每分钟最多一行），
// 避免扫描器把日志刷爆 —— 日志本身也是被消耗的资源。
func (l *GlobalRateLimiter) warnThrottled(ip, path string) {
	now := l.now()
	l.mu.Lock()
	last, ok := l.lastWarn[ip]
	if ok && now.Sub(last) < time.Minute {
		l.mu.Unlock()
		return
	}
	l.lastWarn[ip] = now
	// 警告表也跟着 IP 表一起控制上限
	if len(l.lastWarn) > l.maxIPs {
		for k, t := range l.lastWarn {
			if now.Sub(t) > 5*time.Minute {
				delete(l.lastWarn, k)
			}
		}
	}
	l.mu.Unlock()
	l.logf("限流命中 ip=%s path=%s", ip, path)
}

// hasAnySuffix 判断路径是否以任一后缀结尾（静态资源不参与限流）。
func hasAnySuffix(path string, suffixes []string) bool {
	lower := strings.ToLower(path)
	for _, s := range suffixes {
		if strings.HasSuffix(lower, s) {
			return true
		}
	}
	return false
}

func inAnyPrefix(path string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

// envTruthy 读布尔型环境变量（1/true/yes/on 为真）。
func envTruthy(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// envFloat 读浮点环境变量，缺失或非法时返回默认值。
func envFloat(key string, def float64) float64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v <= 0 {
		return def
	}
	return v
}
