package httpx

// 404 探测惩罚（Issue #187 追加：扫描器 404 洪水）。
//
// 背景：全局限流按「每分钟请求数」判，扫描器却是**低频长跑**——线上实测
// （2026-12-10，24 小时）1852 次 404 分摊到上百个 IP，头部两个 IP 各 300 次左右，
// 折下来每分钟 1~2 次，永远碰不到 rate_ip_per_minute=300 的线；而它们打的全是
// /api/v1/guest/comm/config、/env.js、/config.json、/config.js 这类「猜别的面板」
// 的路径，一路 404 也照样在耗 CPU、写审计表。
//
// 判据换成「这个 IP 每分钟猜错了多少次」：同一个 IP 在 1 分钟窗口内累计 404 超过
// 8 次（共享出口 ×10），就在窗口剩余时间内一律 429。
//
// 为什么是「每分钟 8 次」而不是别的量纲（用户口径 2026-12-10：一切按分钟算，
// 不再用「每秒」）：正常用户一个会话撞 404 的典型场景只有「升级后浏览器拿着旧
// index.html 请求老哈希文件」，那类路径在 /assets/ 下、已豁免不计；其余 404 都是
// 真在猜路径。一个正常用户 1 分钟内不可能连续撞 8 次不存在的地址。
//
// 计数复用 GlobalRateStore（与全局限流同一后端，MySQL cache 表，跨重启不丢）；
// 封禁判定走进程内表——一次内存查找，不打库。存储故障时**不惩罚**（放行），
// 与全局限流的失败口径一致：安全组件故障不能误伤正常用户。

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	// probeWindow 是 404 计数的固定窗口长度：1 分钟（唯一量纲是分钟）。
	probeWindow = time.Minute

	// probePerMinute 是每分钟允许的 404 次数下限，超过即封禁。
	//
	// 用户口径（2026-12-10）：8 是地板，可以往上调，但绝不破 100。
	probePerMinute = 8

	// probeBanBase 是首次封禁时长（用户口径 2026-12-10：「404 必须封一段时间」）。
	//
	// 之前是「封到当前分钟结束」（最多 60 秒）—— 太短：攻击者等一分钟就能继续，
	// 实际只是限速不是封禁。改成固定时长后，扫描器被拦一次就要付 10 分钟代价。
	probeBanBase = 10 * time.Minute

	// probeBanMax 是累进封禁的封顶时长。
	//
	// 重犯按 ×2 累进（10min → 20min → 40min → …），封顶 24 小时：
	// 一次误判（如浏览器拿了旧哈希资源连撞几次）代价可控，而持续扫描的 IP
	// 一天只能探几次，成本远高于收益。
	probeBanMax = 24 * time.Hour

	// probeBanForget 是「多久不再犯就清零累进计数」。
	//
	// 24 小时不出现 404 视为改过自新：下次再犯从 probeBanBase 重新开始，
	// 避免正常用户几个月前误撞过一次、以后每次都被封 24 小时。
	probeBanForget = 24 * time.Hour

	// probeBanMaxIPs 是进程内封禁表的硬上限（防内存被扫描器打爆）。
	probeBanMaxIPs = 20000
)

// probeStrike 是一个 IP 的累进封禁记录。
type probeStrike struct {
	// level 是已封禁次数（0 表示还没封过）；时长 = probeBanBase << level。
	level int
	// lastBan 是最近一次封禁时刻；距今超 probeBanForget 就清零 level。
	lastBan time.Time
}

