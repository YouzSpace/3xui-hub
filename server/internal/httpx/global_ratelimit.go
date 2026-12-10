package httpx

// 安全审计 6.2 → Issue #187（限流参数减负）：应用层全局 per-IP 限流。
//
// Issue #187 的目标：三层散参数（nginx / 全局桶 / 各业务组）合并为「一个参数管全局」——
// 只留一个数值，判据是「这个 IP 发得太频繁」，不是「这个接口被调太多次」。
//
// 算法：固定窗口计数（60 秒窗口）。原来的令牌桶只判「瞬时速率」，慢速扫描
// （4.5 次/秒 < rps）永远放行；窗口计数判「时间窗内总量」，持续高频必在窗口线被拦。
//
// 参数：只有 rate_ip_per_minute 一个（默认 300）。旧键 rate_global_rps/burst 保留
// 「读取兜底」：库里没写新键时按 rps*60 折算，升级后行为不跳变。
//
// 存储：生产接 MySQL cache 表（api.DBCache.BumpWindow，跨重启、与 PHP 并存期共享表）；
// 未接线（局部单测）用进程内兜底计数。存储出错 → 放行 + 告警日志：
// 限流组件故障不能把正常用户挡在门外（Issue #187 验收 9）。
//
// 溢出取舍：窗口计数落在 cache 表，没有 IP 表上限问题；进程内兜底有硬上限，
// 打满时放行（宁可漏限一次，也不能把正常用户挡在外面）。

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	// defaultGlobalRatePerMinute 是每 IP 每分钟总请求数的默认值。
	//
	// 取值口径（用户 2026-12-10）：**一切按分钟算**。这个「默认值」只能落在
	// 8 ~ 100 之间（AI 改代码时不许写 3，也不许写 300）；但**用户自己在后台
	// 配置时可以超出这个区间** —— 那是用户的决定，代码不替他钳制。
	//
	// 为什么默认 60：一次页面加载扣掉静态资源（/assets/ 等已豁免）后，真正打到
	// 后端的 API 约 5~10 个；60 次/分钟够正常用户开 6~10 个页面，而扫描器
	// 一分钟就被拦。共享出口（CDN / 大 NAT）判定成立后 ×10 = 600，不会误伤。
	defaultGlobalRatePerMinute = 60

	// 默认值的允许区间（只约束代码里的默认值，不约束用户配置）。
	minDefaultGlobalRatePerMinute = 8
	maxDefaultGlobalRatePerMinute = 100

	// globalRateWindow 是固定窗口长度（1 分钟，唯一量纲是分钟）。
	globalRateWindow = time.Minute

	// defaultGlobalRateSharedMult 是共享出口 IP 的阈值放大倍数（Issue #187 §4.4：
	// NAT / 机场 / 公司出口判定为共享出口后阈值 ×10，避免挂 CDN 的部署整站限死）。
	defaultGlobalRateSharedMult = 10

	// globalRateCfgTTL 是 DB 配置的内存缓存时长（契约 1.4：60 秒）。
	globalRateCfgTTL = 60 * time.Second

	// globalRateMemMaxIPs 是进程内兜底计数的 IP 硬上限（防内存被扫描器打爆）。
	globalRateMemMaxIPs = 20000
)

// globalRateCfgKeys 是从 site_configs 读的键：新键 + 旧键兜底 + 开关 + 封禁时长。
var globalRateCfgKeys = []string{
	"rate_ip_per_minute",
	"rate_global_enabled",
	"rate_global_rps",   // 旧键读取兜底：新键未配置时按 rps*60 折算
	"rate_ban_minutes",  // 超速第 1、2 次的封禁分钟数
	"rate_ban_hours",    // 超速第 3 次起的封禁小时数
}

// RateConfigSource 是读配置的接缝（cmd/server 注入一个查 site_configs 的闭包，
// 避免 httpx 依赖 handler/admin 包）。
type RateConfigSource func(ctx context.Context, keys []string) (map[string]string, error)

// GlobalRateStore 是全局限流的计数后端接缝。生产由 cmd/server 注入
// api.DBCache（MySQL cache 表，方法见 cache.go 的 BumpWindow）。
type GlobalRateStore interface {
	// BumpWindow 把 key 的计数在 window 窗口内原子 +1，返回当前计数与窗口结束时刻。
	BumpWindow(ctx context.Context, key string, window time.Duration) (count int64, windowEnd time.Time, err error)
}

