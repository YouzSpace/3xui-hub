package httpx

// 404 探测封禁的用例（issue #188）。
//
// 覆盖：
//  1. 404 超阈值封禁（默认每分钟 20 次）；
//  2. 封禁期内 429 + Retry-After，到期自动解封；
//  3. 重犯翻倍、封顶 1 小时、24 小时不再犯清零累进；
//  4. 豁免路径（订阅 / 节点 / 健康检查 / 静态资源）不被封；
//  5. 正常路径（命中路由、非 404）不被封；
//  6. 触发封禁写审计（一次封禁一条）；
//  7. 存储故障放行。

import (
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// newProbeTestRouter 构造「探测守卫 + 一个永远 404 的兜底」的最小路由。
func newProbeTestRouter(g *ProbeGuard) *gin.Engine {
	r := gin.New()
	r.Use(g.Handler())
	r.GET("/api/plans", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	r.NoRoute(func(c *gin.Context) { c.String(http.StatusNotFound, "not found") })
	return r
}

func probeCall(r *gin.Engine, ip, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = ip + ":12345"
	r.ServeHTTP(w, req)
	return w
}

// TestProbeGuardBansAfterThreshold：每分钟第 21 次 404 触发封禁，随后请求 429。
func TestProbeGuardBansAfterThreshold(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Unix(0, 0)
	g := NewProbeGuard(ProbeGuardOptions{
		PerMinute: 20,
		Now:       func() time.Time { return now },
	})
	r := newProbeTestRouter(g)

	for i := 0; i < 20; i++ {
		if w := probeCall(r, "1.1.1.1", "/wp-admin"); w.Code != http.StatusNotFound {
			t.Fatalf("第 %d 次 404 不该被封，实际 %d", i+1, w.Code)
		}
	}
	// 第 21 次：本次请求照常返回 404（封禁从下一次开始生效）。
	if w := probeCall(r, "1.1.1.1", "/wp-admin"); w.Code != http.StatusNotFound {
		t.Fatalf("触发封禁的那次请求本身应返回 404，实际 %d", w.Code)
	}
	w := probeCall(r, "1.1.1.1", "/wp-admin")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("封禁后应 429，实际 %d", w.Code)
	}
	ra := w.Header().Get("Retry-After")
	sec, err := strconv.Atoi(ra)
	if err != nil || sec <= 0 || sec > 300 {
		t.Fatalf("首次封禁 Retry-After 应在 1~300 秒，实际 %q", ra)
	}
	if body := w.Body.String(); !containsAll(body, `"code":429`, "已临时封禁", `"data":null`) {
		t.Fatalf("429 响应体格式不对: %s", body)
	}

	// 到期自动解封。
	now = now.Add(5 * time.Minute)
	if w := probeCall(r, "1.1.1.1", "/wp-admin"); w.Code != http.StatusNotFound {
		t.Fatalf("封禁到期后应恢复 404，实际 %d", w.Code)
	}
}

// TestProbeGuardExemptPaths：订阅 / 节点 / 健康检查 / 静态资源 404 也不封。
func TestProbeGuardExemptPaths(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Unix(0, 0)
	g := NewProbeGuard(ProbeGuardOptions{
		PerMinute: 2,
		Now:       func() time.Time { return now },
	})
	r := newProbeTestRouter(g)

	exempt := []string{
		"/api/sub/not-a-token",
		"/api/node-api/whatever",
		"/api/ping",
		"/node-ws",
		"/assets/missing.js",
	}
	for _, path := range exempt {
		for i := 0; i < 10; i++ {
			if w := probeCall(r, "2.2.2.2", path); w.Code != http.StatusNotFound {
				t.Fatalf("豁免路径 %s 第 %d 次不该被封，实际 %d", path, i+1, w.Code)
			}
		}
	}
}

// TestProbeGuardNormalRequestsNotBanned：命中路由的 200 请求不记账、不封。
func TestProbeGuardNormalRequestsNotBanned(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Unix(0, 0)
	g := NewProbeGuard(ProbeGuardOptions{
		PerMinute: 2,
		Now:       func() time.Time { return now },
	})
	r := newProbeTestRouter(g)
	for i := 0; i < 100; i++ {
		if w := probeCall(r, "3.3.3.3", "/api/plans"); w.Code != http.StatusOK {
			t.Fatalf("正常请求第 %d 次不该被封，实际 %d", i+1, w.Code)
		}
	}
}

// TestProbeGuardBanEscalation：重犯翻倍，封顶 1 小时；24 小时不再犯则清零。
func TestProbeGuardBanEscalation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Unix(0, 0)
	g := NewProbeGuard(ProbeGuardOptions{
		PerMinute: 1,
		Now:       func() time.Time { return now },
	})
	r := newProbeTestRouter(g)
	ip := "4.4.4.4"

	// 触发一次封禁并返回本次封禁时长。
	trigger := func() time.Duration {
		t.Helper()
		probeCall(r, ip, "/probe") // 窗口第 1 次，放行
		probeCall(r, ip, "/probe") // 第 2 次，触发封禁
		w := probeCall(r, ip, "/probe")
		if w.Code != http.StatusTooManyRequests {
			t.Fatalf("应处于封禁期，实际 %d", w.Code)
		}
		sec, _ := strconv.Atoi(w.Header().Get("Retry-After"))
		return time.Duration(sec) * time.Second
	}

	if d := trigger(); d != 5*time.Minute {
		t.Fatalf("第 1 次封禁应为 5 分钟，实际 %v", d)
	}
	now = now.Add(5 * time.Minute)
	if d := trigger(); d != 10*time.Minute {
		t.Fatalf("第 2 次封禁应翻倍为 10 分钟，实际 %v", d)
	}
	now = now.Add(10 * time.Minute)
	if d := trigger(); d != 20*time.Minute {
		t.Fatalf("第 3 次封禁应为 20 分钟，实际 %v", d)
	}
	now = now.Add(20 * time.Minute)
	if d := trigger(); d != 40*time.Minute {
		t.Fatalf("第 4 次封禁应为 40 分钟，实际 %v", d)
	}
	now = now.Add(40 * time.Minute)
	if d := trigger(); d != time.Hour {
		t.Fatalf("第 5 次封禁应封顶 1 小时，实际 %v", d)
	}
	now = now.Add(time.Hour)

	// 24 小时不再犯 → 累进清零，回到 5 分钟。
	now = now.Add(25 * time.Hour)
	if d := trigger(); d != 5*time.Minute {
		t.Fatalf("24 小时未再犯后应清零为 5 分钟，实际 %v", d)
	}
}