// ProbeGuard 按「404 次数」封禁扫描器 IP。
//
// 零值不可用，用 NewProbeGuard 构造；构造后注册 Handler() 到 gin。
type ProbeGuard struct {
	// store 是计数后端（与全局限流同一个 GlobalRateStore）。
	store GlobalRateStore
	// perMinute 是每分钟允许的 404 次数（唯一量纲：每分钟）。
	perMinute int64
	// banBase 是首次封禁时长（后台 rate_probe_ban_minutes 可配，默认 10 分钟）。
	// 重犯按 ×2 累进，封顶 probeBanMax（24h，写死 —— 再长就是永久封了）。
	banBase time.Duration
	// window 是计数窗口长度（固定 1 分钟，与 perMinute 配套）。
	window time.Duration
	// shared 判断共享出口；判定成立阈值放大 sharedMult 倍。
	shared     func(ip string) bool
	sharedMult int

	mu      sync.Mutex
	banned  map[string]time.Time   // ip → 封禁到期时刻
	strikes map[string]probeStrike // ip → 累进封禁记录
	lastLog map[string]time.Time   // 日志节流表
	now     func() time.Time
	logf    func(string, ...any)

	// cfgSource 从 site_configs 读 rate_probe_per_minute / rate_probe_ban_minutes；
	// nil 表示未接线。
	cfgSource RateConfigSource
	// 配置缓存状态（与全局限流同款：60 秒 TTL + 版本号）。
	cfgFetched bool
	cfgAt      time.Time
	cfgVersion uint64
}

// ProbeGuardOptions 构造参数。零值字段走默认值。
type ProbeGuardOptions struct {
	Store GlobalRateStore
	// PerMinute 是每分钟允许的 404 次数；<= 0 走默认 8。
	PerMinute int64
	// BanBase 是首次封禁时长；<= 0 走默认 10 分钟。
	BanBase    time.Duration
	Window     time.Duration
	Shared     func(ip string) bool
	SharedMult int
	Now        func() time.Time
	Logf       func(string, ...any)
}

// NewProbeGuard 构造 404 探测惩罚器。
func NewProbeGuard(opts ProbeGuardOptions) *ProbeGuard {
	g := &ProbeGuard{
		store:      opts.Store,
		perMinute:  opts.PerMinute,
		banBase:    opts.BanBase,
		window:     opts.Window,
		shared:     opts.Shared,
		sharedMult: opts.SharedMult,
		banned:     make(map[string]time.Time),
		strikes:    make(map[string]probeStrike),
		lastLog:    make(map[string]time.Time),
		now:        opts.Now,
		logf:       opts.Logf,
	}
	if g.perMinute <= 0 {
		g.perMinute = probePerMinute
	}
	if g.banBase <= 0 {
		g.banBase = probeBanBase
	}
	if g.window <= 0 {
		g.window = probeWindow
	}
	if g.sharedMult <= 0 {
		g.sharedMult = defaultGlobalRateSharedMult
	}
	if g.now == nil {
		g.now = time.Now
	}
	if g.store == nil {
		ms := NewMemRateStore()
		ms.SetNow(g.now)
		g.store = ms
	}
	if g.logf == nil {
		g.logf = func(string, ...any) {}
	}
	return g
}

// NewProbeGuardFromEnv 按环境变量构造；RATE_PROBE_DISABLED=1 时返回 nil。
//
// 可调参数（改完重启生效；后台 rate_probe_* 键可热更，优先于这里）：
//
//	RATE_PROBE_PER_MINUTE   每分钟允许的 404 次数，默认 8
//	RATE_PROBE_BAN_MINUTES  首次封禁分钟数，默认 10
func NewProbeGuardFromEnv(logf func(string, ...any)) *ProbeGuard {
	if envTruthy("RATE_PROBE_DISABLED") {
		if logf != nil {
			logf("404 探测惩罚已通过 RATE_PROBE_DISABLED 关闭")
		}
		return nil
	}
	return NewProbeGuard(ProbeGuardOptions{
		PerMinute: int64(envFloat("RATE_PROBE_PER_MINUTE", probePerMinute)),
		BanBase:   time.Duration(envFloat("RATE_PROBE_BAN_MINUTES", probeBanBase.Minutes())) * time.Minute,
		Logf:      logf,
	})
}