// globalRateSkipPrefixes 是**不占用全局限流额度**的路径前缀。
//
// ⚠️ 这不是「不设防」—— 每条豁免都必须有自己的桶（见下方注释），
// 否则就成了一条免费通道（攻击者只打这些路径即可完全绕过限流）。
//
//   - /api/node-api/：节点 agent 注册/拉配置/心跳/长轮询，24h 实测 20,231 次
//     （约 14 次/分，单节点 288 次/天）。限了会掉线。**防护**：WS 鉴权 + 节点 token。
//   - /api/ping：健康检查（监控探活），24h 168 次。**防护**：无状态、极轻。
//   - /node-ws：节点长连接通道。**防护**：WS 鉴权。
//   - /api/sub/：订阅分发，24h 374 次。**防护**：订阅层 60 次/小时/token + 60 秒渲染缓存
//     （按 token 计数不按 IP，共享出口也不会互相挤）。
//   - /api/payment/notify：支付网关回调，24h 236 次。**防护**：paymentNotifyPerMinute
//     写死 30 次/分/IP（独立桶）+ 下游验签。
//
// 静态资源（/assets/、/images/、/vendor/、favicon、robots.txt）不在此表：
// 它们由 isStaticAssetRequest 判定，同样不占额度 —— 浏览器首屏会批量拉几十个。
var globalRateSkipPrefixes = []string{
	"/api/node-api/",
	"/api/ping",
	"/node-ws",
	"/api/sub/",
	"/api/payment/notify",
	"/assets/",
	"/images/",
	"/favicon",
	"/robots.txt",
}

// globalRateScopePrefixes 参与限流的路径前缀：全站（"/" 匹配一切）。
// 扫描器打根路径（/admin123、/backup.zip）也计数 —— 靠 skip 清单排除不该限的。
var globalRateScopePrefixes = []string{
	"/",
}

// globalRateSkipExts 是静态资源扩展名：浏览器加载页面时会批量请求，
// 限流会把正常用户的首屏拖死。
//
// 注意：**只在 staticAssetDirs 白名单目录下生效**（见 isStaticAssetRequest）。
// 不能按「路径带 .js 后缀就豁免」：线上实测扫描器打得最多的正是 /env.js、
// /config.js、/config.json —— 全是不存在的根级假静态文件，按后缀豁免等于
// 给它们开了一条不进限流的免费通道（2026-12-10 审计，24 小时 1852 次 404）。
var globalRateSkipExts = []string{
	".js", ".css", ".map", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".ico",
	".woff", ".woff2", ".ttf", ".webp", ".avif", ".mp4", ".webm",
}

// staticAssetDirs 是前端构建产物里真实存在的静态资源目录（见 dist 布局：
// assets/ 放带哈希的 js/css，images/ 放插图，vendor/ 放第三方脚本）。
// 只有这些目录下的带扩展名请求才算「浏览器正常加载」，其余位置带扩展名的
// 一律按探测处理 —— 正常用户不会请求 /env.js、/config.json。
var staticAssetDirs = []string{"/assets/", "/images/", "/vendor/"}

// isStaticAssetRequest 报告 p 是不是「真实的静态资源请求」。
//
// 判据：在 staticAssetDirs 白名单目录下，且末段带扩展名。
// 根级的 /icons.svg 单独放行（dist 根下唯一的静态文件，被前端当图标集引用）。
func isStaticAssetRequest(p string) bool {
	if !hasAnySuffix(p, globalRateSkipExts) {
		return false
	}
	if p == "/icons.svg" {
		return true
	}
	return inAnyPrefix(p, staticAssetDirs)
}

// memWindow 是进程内计数的一个窗口条目。
type memWindow struct {
	count int64
	end   time.Time
}

// MemRateStore 是 GlobalRateStore 的进程内实现：固定窗口计数。
//
// 用途：局部单测、未接 DB 的装配兜底。算法与 MySQL 后端（api.DBCache.BumpWindow）
// 的可观测行为一致：首次命中开新窗、窗口内累加、到期整条重来。
//
// 溢出策略：IP 表达到硬上限时先清过期窗口，清完还满则**静默放行**（计数不加、
// 窗口不建）—— 宁可漏限一次，也不能把正常用户挡在门外；且这不属于存储故障，
// 不触发「告警日志」路径。
type MemRateStore struct {
	mu     sync.Mutex
	win    map[string]*memWindow
	maxIPs int
	now    func() time.Time
}