// TestProbeGuardWritesAudit：触发封禁时写一条审计，封禁期内不重复写。
func TestProbeGuardWritesAudit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Unix(0, 0)
	g := NewProbeGuard(ProbeGuardOptions{
		PerMinute: 1,
		Now:       func() time.Time { return now },
	})
	var events []BanEvent
	g.SetBanAudit(func(ev BanEvent) { events = append(events, ev) })
	r := newProbeTestRouter(g)

	probeCall(r, "5.5.5.5", "/.env") // 第 1 次，放行
	probeCall(r, "5.5.5.5", "/.env") // 第 2 次，触发封禁
	probeCall(r, "5.5.5.5", "/.env") // 封禁期内
	probeCall(r, "5.5.5.5", "/.env")

	if len(events) != 1 {
		t.Fatalf("一次封禁应只写一条审计，实际 %d 条", len(events))
	}
	ev := events[0]
	if ev.Action != BanActionProbe {
		t.Fatalf("action 应为 %q，得到 %q", BanActionProbe, ev.Action)
	}
	if ev.IP != "5.5.5.5" || ev.WindowCount != 2 || ev.Threshold != 1 || ev.Strike != 1 {
		t.Fatalf("审计字段不对: %+v", ev)
	}
	want := "窗口内 2 次请求，阈值 1；第 1 次封禁 5 分钟"
	if got := ev.Detail(); got != want {
		t.Fatalf("审计说明应为 %q，得到 %q", want, got)
	}
}

// errProbeStore 是恒失败的存储，用于验证「存储故障不惩罚」。
type errProbeStore struct{}

func (errProbeStore) Hit(string, time.Time) (int, error) { return 0, errors.New("store down") }
func (errProbeStore) LoadBan(string) (ProbeBanState, bool, error) {
	return ProbeBanState{}, false, errors.New("store down")
}
func (errProbeStore) SaveBan(string, ProbeBanState, time.Time) error {
	return errors.New("store down")
}
func (errProbeStore) Prune(time.Time) {}