// SetStore 注入计数后端（cmd/server 传 api.DBCache）。
func (g *ProbeGuard) SetStore(store GlobalRateStore) {
	if g == nil || store == nil {
		return
	}
	g.mu.Lock()
	g.store = store
	g.mu.Unlock()
}

// SetConfigSource 注入后台配置读取接缝（cmd/server 传 SiteConfigMany）。
//
// 与全局限流共用同一张 site_configs 表、同一个 60 秒缓存与版本号：后台把
// rate_probe_per_minute 改完，下一次请求立即按新值判定，不用重启。
func (g *ProbeGuard) SetConfigSource(src RateConfigSource) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.cfgSource = src
	g.cfgFetched = false
	g.mu.Unlock()
}

// probeCfgKeys 是 404 探测惩罚从 site_configs 读的键（都是「全站防护」组）。
var probeCfgKeys = []string{
	"rate_probe_per_minute",  // 每分钟允许的 404 次数
	"rate_probe_ban_minutes", // 首次封禁分钟数
}

// RefreshFromConfig 从 site_configs 重读 rate_probe_per_minute 与 rate_probe_ban_minutes。
//
// 60 秒内存缓存；httpx.BumpRateConfigVersion() 之后下一次调用立即重读。
// 读库失败保留当前值；参数 <= 0 视为非法，保留原值。
func (g *ProbeGuard) RefreshFromConfig(ctx context.Context) {
	if g == nil {
		return
	}
	version := RateConfigVersion()

	g.mu.Lock()
	if g.cfgSource == nil {
		g.mu.Unlock()
		return
	}
	if g.cfgFetched && g.cfgVersion == version && g.now().Sub(g.cfgAt) < globalRateCfgTTL {
		g.mu.Unlock()
		return
	}
	src := g.cfgSource
	g.mu.Unlock()

	values, err := src(ctx, probeCfgKeys)
	if err != nil {
		g.mu.Lock()
		g.cfgFetched, g.cfgAt = true, g.now()
		g.mu.Unlock()
		return
	}

	g.mu.Lock()
	if v, ok := cfgFloat(values["rate_probe_per_minute"]); ok && v > 0 {
		// 用户配置值原样生效，不做区间钳制 —— 8~100 只约束代码默认值。
		g.perMinute = int64(v)
	}
	if v, ok := cfgFloat(values["rate_probe_ban_minutes"]); ok && v > 0 {
		// 用户配置值原样生效。上限由 probeBanMax 兜底（累进封顶 24h）。
		g.banBase = time.Duration(v * float64(time.Minute))
	}
	g.cfgFetched, g.cfgAt, g.cfgVersion = true, g.now(), version
	g.mu.Unlock()
}

// SetSharedExitProbe 注入共享出口判定（复用 api.Handler 的检测表）。
func (g *ProbeGuard) SetSharedExitProbe(probe func(ip string) bool) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.shared = probe
	g.mu.Unlock()
}

// Blocked 报告该 IP 当前是否处于封禁中，以及还要等多久。
// 只查进程内表：一次内存查找，不打库（封禁中的扫描器不该再消耗 DB）。
func (g *ProbeGuard) Blocked(ip string) (bool, time.Duration) {
	if g == nil || ip == "" {
		return false, 0
	}
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	until, ok := g.banned[ip]
	if !ok {
		return false, 0
	}
	if !until.After(now) {
		delete(g.banned, ip) // 过期即解封
		return false, 0
	}
	return true, until.Sub(now)
}

