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
// 算法：令牌桶，每 IP 一个，惰性计算 + 惰性清理，不挂后台 goroutine。
// 溢出策略：桶空了就拒（429），不排队 —— 扫描器不该占住等待队列。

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
	// 默认值：2026-12-01 安全改造从 10/30 降到 5/20，发版前按实际上线风险调回 20/60。
	// 2026-12 发版前调高：5/20 对「挂 CDN 未还原真实 IP」的部署太紧（全站共享一个
	// CDN 出口，5 RPS 会把正常用户一起限掉）。20/60 仍远超单个正常用户的节奏，
	// 扫描器照样在几十次内被拦。
	defaultGlobalRateRPS   = 20 // 每秒补充的令牌数
	defaultGlobalRateBurst = 60 // 桶容量：允许的瞬时突发
	defaultGlobalRateMaxIP = 20000 // IP 表硬上限，防内存被扫描器打爆

	// globalRateCfgTTL 是 DB 配置的内存缓存时长（契约 1.4：60 秒）。
	globalRateCfgTTL = 60 * time.Second
)

// globalRateCfgKeys 是 A4 从 site_configs 读的 3 个参数 + 1 个开关。
var globalRateCfgKeys = []string{
	"rate_global_rps",
	"rate_global_burst",
	"rate_global_max_ips",
	"rate_global_enabled",
}

// RateConfigSource 是 A4 读配置的接缝（cmd/server 注入一个查 site_configs 的闭包，
// 避免 httpx 依赖 handler/admin 包）。
type RateConfigSource func(ctx context.Context, keys []string) (map[string]string, error)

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
// 现在统一过令牌桶，靠下面的 skip 清单排除不该限的（节点通道/健康检查/静态资源）。
var globalRateScopePrefixes = []string{
	"/",
}

// globalRateSkipExts 是静态资源扩展名：浏览器加载页面时会批量请求，
// 限流会把正常用户的首屏拖死。
var globalRateSkipExts = []string{
	".js", ".css", ".map", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".ico",
	".woff", ".woff2", ".ttf", ".webp", ".avif", ".mp4", ".webm",
}

type rateBucket struct {
	tokens float64
	last   time.Time
}

// GlobalRateLimiter 是按客户端 IP 的令牌桶限流器。
//
// 零值不可用，用 NewGlobalRateLimiter 构造。
type GlobalRateLimiter struct {
	mu       sync.Mutex
	buckets  map[string]*rateBucket
	rps      float64
	burst    float64
	maxIPs   int
	now      func() time.Time
	logf     func(string, ...any)
	lastWarn map[string]time.Time // 每个 IP 的 429 日志节流

	// enabled 是 rate_global_enabled 的运行时值（默认 true）；false 时全部放行。
	enabled bool
	// cfgSource 从 site_configs 读 rate_global_* 四项；nil 表示未接线（只用 env/默认）。
	cfgSource RateConfigSource
	// 配置缓存状态（RefreshFromConfig 读写）。
	cfgFetched bool
	cfgAt      time.Time
	cfgVersion uint64
}

// GlobalRateOptions 构造参数。零值字段走默认值。
type GlobalRateOptions struct {
	RPS    float64
	Burst  float64
	MaxIPs int
	Now    func() time.Time
	Logf   func(string, ...any)
}

// NewGlobalRateLimiter 构造限流器。
func NewGlobalRateLimiter(opts GlobalRateOptions) *GlobalRateLimiter {
	l := &GlobalRateLimiter{
		buckets:  make(map[string]*rateBucket),
		rps:      opts.RPS,
		burst:    opts.Burst,
		maxIPs:   opts.MaxIPs,
		now:      opts.Now,
		logf:     opts.Logf,
		lastWarn: make(map[string]time.Time),
		enabled:  true,
	}
	if l.rps <= 0 {
		l.rps = defaultGlobalRateRPS
	}
	if l.burst <= 0 {
		l.burst = defaultGlobalRateBurst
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
//	RATE_LIMIT_RPS     每秒补充令牌数，默认 5（安全改造后从 10 降低）
//	RATE_LIMIT_BURST   桶容量，默认 20（安全改造后从 30 降低）
//	RATE_LIMIT_MAX_IPS IP 表上限，默认 20000
func NewGlobalRateLimiterFromEnv(logf func(string, ...any)) *GlobalRateLimiter {
	if envTruthy("RATE_LIMIT_DISABLED") {
		if logf != nil {
			logf("全局限流已通过 RATE_LIMIT_DISABLED 关闭")
		}
		return nil
	}
	opts := GlobalRateOptions{
		RPS:    envFloat("RATE_LIMIT_RPS", defaultGlobalRateRPS),
		Burst:  envFloat("RATE_LIMIT_BURST", defaultGlobalRateBurst),
		MaxIPs: int(envFloat("RATE_LIMIT_MAX_IPS", defaultGlobalRateMaxIP)),
		Logf:   logf,
	}
	return NewGlobalRateLimiter(opts)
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

// RefreshFromConfig 从 site_configs 重读 rate_global_rps/burst/max_ips/enabled。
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
	if v, ok := cfgFloat(values["rate_global_rps"]); ok && v > 0 {
		l.rps = v
	}
	if v, ok := cfgFloat(values["rate_global_burst"]); ok && v > 0 {
		l.burst = v
	}
	if v, ok := cfgFloat(values["rate_global_max_ips"]); ok && v > 0 {
		l.maxIPs = int(v)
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

// Allow 判断该 IP 本次请求是否放行。
func (l *GlobalRateLimiter) Allow(ip string) bool {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	// 开关关闭 = 全部放行（不查桶、不计数）。
	if !l.enabled {
		return true
	}

	b, ok := l.buckets[ip]
	if !ok {
		if len(l.buckets) >= l.maxIPs {
			l.evictLocked(now)
			// 清完还是满：放行（宁可漏限一次，也不能把正常用户挡在外面）
			if len(l.buckets) >= l.maxIPs {
				return true
			}
		}
		l.buckets[ip] = &rateBucket{tokens: l.burst - 1, last: now}
		return true
	}

	// 惰性补充：按经过的秒数加令牌，封顶 burst
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens += elapsed * l.rps
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// evictLocked 清理「已经补满」的桶（说明该 IP 长时间没来）。
// 调用方必须持有 l.mu。
func (l *GlobalRateLimiter) evictLocked(now time.Time) {
	// 一个桶从空补满所需时间：满了就等价于从没来过
	full := time.Duration(l.burst/l.rps*float64(time.Second)) + time.Second
	for ip, b := range l.buckets {
		if now.Sub(b.last) > full {
			delete(l.buckets, ip)
		}
	}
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
		if l.Allow(ip) {
			c.Next()
			return
		}
		l.warnThrottled(ip, path)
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
