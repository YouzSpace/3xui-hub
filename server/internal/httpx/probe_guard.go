package httpx

// probe_guard.go 是「404 探测封禁」（issue #188 配套）。
//
// 背景：全局限流按请求总量算，慢速扫描器（几秒一次、专打 /wp-admin、/.env、
// /backup.zip 这类不存在路径）总量不高但持续探测，单靠总量阈值要很久才拦得住。
// 这里单独按「每 IP 每分钟 404 次数」记账：超过阈值即封禁，首次 5 分钟，
// 重犯翻倍，封顶 1 小时；24 小时不再犯则累进清零。
//
// 注意豁免清单：订阅拉取（/api/sub/）、节点心跳（/api/node-api/、/node-ws）、
// 健康检查（/api/ping）、静态资源（/assets/）不记账也不拦截 —— 否则一旦误封
// 会掐断节点心跳与用户订阅。
//
// 存储故障时放行（不惩罚）：计数/封禁读写失败按「未超限」处理，
// 宁可漏封一次，也不能因为一次抖动把整站用户挡在门外。

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	// defaultProbePerMinute 是每 IP 每分钟 404 次数上限。
	defaultProbePerMinute = 20

	// probeBanFirst 是首次封禁时长；之后每次翻倍，封顶 probeBanMax。
	probeBanFirst = 5 * time.Minute
	probeBanMax   = time.Hour

	// probeStrikeReset：距上次封禁结束超过这个时长没再犯，累进清零。
	probeStrikeReset = 24 * time.Hour

	// probeMaxIPs 是内存表上限，防扫描器把内存打爆。
	probeMaxIPs = 20000
)

// probeGuardSkipPrefixes 是探测守卫的豁免路径前缀。
//
// 这些路径 404 也不能封：订阅 token 失效、节点心跳路径变更、健康检查探活、
// 静态资源缺失都是正常现象，封了会误伤节点与用户。
var probeGuardSkipPrefixes = []string{
	"/api/sub/",
	"/api/node-api/",
	"/api/ping",
	"/node-ws",
	"/assets/",
}

// InProbeGuardScope 判断路径是否参与 404 探测记账与拦截。
func InProbeGuardScope(path string) bool {
	return !inAnyPrefix(path, probeGuardSkipPrefixes)
}

// ProbeBanState 是一个 IP 的 404 探测封禁状态。
type ProbeBanState struct {
	// Until 是封禁到期时间（零值 = 未封禁）。
	Until time.Time
	// Strikes 是连续触发封禁的次数（用于翻倍）。
	Strikes int
}

// ProbeStore 是探测计数的存储接缝。生产用 NewMemoryProbeStore。
//
// 任何方法返回错误时，守卫按「存储故障不惩罚」放行本次请求。
type ProbeStore interface {
	// Hit 在固定窗口内记一次 404，返回窗口内累计次数。
	Hit(ip string, now time.Time) (int, error)
	// LoadBan 读取封禁状态；ok=false 表示无记录。
	LoadBan(ip string) (ProbeBanState, bool, error)
	// SaveBan 写入封禁状态；now 用于在表满时清理过期条目。
	SaveBan(ip string, st ProbeBanState, now time.Time) error
	// Prune 清理过期窗口与超过保留期的封禁记录。
	Prune(now time.Time)
}

// MemoryProbeStore 是进程内的探测计数存储（固定 1 分钟窗口）。
type MemoryProbeStore struct {
	mu      sync.Mutex
	windows map[string]*rateWindowEntry
	bans    map[string]*ProbeBanState
	maxIPs  int
}

// NewMemoryProbeStore 构造内存存储。
func NewMemoryProbeStore(maxIPs int) *MemoryProbeStore {
	if maxIPs <= 0 {
		maxIPs = probeMaxIPs
	}
	return &MemoryProbeStore{
		windows: make(map[string]*rateWindowEntry),
		bans:    make(map[string]*ProbeBanState),
		maxIPs:  maxIPs,
	}
}

// Hit 记一次 404 并返回窗口内累计次数。
func (s *MemoryProbeStore) Hit(ip string, now time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	w, ok := s.windows[ip]
	if !ok || !now.Before(w.windowEnd) {
		if !ok && len(s.windows) >= s.maxIPs {
			s.pruneLocked(now)
			// 清完还是满：按「未超限」处理，不因内存压力误封。
			if len(s.windows) >= s.maxIPs {
				return 0, nil
			}
		}
		w = &rateWindowEntry{windowEnd: now.Truncate(rateWindowDuration).Add(rateWindowDuration)}
		s.windows[ip] = w
	}
	w.count++
	return w.count, nil
}

// LoadBan 读取封禁状态。
func (s *MemoryProbeStore) LoadBan(ip string) (ProbeBanState, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.bans[ip]
	if !ok {
		return ProbeBanState{}, false, nil
	}
	return *st, true, nil
}

// SaveBan 写入封禁状态。
func (s *MemoryProbeStore) SaveBan(ip string, st ProbeBanState, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.bans[ip]; !ok && len(s.bans) >= s.maxIPs {
		s.pruneLocked(now)
		if len(s.bans) >= s.maxIPs {
			return fmt.Errorf("probe store: ban table full")
		}
	}
	s.bans[ip] = &st
	return nil
}

// Prune 清理过期条目。
func (s *MemoryProbeStore) Prune(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
}

func (s *MemoryProbeStore) pruneLocked(now time.Time) {
	for ip, w := range s.windows {
		if !now.Before(w.windowEnd) {
			delete(s.windows, ip)
		}
	}
	for ip, st := range s.bans {
		if now.Sub(st.Until) > probeStrikeReset {
			delete(s.bans, ip)
		}
	}
}

