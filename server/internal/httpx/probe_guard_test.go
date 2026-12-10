package httpx

// probe_guard_test.go 覆盖 404 探测惩罚（Issue #187 追加）。
//
// 核心口径（用户 2026-12-10）：「按分钟算，每分钟不超过 8 次」。
// 测试全部以「每分钟」为唯一量纲，不出现每秒折算。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// probeFixture 是一个带假时钟的 ProbeGuard。
type probeFixture struct {
	guard *ProbeGuard
	now   time.Time
}

func newProbeFixture(t *testing.T, perMinute int64) *probeFixture {
	t.Helper()
	f := &probeFixture{now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	clock := func() time.Time { return f.now }
	f.guard = NewProbeGuard(ProbeGuardOptions{
		PerMinute: perMinute,
		Now:       clock,
		Logf:      t.Logf,
	})
	return f
}

// TestProbeGuardBansAfterEightProbes 验证：第 9 次 404 触发封禁（每分钟 8 次）。
func TestProbeGuardBansAfterEightProbes(t *testing.T) {
	f := newProbeFixture(t, probePerMinute)
	ctx := context.Background()
	ip := "203.0.113.9"

	for i := 1; i <= probePerMinute; i++ {
		f.guard.Observe(ctx, ip)
		if banned, _ := f.guard.Blocked(ip); banned {
			t.Fatalf("第 %d 次 404 不该封禁（上限 %d）", i, probePerMinute)
		}
	}
	// 第 9 次（超过 8）→ 封
	f.guard.Observe(ctx, ip)
	if banned, retry := f.guard.Blocked(ip); !banned {
		t.Fatalf("第 %d 次 404 应触发封禁", probePerMinute+1)
	} else if retry <= 0 || retry > probeBanBase {
		t.Fatalf("封禁剩余时间应在 (0, %v] 内，得到 %v", probeBanBase, retry)
	}
}

// TestProbeGuardUnbansNextMinute 验证：跨过 1 分钟**计数窗口**后仍封着
// （封禁时长是 probeBanBase，不是窗口剩余时间），到 probeBanBase 才解封。
func TestProbeGuardUnbansNextMinute(t *testing.T) {
	f := newProbeFixture(t, 3)
	ctx := context.Background()
	ip := "203.0.113.10"

	for i := 0; i < 4; i++ {
		f.guard.Observe(ctx, ip)
	}
	if banned, _ := f.guard.Blocked(ip); !banned {
		t.Fatal("应已封禁")
	}

	f.now = f.now.Add(time.Minute + time.Second)
	if banned, _ := f.guard.Blocked(ip); !banned {
		t.Fatal("跨过计数窗口后仍应封禁（封禁时长独立于窗口）")
	}

	f.now = f.now.Add(probeBanBase)
	if banned, _ := f.guard.Blocked(ip); banned {
		t.Fatal("超过 probeBanBase 后应解封")
	}
}

// TestProbeGuardUnbansAfterBanDuration 验证：封禁是**固定时长**（10 分钟起），
// 不是「封到当前分钟结束」。
//
// 用户口径（2026-12-10）：「404 必须封一段时间」。旧实现只封到窗口结束（≤60 秒），
// 攻击者等一分钟就能继续，那只是限速不是封禁。
func TestProbeGuardUnbansAfterBanDuration(t *testing.T) {
	f := newProbeFixture(t, 3)
	ctx := context.Background()
	ip := "203.0.113.11"

	for i := 0; i < 4; i++ {
		f.guard.Observe(ctx, ip)
	}
	banned, retry := f.guard.Blocked(ip)
	if !banned {
		t.Fatal("应已封禁")
	}
	// 首次封禁时长应为 probeBanBase（10 分钟），不是窗口剩余（≤1 分钟）。
	if retry < probeBanBase-time.Second {
		t.Fatalf("首次封禁应约 %v，实际只剩 %v（说明还在按窗口封）", probeBanBase, retry)
	}

	// 封禁期内：跨过 1 分钟窗口仍然封着。
	f.now = f.now.Add(time.Minute + time.Second)
	if banned, _ := f.guard.Blocked(ip); !banned {
		t.Fatal("跨过 1 分钟窗口后仍应封禁（固定时长，不是窗口时长）")
	}

	// 超过 10 分钟后解封。
	f.now = f.now.Add(probeBanBase)
	if banned, _ := f.guard.Blocked(ip); banned {
		t.Fatal("超过封禁时长后应解封")
	}
}

// TestProbeGuardEscalatesOnRepeat 验证：重犯时长翻倍（10min → 20min → 40min），封顶 24h。
func TestProbeGuardEscalatesOnRepeat(t *testing.T) {
	f := newProbeFixture(t, 1)
	ctx := context.Background()
	ip := "203.0.113.12"

	// 第 1 次封禁：10 分钟。
	f.guard.Observe(ctx, ip)
	f.guard.Observe(ctx, ip)
	_, retry1 := f.guard.Blocked(ip)
	if retry1 < probeBanBase-time.Second {
		t.Fatalf("第 1 次封禁应约 %v，实际 %v", probeBanBase, retry1)
	}

	// 解封后再犯：应翻倍到 20 分钟（需要先让计数窗口过期，否则 count 早已超限）。
	f.now = f.now.Add(probeBanBase + time.Second)
	if banned, _ := f.guard.Blocked(ip); banned {
		t.Fatal("前置条件：应已解封")
	}
	// 跨过计数窗口，重新攒 404。
	f.now = f.now.Add(probeWindow + time.Second)
	f.guard.Observe(ctx, ip)
	f.guard.Observe(ctx, ip)
	_, retry2 := f.guard.Blocked(ip)
	if retry2 < 2*probeBanBase-time.Second {
		t.Fatalf("第 2 次封禁应约 %v（翻倍），实际 %v", 2*probeBanBase, retry2)
	}
}

// TestProbeGuardBanCappedAtMax 验证：持续重犯不会无限翻倍，封顶 probeBanMax。
func TestProbeGuardBanCappedAtMax(t *testing.T) {
	f := newProbeFixture(t, 1)
	ctx := context.Background()
	ip := "203.0.113.13"

	var last time.Duration
	for round := 0; round < 20; round++ {
		// 跨过计数窗口后重新攒 404（每次只打 2 次，超过 limit=1）。
		f.now = f.now.Add(probeWindow + time.Second)
		f.guard.Observe(ctx, ip)
		f.guard.Observe(ctx, ip)
		_, last = f.guard.Blocked(ip)
		// 立即解封以便下一轮（把时钟推到封禁之后）。
		f.now = f.now.Add(last + time.Second)
	}
	if last > probeBanMax {
		t.Fatalf("封禁时长不该超过封顶 %v，实际 %v", probeBanMax, last)
	}
}

// TestProbeGuardStrikesForgotten 验证：24 小时不再犯则清零累进，下次从 base 开始。
func TestProbeGuardStrikesForgotten(t *testing.T) {
	f := newProbeFixture(t, 1)
	ctx := context.Background()
	ip := "203.0.113.14"

	// 先攒到第 3 级。
	for round := 0; round < 3; round++ {
		f.now = f.now.Add(probeWindow + time.Second)
		f.guard.Observe(ctx, ip)
		f.guard.Observe(ctx, ip)
		_, d := f.guard.Blocked(ip)
		f.now = f.now.Add(d + time.Second)
	}

	// 过了 probeBanForget 不再犯：累进清零。
	f.now = f.now.Add(probeBanForget + time.Minute)
	f.now = f.now.Add(probeWindow + time.Second)
	f.guard.Observe(ctx, ip)
	f.guard.Observe(ctx, ip)
	_, retry := f.guard.Blocked(ip)
	if retry < probeBanBase-time.Second || retry > probeBanBase+time.Second {
		t.Fatalf("24h 不再犯后应回到 base=%v，实际 %v", probeBanBase, retry)
	}
}

// TestProbeGuardPerIPIndependent 验证：不同 IP 各自计数，互不牵连。
func TestProbeGuardPerIPIndependent(t *testing.T) {
	f := newProbeFixture(t, 2)
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		f.guard.Observe(ctx, "198.51.100.1")
	}
	if banned, _ := f.guard.Blocked("198.51.100.1"); !banned {
		t.Fatal("IP1 应被封")
	}
	if banned, _ := f.guard.Blocked("198.51.100.2"); banned {
		t.Fatal("IP2 不该被牵连")
	}
}

