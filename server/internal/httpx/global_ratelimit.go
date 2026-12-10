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
	// defaultGlobalRatePerMinute 是每 IP 每分钟总请求数的默认值（Issue #187：= 5 次/秒，
	// 与旧 rps=5 等价；远超单个正常用户的节奏，扫描器在窗口线被拦）。
	defaultGlobalRatePerMinute = 300

	// globalRateWindow 是固定窗口长度（60 秒）。
	globalRateWindow = time.Minute

	// defaultGlobalRateSharedMult 是共享出口 IP 的阈值放大倍数（Issue #187 §4.4：
	// NAT / 机场 / 公司出口判定为共享出口后阈值 ×10，避免挂 CDN 的部署整站限死）。
	defaultGlobalRateSharedMult = 10

	// globalRateCfgTTL 是 DB 配置的内存缓存时长（契约 1.4：60 秒）。
	globalRateCfgTTL = 60 * time.Second

	// globalRateMemMaxIPs 是进程内兜底计数的 IP 硬上限（防内存被扫描器打爆）。
	globalRateMemMaxIPs = 20000
)

// globalRateCfgKeys 是从 site_configs 读的键：新键 + 旧键兜底 + 开关。
var globalRateCfgKeys = []string{
	"rate_ip_per_minute",
	"rate_global_enabled",
	"rate_global_rps", // 旧键读取兜底：新键未配置时按 rps*60 折算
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

// globalRateSkipPrefixes 不参与限流的路径前缀。
//
//   - /api/node-api/：节点 agent 的注册 / 拉配置 / 心跳 / 长轮询，限了会掉线
//   - /api/ping：健康检查（监控探活）
//   - /node-ws：节点长连接通道
//   - /api/sub/：订阅分发（Issue #187 验收 4：订阅层已有 60 次/小时/token +
//     60 秒渲染缓存两层独立保护，按 token 计数不按 IP，独立成桶互不挤占）
//   - /api/payment/notify：第三方支付方固定来源的回调，不能被当扫描器限掉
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
var globalRateSkipExts = []string{
	".js", ".css", ".map", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".ico",
	".woff", ".woff2", ".ttf", ".webp", ".avif", ".mp4", ".webm",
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
	Now   func() time.Time
	Logf  func(string, ...any)
}

// NewGlobalRateLimiter 构造限流器。
func NewGlobalRateLimiter(opts GlobalRateOptions) *GlobalRateLimiter {
	l := &GlobalRateLimiter{
		perMinute:  opts.PerMinute,
		enabled:    true,
		shared:     opts.Shared,
		sharedMult: opts.SharedMult,
		store:      opts.Store,
		now:        opts.Now,
		logf:       opts.Logf,
		lastWarn:   make(map[string]time.Time),
	}
	if l.perMinute <= 0 {
		l.perMinute = defaultGlobalRatePerMinute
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
		l.perMinute = int64(v)
	} else if v, ok := cfgFloat(values["rate_global_rps"]); ok && v > 0 {
		// 旧键读取兜底：升级前库里只有 rate_global_rps（如 5），按 rps*60 折算，
		// 行为与旧令牌桶的稳态速率一致，升级不跳变。
		l.perMinute = int64(v * 60)
	}
	// 开关：空值 = 开启；只有 "0" 关闭。
	if raw, ok := values["rate_global_enabled"]; ok && raw != "" {
		l.enabled = raw != "0"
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

// Allow 判断该 IP 本次请求是否放行。被拒时返回窗口剩余时间（供 Retry-After）。
// ctx 透传给计数后端：客户端中途断开时 SQL 不会白跑。
func (l *GlobalRateLimiter) Allow(ctx context.Context, ip string) (bool, time.Duration) {
	now := l.now()

	// 快照判定参数，计数不在锁内做（DB 计数绝不能串行化所有请求）。
	l.mu.Lock()
	enabled, perMinute, shared, mult, store := l.enabled, l.perMinute, l.shared, l.sharedMult, l.store
	l.mu.Unlock()

	// 开关关闭 = 全部放行（不计数）。
	if !enabled {
		return true, 0
	}
	limit := perMinute
	if shared != nil && shared(ip) && limit > 0 {
		limit *= int64(mult)
	}
	if limit <= 0 {
		return true, 0
	}

	count, windowEnd, err := store.BumpWindow(ctx, "rate:global:"+ip, globalRateWindow)
	if err != nil {
		// 存储异常 → 放行 + 告警（限流组件故障不能把用户挡在门外）。
		l.warnThrottled(ip, "store-error: "+err.Error())
		return true, 0
	}
	if count > limit {
		retry := windowEnd.Sub(now)
		if retry < 0 {
			retry = 0
		}
		return false, retry
	}
	return true, 0
}

// Handler 返回 gin 中间件。
func (l *GlobalRateLimiter) Handler() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		if !inAnyPrefix(path, globalRateScopePrefixes) || inAnyPrefix(path, globalRateSkipPrefixes) ||
			hasAnySuffix(path, globalRateSkipExts) {
			c.Next()
			return
		}
		// 命中限流范围才刷新 DB 配置（60 秒缓存），节点心跳/静态资源不触发查库。
		l.RefreshFromConfig(c.Request.Context())
		ip := c.ClientIP()
		allowed, retryAfter := l.Allow(c.Request.Context(), ip)
		if allowed {
			c.Next()
			return
		}
		l.warnThrottled(ip, path)
		// 429 带标准 Retry-After 头（Issue #187 验收 10）：客户端能正确退避，
		// 减少无脑重试。
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(int(retryAfter.Seconds())))
		}
		c.AbortWithStatusJSON(http.StatusTooManyRequests,
			gin.H{"code": 429, "msg": "请求过于频繁，请稍后再试", "data": nil})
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