// Observe 记录一次 404。同一分钟窗口内超过 8 次就把该 IP 封到窗口结束。
//
// 存储出错时不惩罚（放行）：安全组件故障不能误伤正常用户。
func (g *ProbeGuard) Observe(ctx context.Context, ip string) {
	if g == nil || ip == "" {
		return
	}

	g.mu.Lock()
	store, limit, window, shared, mult, base := g.store, g.perMinute, g.window, g.shared, g.sharedMult, g.banBase
	g.mu.Unlock()

	if shared != nil && shared(ip) {
		limit *= int64(mult)
	}

	count, windowEnd, err := store.BumpWindow(ctx, "probe:404:"+ip, window)
	if err != nil {
		return
	}
	if count <= limit {
		return
	}

	now := g.now()
	_ = windowEnd // 窗口结束时刻不再决定封禁时长（见 probeBanBase）

	g.mu.Lock()
	if len(g.banned) >= probeBanMaxIPs {
		for k, t := range g.banned {
			if !t.After(now) {
				delete(g.banned, k)
			}
		}
		if len(g.banned) >= probeBanMaxIPs {
			g.mu.Unlock()
			return // 表满：不封（宁可漏一次，不误伤）
		}
	}

	// 累进封禁：同一个 IP 每被判定一次，封禁时长翻倍，封顶 probeBanMax。
	// 距上次封禁超过 probeBanForget（24h）则视为改过自新，从 base 重新开始。
	rec := g.strikes[ip]
	if rec.lastBan.IsZero() || now.Sub(rec.lastBan) > probeBanForget {
		rec.level = 0
	}
	dur := base << rec.level // 10min, 20min, 40min, ...
	if dur <= 0 || dur > probeBanMax {
		dur = probeBanMax
	}
	until := now.Add(dur)
	rec.level++
	rec.lastBan = now
	g.strikes[ip] = rec
	g.banned[ip] = until

	// 日志节流：同一 IP 每分钟最多一行，避免日志本身被刷爆。
	shouldLog := true
	if last, ok := g.lastLog[ip]; ok && now.Sub(last) < time.Minute {
		shouldLog = false
	} else {
		g.lastLog[ip] = now
	}
	level := rec.level
	g.mu.Unlock()

	if shouldLog {
		g.logf("404 探测封禁 ip=%s 窗口内%d次 第%d次封禁 时长%v 封至%s",
			ip, count, level, dur.Round(time.Second), until.Format(time.RFC3339))
	}
}

// Handler 返回 gin 中间件：先查封禁表（便宜），请求结束后按状态码记账。
//
// 必须注册在 NoRoute 之前（r.Use 在 NoRoute 之前调用）：gin 在 NoRoute() 时
// 把当时的全局中间件一起编进 404 处理器链，之后再 Use 的中间件对 404 不生效。
//
// 封禁**只拦记账范围内的路径**（InProbeGuardScope）：订阅分发 /api/sub/、节点通道
// /api/node-api/、支付回调、/assets/ 静态资源必须继续放行 —— 否则一个被扫的 IP
// 只要和节点同出口，就会把节点心跳一起掐断（线上实测踩过：封禁中订阅与 node-api
// 都回了 429，节点会直接掉线）。
func (g *ProbeGuard) Handler() gin.HandlerFunc {
	if g == nil {
		return func(c *gin.Context) { c.Next() }
	}
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		inScope := InProbeGuardScope(path)
		ip := c.ClientIP()
		if inScope {
			if banned, retry := g.Blocked(ip); banned {
				if retry > 0 {
					c.Header("Retry-After", strconv.Itoa(int(retry.Seconds()+0.999)))
				}
				c.AbortWithStatusJSON(http.StatusTooManyRequests,
					gin.H{"code": 429, "msg": "请求过于频繁，请稍后再试", "data": nil})
				return
			}
		}
		c.Next()
		// 只有真实 404 才算「猜错」。范围判据用 InProbeGuardScope：它不套静态资源
		// 扩展名豁免 —— 扫描器打得最多的就是 /env.js、/config.js 这类假 js。
		if inScope && c.Writer.Status() == http.StatusNotFound {
			// 只在真要记账时才刷新配置（60 秒缓存），正常请求不查库。
			g.RefreshFromConfig(c.Request.Context())
			g.Observe(c.Request.Context(), ip)
		}
	}
}