// TestProbeGuardSharedExitHigherLimit 验证：共享出口阈值放大（×10）。
func TestProbeGuardSharedExitHigherLimit(t *testing.T) {
	f := newProbeFixture(t, 2)
	f.guard.SetSharedExitProbe(func(ip string) bool { return ip == "10.0.0.1" })
	ctx := context.Background()

	// 共享出口 2×10=20：打 20 次不封
	for i := 0; i < 20; i++ {
		f.guard.Observe(ctx, "10.0.0.1")
	}
	if banned, _ := f.guard.Blocked("10.0.0.1"); banned {
		t.Fatal("共享出口在放大阈值内不该被封")
	}
	// 第 21 次封
	f.guard.Observe(ctx, "10.0.0.1")
	if banned, _ := f.guard.Blocked("10.0.0.1"); !banned {
		t.Fatal("共享出口超过放大阈值应被封")
	}
}

// TestProbeGuardStoreErrorDoesNotBan 验证：计数存储故障时放行，不误伤正常用户。
func TestProbeGuardStoreErrorDoesNotBan(t *testing.T) {
	f := newProbeFixture(t, 1)
	f.guard.SetStore(errStore{})
	ctx := context.Background()

	for i := 0; i < 10; i++ {
		f.guard.Observe(ctx, "203.0.113.77")
	}
	if banned, _ := f.guard.Blocked("203.0.113.77"); banned {
		t.Fatal("存储故障时不该封禁（安全组件故障不能误伤用户）")
	}
}