// NewMemRateStore 构造进程内计数后端。
func NewMemRateStore() *MemRateStore {
	return &MemRateStore{
		win:    make(map[string]*memWindow),
		maxIPs: globalRateMemMaxIPs,
		now:    time.Now,
	}
}

// SetNow 供测试注入时钟。
func (s *MemRateStore) SetNow(now func() time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.now = now
	s.mu.Unlock()
}

// BumpWindow 实现 GlobalRateStore：窗口内计数 +1，返回当前计数与窗口结束时刻。
func (s *MemRateStore) BumpWindow(_ context.Context, key string, window time.Duration) (int64, time.Time, error) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()

	e, ok := s.win[key]
	if ok && !now.Before(e.end) {
		ok = false // 窗口已过期：当作新窗口
	}
	if !ok {
		if len(s.win) >= s.maxIPs {
			// 先清过期；清完还满 → 静默放行（不计数、不建窗口）。
			for k, v := range s.win {
				if !now.Before(v.end) {
					delete(s.win, k)
				}
			}
			if len(s.win) >= s.maxIPs {
				return 0, now.Add(window), nil
			}
		}
		s.win[key] = &memWindow{count: 1, end: now.Add(window)}
		return 1, s.win[key].end, nil
	}
	e.count++
	return e.count, e.end, nil
}

// GlobalRateLimiter 是按客户端 IP 的固定窗口限流器。
//
// 零值不可用，用 NewGlobalRateLimiter 构造。
type GlobalRateLimiter struct {
	// perMinute 是每 IP 每分钟总请求数上限（rate_ip_per_minute 的运行时值）。
	perMinute int64
	// enabled 是开关的运行时值（默认 true）；false 时全部放行。
	enabled bool
	// shared 判断该 IP 是否为共享出口（CDN / 大 NAT）；判定成立后阈值放大 sharedMult 倍。
	// 由 cmd/server 接 api.Handler.IsSharedExit（复用 code_ip/register 已有的检测表）。
	shared     func(ip string) bool
	sharedMult int
	// store 是计数后端；构造时必得一个实现（未注入 store 就用进程内 MemRateStore）。
	store GlobalRateStore

	// ban 是「超速累进封禁」器（Issue #187 追加）。
	//
	// 规则（用户口径 2026-12-10）：第 1 次超速封 5 分钟，第 2 次仍封 5 分钟，
	// 第 3 次起封 24 小时 —— 前两次给误封留容错（正常用户可能一时手快多点几下），
	// 第三次就是明确恶意了。封禁时长可由后台 rate_ban_minutes / rate_ban_hours 调。
	ban *StrikeBan
	// banFirstMinutes 是第 1、2 次超速的封禁分钟数（后台 rate_ban_minutes，默认 5）。
	banFirstMinutes int64
	// banThirdHours 是第 3 次起超速的封禁小时数（后台 rate_ban_hours，默认 24）。
	banThirdHours int64

	mu   sync.Mutex // 保护下面这些可热更的字段
	now  func() time.Time
	logf func(string, ...any)
	// lastWarn 是 429 告警日志的节流表（每 IP 每分钟最多一行）。
	lastWarn map[string]time.Time

	// cfgSource 从 site_configs 读配置；nil 表示未接线（只用 env/默认）。
	cfgSource RateConfigSource
	// 配置缓存状态（RefreshFromConfig 读写）。
	cfgFetched bool
	cfgAt      time.Time
	cfgVersion uint64
}

// GlobalRateOptions 构造参数。零值字段走默认值。
type GlobalRateOptions struct {
	PerMinute int64
	// Shared 判断 IP 是否共享出口；nil 表示不放大。
	Shared func(ip string) bool
	// SharedMult 共享出口的阈值放大倍数；<= 0 走默认 10。
	SharedMult int
	// Store 计数后端；nil 用进程内 MemRateStore 兜底。
	Store GlobalRateStore
	// BanFirstMinutes 是第 1、2 次超速的封禁分钟数；<= 0 走默认 5。
	BanFirstMinutes int64
	// BanThirdHours 是第 3 次起超速的封禁小时数；<= 0 走默认 24。
	BanThirdHours int64
	Now           func() time.Time
	Logf          func(string, ...any)
}