// TestProbeGuardStoreFailureAllows：存储故障时全部放行（不惩罚）。
func TestProbeGuardStoreFailureAllows(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Unix(0, 0)
	g := NewProbeGuard(ProbeGuardOptions{
		Store:     errProbeStore{},
		PerMinute: 1,
		Now:       func() time.Time { return now },
	})
	r := newProbeTestRouter(g)
	for i := 0; i < 50; i++ {
		if w := probeCall(r, "6.6.6.6", "/probe"); w.Code != http.StatusNotFound {
			t.Fatalf("存储故障时第 %d 次不该被封，实际 %d", i+1, w.Code)
		}
	}
}

// TestProbeGuardConfigFromDB：rate_probe_per_minute 覆盖默认值；0 表示关闭。
func TestProbeGuardConfigFromDB(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Unix(0, 0)
	g := NewProbeGuard(ProbeGuardOptions{
		PerMinute: 2,
		Now:       func() time.Time { return now },
	})
	g.SetConfigSource((&cfgSourceCounter{cfg: map[string]string{
		"rate_probe_per_minute": "5",
	}}).load)
	g.RefreshFromConfig(t.Context())
	r := newProbeTestRouter(g)

	for i := 0; i < 5; i++ {
		if w := probeCall(r, "7.7.7.7", "/probe"); w.Code != http.StatusNotFound {
			t.Fatalf("阈值 5 的第 %d 次不该被封", i+1)
		}
	}
	probeCall(r, "7.7.7.7", "/probe") // 第 6 次触发封禁
	if w := probeCall(r, "7.7.7.7", "/probe"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("超过库里的阈值应被封，实际 %d", w.Code)
	}
}

// TestProbeGuardDisabledByZero：rate_probe_per_minute=0 时关闭探测封禁。
func TestProbeGuardDisabledByZero(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Unix(0, 0)
	g := NewProbeGuard(ProbeGuardOptions{
		PerMinute: 1,
		Now:       func() time.Time { return now },
	})
	g.SetConfigSource((&cfgSourceCounter{cfg: map[string]string{
		"rate_probe_per_minute": "0",
	}}).load)
	g.RefreshFromConfig(t.Context())
	r := newProbeTestRouter(g)

	for i := 0; i < 30; i++ {
		if w := probeCall(r, "8.8.8.8", "/probe"); w.Code != http.StatusNotFound {
			t.Fatalf("关闭探测封禁后第 %d 次不该被拦，实际 %d", i+1, w.Code)
		}
	}
}

// TestInProbeGuardScope：豁免清单的边界。
func TestInProbeGuardScope(t *testing.T) {
	exempt := []string{"/api/sub/abc", "/api/node-api/x", "/api/ping", "/node-ws", "/assets/a.js"}
	for _, p := range exempt {
		if InProbeGuardScope(p) {
			t.Fatalf("%s 应在豁免清单内", p)
		}
	}
	guarded := []string{"/", "/api/plans", "/wp-admin", "/.env", "/api/sub", "/admin-api/x"}
	for _, p := range guarded {
		if !InProbeGuardScope(p) {
			t.Fatalf("%s 应参与探测记账", p)
		}
	}
}

// TestRecordBanWritesSystemAudit：封禁审计真的落一条 operation_logs（type=system）。
func TestRecordBanWritesSystemAudit(t *testing.T) {
	oplogFake.reset()
	m := NewOperationLogMiddleware(openOpLogFakeDB(t), log.New(io.Discard, "", 0))
	m.RecordBan(BanEvent{
		Action:      BanActionProbe,
		IP:          "1.2.3.4",
		Path:        "/.env",
		Method:      "GET",
		WindowCount: 21,
		Threshold:   20,
		Strike:      1,
		Duration:    5 * time.Minute,
	})
	if n := oplogFake.count(); n != 1 {
		t.Fatalf("触发封禁应写一条审计，实际 %d 条", n)
	}
	// db 为 nil 时静默跳过（只测中间件的局部单测场景）。
	NewOperationLogMiddleware(nil, nil).RecordBan(BanEvent{Action: BanActionRateLimit})
}