// TestProbeGuardScopeExcludesAssets 验证：/assets/ 下的 404 不计账（发版后旧哈希文件）。
func TestProbeGuardScopeExcludesAssets(t *testing.T) {
	cases := map[string]bool{
		"/assets/index-oldhash.js": false, // 豁免
		"/env.js":                  true,  // 记账（扫描器猜别的面板）
		"/config.json":             true,
		"/config.js":               true,
		"/api/v1/guest/comm/config": true,
		"/favicon.ico":             false, // skip 前缀
		"/robots.txt":              false,
		"/api/node-api/config":     false, // 节点通道不记账
		"/api/sub/abc":             false, // 订阅分发不记账
	}
	for p, want := range cases {
		if got := InProbeGuardScope(p); got != want {
			t.Errorf("InProbeGuardScope(%q)=%v，期望 %v", p, got, want)
		}
	}
}

// TestGlobalRateScopeExcludesOnlyRealAssets 验证：全局限流只豁免真实静态目录下的资源，
// 根级的假 js（/env.js、/config.js）不再被扩展名豁免放过。
func TestGlobalRateScopeExcludesOnlyRealAssets(t *testing.T) {
	cases := map[string]bool{
		"/assets/index-abc.js": false, // 真实静态资源，豁免
		"/images/clash.png":    false,
		"/vendor/altcha.js":    false,
		"/icons.svg":           false,
		"/env.js":              true, // 假静态文件，参与限流
		"/config.js":           true,
		"/config.json":         true,
		"/api/plans":           true,
		"/api/sub/abc":         false,
		"/api/node-api/config": false,
	}
	for p, want := range cases {
		if got := InGlobalRateScope(p); got != want {
			t.Errorf("InGlobalRateScope(%q)=%v，期望 %v", p, got, want)
		}
	}
}

// TestProbeGuardHandlerBansAndReturns429 验证中间件行为：封禁中的请求直接 429 + Retry-After。
func TestProbeGuardHandlerBansAndReturns429(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := newProbeFixture(t, 1)

	r := gin.New()
	r.Use(f.guard.Handler())
	r.NoRoute(func(c *gin.Context) { c.Status(http.StatusNotFound) })

	// 第 1 次 404：记账但不封
	w1 := httptest.NewRecorder()
	r.ServeHTTP(w1, httptest.NewRequest(http.MethodGet, "/env.js", nil))
	if w1.Code != http.StatusNotFound {
		t.Fatalf("首次请求应为 404，得到 %d", w1.Code)
	}

	// 第 2 次：超过 1 次上限 → 本次仍是 404（记账在响应后），但之后封禁
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/config.js", nil))

	// 第 3 次：封禁中 → 429
	w3 := httptest.NewRecorder()
	r.ServeHTTP(w3, httptest.NewRequest(http.MethodGet, "/config.json", nil))
	if w3.Code != http.StatusTooManyRequests {
		t.Fatalf("封禁中的请求应为 429，得到 %d", w3.Code)
	}
	if w3.Header().Get("Retry-After") == "" {
		t.Fatal("429 应带 Retry-After 头")
	}
}

// TestProbeGuardBanDoesNotBlockExemptPaths 验证封禁期间**豁免路径照常放行**。
//
// 这条是线上实测踩出来的坑（2026-12-10）：初版封禁不看路径，把 /api/sub/、
// /api/node-api/ 也一起 429 了 —— 被扫的 IP 只要和节点同出口，节点心跳就被掐断，
// 节点直接掉线。订阅分发与节点通道必须永远放行。
func TestProbeGuardBanDoesNotBlockExemptPaths(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := newProbeFixture(t, 1)

	r := gin.New()
	r.Use(f.guard.Handler())
	// 豁免路径注册成正常路由（200），非豁免路径走 404 记账。
	for _, p := range []string{"/api/sub/abc", "/api/node-api/config", "/api/ping", "/assets/x.js"} {
		r.GET(p, func(c *gin.Context) { c.Status(http.StatusOK) })
	}
	r.NoRoute(func(c *gin.Context) { c.Status(http.StatusNotFound) })

	// 先把这个 IP 打成封禁状态。
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/env.js", nil))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/config.js", nil))
	if banned, _ := f.guard.Blocked("192.0.2.1"); !banned {
		t.Fatal("前置条件：该 IP 应已封禁")
	}

	// 封禁中：豁免路径必须仍是 200。
	for _, p := range []string{"/api/sub/abc", "/api/node-api/config", "/api/ping", "/assets/x.js"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		if w.Code == http.StatusTooManyRequests {
			t.Fatalf("封禁中豁免路径 %s 不该 429（会让节点掉线/订阅中断）", p)
		}
	}

	// 封禁中：非豁免路径仍要 429（封禁本身有效）。
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/wp-admin", nil))
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("封禁中非豁免路径应 429，得到 %d", w.Code)
	}
}

// errStore 是永远报错的计数后端（模拟 DB 故障）。
type errStore struct{}

func (errStore) BumpWindow(context.Context, string, time.Duration) (int64, time.Time, error) {
	return 0, time.Time{}, context.DeadlineExceeded
}
