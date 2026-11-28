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
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	defaultGlobalRateRPS   = 10    // 每秒补充的令牌数
	defaultGlobalRateBurst = 30    // 桶容量：允许的瞬时突发
	defaultGlobalRateMaxIP = 20000 // IP 表硬上限，防内存被扫描器打爆
)

// globalRateSkipPrefixes 不参与限流的路径前缀。
//
//   - /api/node-api/：节点 agent 的注册 / 拉配置 / 心跳 / 长轮询，限了会掉线
//   - /api/ping：健康检查（监控探活）
//   - /node-ws：节点长连接通道
var globalRateSkipPrefixes = []string{
	"/api/node-api/",
	"/api/ping",
	"/node-ws",
}

// globalRateScopePrefixes 参与限流的路径前缀（其余静态资源/首页不受影响）。
var globalRateScopePrefixes = []string{
	"/api/",
	"/admin-api/",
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
//	RATE_LIMIT_RPS     每秒补充令牌数，默认 10
//	RATE_LIMIT_BURST   桶容量，默认 30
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

// Allow 判断该 IP 本次请求是否放行。
func (l *GlobalRateLimiter) Allow(ip string) bool {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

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
		if !inAnyPrefix(path, globalRateScopePrefixes) || inAnyPrefix(path, globalRateSkipPrefixes) {
			c.Next()
			return
		}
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