// ProbeGuardOptions 是探测守卫的构造参数。零值字段走默认值。
type ProbeGuardOptions struct {
	Store ProbeStore
	// PerMinute 是每 IP 每分钟 404 上限；<=0 用默认值。
	PerMinute int
	MaxIPs    int
	Now       func() time.Time
	Logf      func(string, ...any)
}

// ProbeGuard 是 404 探测封禁中间件。
type ProbeGuard struct {
	store  ProbeStore
	perMin int
	now    func() time.Time
	logf   func(string, ...any)
	audit  BanAuditFunc

	mu         sync.Mutex
	cfgSource  RateConfigSource
	cfgFetched bool
	cfgAt      time.Time
	cfgVersion uint64
}

// NewProbeGuard 构造探测守卫。
func NewProbeGuard(opts ProbeGuardOptions) *ProbeGuard {
	g := &ProbeGuard{
		store:  opts.Store,
		perMin: opts.PerMinute,
		now:    opts.Now,
		logf:   opts.Logf,
	}
	if g.store == nil {
		g.store = NewMemoryProbeStore(opts.MaxIPs)
	}
	if g.perMin <= 0 {
		g.perMin = defaultProbePerMinute
	}
	if g.now == nil {
		g.now = time.Now
	}
	if g.logf == nil {
		g.logf = func(string, ...any) {}
	}
	return g
}

// SetConfigSource 注入 site_configs 读取接缝（读 rate_probe_per_minute）。
func (g *ProbeGuard) SetConfigSource(src RateConfigSource) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.cfgSource = src
	g.cfgFetched = false
	g.mu.Unlock()
}

// SetBanAudit 注入封禁审计回调。
func (g *ProbeGuard) SetBanAudit(fn BanAuditFunc) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.audit = fn
	g.mu.Unlock()
}

// RefreshFromConfig 从 site_configs 重读 rate_probe_per_minute（60 秒缓存 + 版本号）。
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

	values, err := src(ctx, []string{"rate_probe_per_minute"})
	if err != nil {
		g.mu.Lock()
		g.cfgFetched, g.cfgAt = true, g.now()
		g.mu.Unlock()
		return
	}
	g.mu.Lock()
	if v, ok := cfgInt(values["rate_probe_per_minute"]); ok {
		// 显式写 0 = 关闭探测封禁（不记账、不拦截）。
		g.perMin = v
	}
	g.cfgFetched, g.cfgAt, g.cfgVersion = true, g.now(), version
	g.mu.Unlock()
}

// Handler 返回 gin 中间件。必须注册在 r.NoRoute(...) 之前。
func (g *ProbeGuard) Handler() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		if !InProbeGuardScope(path) {
			c.Next()
			return
		}
		g.RefreshFromConfig(c.Request.Context())

		g.mu.Lock()
		perMin := g.perMin
		audit := g.audit
		g.mu.Unlock()
		if perMin <= 0 {
			c.Next()
			return
		}

		ip := c.ClientIP()
		now := g.now()

		// 封禁期内直接拒，不再记账。
		if st, ok, err := g.store.LoadBan(ip); err == nil && ok && now.Before(st.Until) {
			g.abortBanned(c, st.Until.Sub(now))
			return
		}

		c.Next()

		// 只对真实 404 记账。路由命中（含 SPA fallback 的 index.html）不在此列。
		if c.Writer.Status() != http.StatusNotFound {
			return
		}
		g.observe(ip, path, c.Request.Method, perMin, audit)
	}
}

// observe 记一次 404；超阈值时触发封禁并写审计。
//
// 存储故障（Hit/LoadBan/SaveBan 报错）一律放行，不惩罚。
func (g *ProbeGuard) observe(ip, path, method string, perMin int, audit BanAuditFunc) {
	now := g.now()
	count, err := g.store.Hit(ip, now)
	if err != nil || count <= perMin {
		return
	}

	st, ok, err := g.store.LoadBan(ip)
	if err != nil {
		return
	}
	strikes := 1
	if ok {
		if now.Sub(st.Until) >= probeStrikeReset {
			// 24 小时没再犯：累进清零，从首次封禁重新算。
			strikes = 1
		} else {
			strikes = st.Strikes + 1
		}
	}
	dur := probeBanDuration(strikes)
	next := ProbeBanState{Until: now.Add(dur), Strikes: strikes}
	if err := g.store.SaveBan(ip, next, now); err != nil {
		g.logf("404 探测封禁写入失败，本次放行 ip=%s: %v", ip, err)
		return
	}

	ev := BanEvent{
		Action:      BanActionProbe,
		IP:          ip,
		Path:        path,
		Method:      method,
		WindowCount: count,
		Threshold:   perMin,
		Strike:      strikes,
		Duration:    dur,
		At:          now,
	}
	if audit != nil {
		audit(ev)
	}
}

// probeBanDuration 按连续触发次数算封禁时长：5、10、20、40、60（封顶 1 小时）。
func probeBanDuration(strikes int) time.Duration {
	if strikes <= 1 {
		return probeBanFirst
	}
	d := probeBanFirst
	for i := 1; i < strikes; i++ {
		d *= 2
		if d >= probeBanMax {
			return probeBanMax
		}
	}
	return d
}

// abortBanned 输出 429 + Retry-After。
func (g *ProbeGuard) abortBanned(c *gin.Context, retry time.Duration) {
	sec := int(retry / time.Second)
	if sec < 1 {
		sec = 1
	}
	c.Header("Retry-After", strconv.Itoa(sec))
	c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
		"code": 429,
		"msg":  fmt.Sprintf("请求过于频繁，已临时封禁，请在 %s后重试", humanBanDuration(retry)),
		"data": nil,
	})
}