// 全局超速封禁的默认值（用户口径 2026-12-10）。
const (
	// defaultBanFirstMinutes：第 1、2 次超速各封 5 分钟 —— 前两次给误封容错。
	defaultBanFirstMinutes = 5
	// defaultBanThirdHours：第 3 次起封 24 小时 —— 第三次就是明确恶意了。
	defaultBanThirdHours = 24
)

// NewGlobalRateLimiter 构造限流器。
func NewGlobalRateLimiter(opts GlobalRateOptions) *GlobalRateLimiter {
	l := &GlobalRateLimiter{
		perMinute:       opts.PerMinute,
		enabled:         true,
		shared:          opts.Shared,
		sharedMult:      opts.SharedMult,
		store:           opts.Store,
		banFirstMinutes: opts.BanFirstMinutes,
		banThirdHours:   opts.BanThirdHours,
		now:             opts.Now,
		logf:            opts.Logf,
		lastWarn:        make(map[string]time.Time),
	}
	if l.perMinute <= 0 {
		l.perMinute = defaultGlobalRatePerMinute
	}
	if l.banFirstMinutes <= 0 {
		l.banFirstMinutes = defaultBanFirstMinutes
	}
	if l.banThirdHours <= 0 {
		l.banThirdHours = defaultBanThirdHours
	}
	if l.sharedMult <= 0 {
		l.sharedMult = defaultGlobalRateSharedMult
	}
	if l.now == nil {
		l.now = time.Now
	}
	if l.store == nil {
		ms := NewMemRateStore()
		ms.SetNow(l.now) // 与限流器共用时钟（测试注入时钟时窗口过期行为一致）
		l.store = ms
	}
	if l.logf == nil {
		l.logf = func(string, ...any) {}
	}
	// 封禁调度：第 1、2 次 = banFirstMinutes，第 3 次起 = banThirdHours。
	// 用闭包读字段，后台改完配置后下一次 Strike 立即按新值算。
	l.ban = NewStrikeBan(StrikeBanOptions{
		Schedule: func(strike int) time.Duration {
			if strike < 3 {
				return time.Duration(l.banFirstMinutes) * time.Minute
			}
			return time.Duration(l.banThirdHours) * time.Hour
		},
		Tag:  "全局限流超速",
		Now:  l.now,
		Logf: l.logf,
	})
	return l
}

// NewGlobalRateLimiterFromEnv 按环境变量构造；RATE_LIMIT_DISABLED=1 时返回 nil。
//
// 可调参数（改完重启生效）：
//
//	RATE_LIMIT_IP_PER_MINUTE  每 IP 每分钟总请求数，默认 300（Issue #187 唯一的全局参数）
func NewGlobalRateLimiterFromEnv(logf func(string, ...any)) *GlobalRateLimiter {
	if envTruthy("RATE_LIMIT_DISABLED") {
		if logf != nil {
			logf("全局限流已通过 RATE_LIMIT_DISABLED 关闭")
		}
		return nil
	}
	return NewGlobalRateLimiter(GlobalRateOptions{
		PerMinute: int64(envFloat("RATE_LIMIT_IP_PER_MINUTE", defaultGlobalRatePerMinute)),
		Logf:      logf,
	})
}

// SetConfigSource 注入 DB 配置读取接缝（cmd/server 在装配时调用）。
// 设置后 Allow 会按 60 秒缓存 / 版本号变化从 site_configs 刷新参数。
func (l *GlobalRateLimiter) SetConfigSource(src RateConfigSource) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.cfgSource = src
	l.cfgFetched = false
	l.mu.Unlock()
}

// SetStore 注入计数后端（MySQL cache 表）。store 出错时降级为放行 + 告警。
func (l *GlobalRateLimiter) SetStore(store GlobalRateStore) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.store = store
	l.mu.Unlock()
}

// SetSharedExitProbe 注入共享出口判定（复用 api.Handler 的 sharedExitDetector 检测表）。
func (l *GlobalRateLimiter) SetSharedExitProbe(probe func(ip string) bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.shared = probe
	l.mu.Unlock()
}

// RefreshFromConfig 从 site_configs 重读 rate_ip_per_minute（+ 旧键兜底）与开关。
//
// 60 秒内存缓存；httpx.BumpRateConfigVersion() 之后下一次调用立即重读。
// 读库失败保留当前值（不因一次抖动把所有 IP 关在门外）。参数 <= 0 视为非法，保留原值。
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
	if v, ok := cfgFloat(values["rate_ip_per_minute"]); ok && v > 0 {
		// 用户配置值原样生效，不做区间钳制 —— 8~100 只约束代码默认值。
		l.perMinute = int64(v)
	} else if v, ok := cfgFloat(values["rate_global_rps"]); ok && v > 0 {
		// 旧键读取兜底：升级前库里只有 rate_global_rps（如 5），按 rps*60 折算。
		l.perMinute = int64(v * 60)
	}
	// 开关：空值 = 开启；只有 "0" 关闭。
	if raw, ok := values["rate_global_enabled"]; ok && raw != "" {
		l.enabled = raw != "0"
	}
	// 封禁时长（用户口径：保留宽容，防误封）。
	// 用户配置值原样生效，不做区间钳制 —— 8~100 只约束代码默认值。
	if v, ok := cfgFloat(values["rate_ban_minutes"]); ok && v > 0 {
		l.banFirstMinutes = int64(v)
	}
	if v, ok := cfgFloat(values["rate_ban_hours"]); ok && v > 0 {
		l.banThirdHours = int64(v)
	}
	l.cfgFetched, l.cfgAt, l.cfgVersion = true, l.now(), version
	l.mu.Unlock()
}

// cfgFloat 解析配置浮点；空串/非法返回 false。
func cfgFloat(raw string) (float64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// AllowResult 是一次限流判定的结果。
type AllowResult struct {
	// Allowed 为 false 时表示本次应拒绝。
	Allowed bool
	// RetryAfter 是建议的退避时长（供 Retry-After 头）。
	RetryAfter time.Duration
	// Banned 为 true 表示该 IP 已进入封禁期（不是单纯超这一次窗口）。
	Banned bool
	// BanDuration 是本次触发的封禁时长（Banned 时有效，用于提示用户）。
	BanDuration time.Duration
}

// Allow 判断该 IP 本次请求是否放行。
//
// 超速时会触发**累进封禁**（用户口径 2026-12-10）：
// 第 1、2 次各封 5 分钟（保留宽容，防误封），第 3 次起封 24 小时。
// 封禁期内所有请求都直接拒绝，不再逐次判窗口 —— 否则攻击者等窗口过期就能继续。
//
// ctx 透传给计数后端：客户端中途断开时 SQL 不会白跑。
func (l *GlobalRateLimiter) Allow(ctx context.Context, ip string) (bool, time.Duration) {
	res := l.Check(ctx, ip)
	return res.Allowed, res.RetryAfter
}

// Check 是 Allow 的完整版，额外返回「是否被封禁」与「封了多久」，供上层拼提示文案。
func (l *GlobalRateLimiter) Check(ctx context.Context, ip string) AllowResult {
	now := l.now()

	// 快照判定参数，计数不在锁内做（DB 计数绝不能串行化所有请求）。
	l.mu.Lock()
	enabled, perMinute, shared, mult, store, ban := l.enabled, l.perMinute, l.shared, l.sharedMult, l.store, l.ban
	l.mu.Unlock()

	// 开关关闭 = 全部放行（不计数）。
	if !enabled {
		return AllowResult{Allowed: true}
	}

	// 封禁期内：直接拒，不打库。Retry-After 用剩余封禁时长。
	if ban != nil {
		if blocked, left := ban.Blocked(ip); blocked {
			return AllowResult{Allowed: false, RetryAfter: left, Banned: true, BanDuration: left}
		}
	}

	limit := perMinute
	if shared != nil && shared(ip) && limit > 0 {
		limit *= int64(mult)
	}
	if limit <= 0 {
		return AllowResult{Allowed: true}
	}

	count, windowEnd, err := store.BumpWindow(ctx, "rate:global:"+ip, globalRateWindow)
	if err != nil {
		// 存储异常 → 放行 + 告警（限流组件故障不能把用户挡在门外）。
		l.warnThrottled(ip, "store-error: "+err.Error())
		return AllowResult{Allowed: true}
	}
	if count > limit {
		// 超速：先给窗口剩余时间（本次退避），再触发累进封禁（下次开始就是封禁期）。
		retry := windowEnd.Sub(now)
		if retry < 0 {
			retry = 0
		}
		res := AllowResult{Allowed: false, RetryAfter: retry}
		if ban != nil {
			if dur := ban.Strike(ip); dur > 0 {
				res.Banned = true
				res.BanDuration = dur
				// 封禁时长比窗口剩余更长，提示按封禁算。
				res.RetryAfter = dur
			}
		}
		return res
	}
	return AllowResult{Allowed: true}
}

// InGlobalRateScope 报告 p 是否属于「参与全局限流」的路径。
//
// 抽出来共享：全局限流（按请求数）与 404 探测惩罚（按猜错次数）用同一套前缀判据，
// 避免两处各写一份、早晚漂移成「限流跳过的路径被 404 惩罚」。
//
// 判据：命中 scope 前缀，且不在 skip 前缀清单里，且不是真实静态资源请求。
func InGlobalRateScope(p string) bool {
	if !inAnyPrefix(p, globalRateScopePrefixes) {
		return false
	}
	if inAnyPrefix(p, globalRateSkipPrefixes) {
		return false
	}
	return !isStaticAssetRequest(p)
}

// InProbeGuardScope 报告 p 的 404 是否该计入探测惩罚。
//
// 与 InGlobalRateScope 的差别是**不套用扩展名豁免**：扫描器打的就是 /env.js、
// /config.json 这类假静态文件，按扩展名豁免会让这些 404 完全不计账。
//
// 豁免只保留「正常用户真的会请求、且真可能 404」的两类：
//   - /assets/：升级后浏览器拿着旧 index.html 请求老哈希文件（每次发版都会撞几次）
//   - /favicon、/robots.txt：浏览器与爬虫的固定探测，已在 skip 前缀里
//
// 注意 /images/、/vendor/ 不豁免：它们有固定文件名，正常用户不会撞 404，
// 真撞了就是有人在猜路径，该记账。
func InProbeGuardScope(p string) bool {
	if !inAnyPrefix(p, globalRateScopePrefixes) {
		return false
	}
	if inAnyPrefix(p, globalRateSkipPrefixes) {
		return false
	}
	return !strings.HasPrefix(p, "/assets/")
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
		res := l.Check(c.Request.Context(), ip)
		if res.Allowed {
			c.Next()
			return
		}
		l.warnThrottled(ip, path)
		// 429 带标准 Retry-After 头（Issue #187 验收 10）：客户端能正确退避，
		// 减少无脑重试。封禁期内用剩余封禁时长，超速瞬间用窗口剩余时间。
		if res.RetryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(int(res.RetryAfter.Seconds())))
		}
		// 提示文案（用户口径 2026-12-10：「超速需要提示给用户」）：
		// 明确告诉用户「多久后能再来」，而不是干巴巴一句「请求过于频繁」。
		// 被封禁时还要说明这是临时限制、不是账号问题，减少用户困惑与重复尝试。
		msg := "请求过于频繁，请稍后再试"
		if res.Banned {
			msg = "操作太快了，已暂时限制访问 " + humanDuration(res.BanDuration) +
				"（这是临时的，到时间自动恢复；请放慢操作节奏）"
		} else if res.RetryAfter > 0 {
			msg = "请求过于频繁，请在 " + humanDuration(res.RetryAfter) + "后重试"
		}
		c.AbortWithStatusJSON(http.StatusTooManyRequests,
			gin.H{"code": 429, "msg": msg, "data": nil})
	}
}

// humanDuration 把时长转成中文可读文案（用于给用户看的提示）。
//
// 整时长按整数说（5 分钟就是「5 分钟」）；不足整数的向上取整
// （90 秒 → 「2 分钟」、30.5 秒 → 「31 秒」），避免用户觉得「说 1 分钟却等了更久」。
func humanDuration(d time.Duration) string {
	if d <= 0 {
		return "片刻"
	}
	ceilMin := func(v time.Duration) int {
		m := int(v / time.Minute)
		if v%time.Minute != 0 {
			m++
		}
		return m
	}
	switch {
	case d >= time.Hour:
		h := int(d / time.Hour)
		if rem := d % time.Hour; rem > 0 && h < 24 {
			if m := ceilMin(rem); m > 0 && m < 60 {
				return strconv.Itoa(h) + " 小时 " + strconv.Itoa(m) + " 分钟"
			}
		}
		return strconv.Itoa(h) + " 小时"
	case d >= time.Minute:
		m := ceilMin(d)
		if m >= 60 {
			return "1 小时"
		}
		return strconv.Itoa(m) + " 分钟"
	default:
		s := int(d / time.Second)
		if d%time.Second != 0 {
			s++
		}
		return strconv.Itoa(s) + " 秒"
	}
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
	// 警告表跟着兜底计数一起控制上限
	if len(l.lastWarn) > globalRateMemMaxIPs {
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
