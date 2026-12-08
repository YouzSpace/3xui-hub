package httpx

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// 安全审计 6.2：单 IP 突发必须被挡住，但节点心跳与静态资源不能被误伤。
func TestGlobalRateLimiterTokenBucket(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewGlobalRateLimiter(GlobalRateOptions{
		RPS:    1, // 每秒补 1 个
		Burst:  3, // 桶容量 3
		MaxIPs: 100,
		Now:    func() time.Time { return now },
	})

	// 突发 3 次放行（桶正好空掉）
	for i := 0; i < 3; i++ {
		if !l.Allow("1.1.1.1") {
			t.Fatalf("第 %d 次不该被拒（桶容量 3）", i+1)
		}
	}
	// 第 4 次拒
	if l.Allow("1.1.1.1") {
		t.Fatal("第 4 次应被拒（桶已空）")
	}
	// 换个 IP 不受影响
	if !l.Allow("2.2.2.2") {
		t.Fatal("另一个 IP 不该受影响")
	}
	// 过 2 秒补 2 个令牌
	now = now.Add(2 * time.Second)
	if !l.Allow("1.1.1.1") {
		t.Fatal("过 2 秒后应能再放行")
	}
	if !l.Allow("1.1.1.1") {
		t.Fatal("第 2 个补回的令牌应放行")
	}
	if l.Allow("1.1.1.1") {
		t.Fatal("补回的 2 个令牌用完后应再次拒绝")
	}
}

// 桶补满后不会再继续累加（防长时间静默后一次放出巨量请求）。
func TestGlobalRateLimiterCapsAtBurst(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewGlobalRateLimiter(GlobalRateOptions{
		RPS: 1000, Burst: 5, MaxIPs: 10,
		Now: func() time.Time { return now },
	})
	if !l.Allow("9.9.9.9") {
		t.Fatal("首次应放行")
	}
	now = now.Add(time.Hour) // 静默一小时
	allowed := 0
	for i := 0; i < 50; i++ {
		if l.Allow("9.9.9.9") {
			allowed++
		}
	}
	if allowed != 5 {
		t.Fatalf("静默后最多补满 burst=5，实际放行 %d", allowed)
	}
}

// 路径范围：/api/ 与 /admin-api/ 受限；节点心跳、健康检查、静态资源不受限。
func TestGlobalRateLimitHandlerScope(t *testing.T) {
	gin.SetMode(gin.TestMode)

	blocked := make(chan string, 64)
	l := NewGlobalRateLimiter(GlobalRateOptions{
		RPS: 0.001, Burst: 1, MaxIPs: 10,
		Logf: func(f string, a ...any) { blocked <- f },
	})

	r := gin.New()
	r.Use(l.Handler())
	r.GET("/*any", func(c *gin.Context) { c.String(http.StatusOK, "ok") })

	do := func(path string) int {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", path, nil)
		req.RemoteAddr = "5.5.5.5:1234"
		r.ServeHTTP(w, req)
		return w.Code
	}

	cases := []struct {
		path string
		want int
		why  string
	}{
		// 同一 IP 的第一次请求都用掉唯一的令牌，所以「受限路径」第二次必 429
		{"/api/plans", http.StatusOK, "首访放行"},
		{"/api/plans", http.StatusTooManyRequests, "超过桶容量必须 429"},
		{"/admin-api/nodes", http.StatusTooManyRequests, "管理端同样受限"},
		// 2026-12 起根路径也受限：扫描器打 /admin123、/backup.zip 不能再绕过
		{"/admin123", http.StatusTooManyRequests, "根路径扫描受限"},
		{"/backup.zip", http.StatusTooManyRequests, "扫描备份文件受限"},
		{"/", http.StatusTooManyRequests, "首页同样计数（令牌已耗尽）"},
		// 节点 agent 心跳不能被限 —— 限了节点会掉线
		{"/api/node-api/config", http.StatusOK, "节点拉配置永不限流"},
		{"/api/node-api/alive", http.StatusOK, "节点心跳永不限流"},
		{"/api/ping", http.StatusOK, "健康检查不限流"},
		// 静态资源不参与（浏览器首屏批量请求，限了会拖死正常用户）
		{"/assets/app.js", http.StatusOK, "静态资源不限流"},
		{"/favicon.ico", http.StatusOK, "favicon 不限流"},
		{"/images/world.svg", http.StatusOK, "图片不限流"},
	}

	for _, tc := range cases {
		if got := do(tc.path); got != tc.want {
			t.Fatalf("%s（%s）: status=%d，期望 %d", tc.path, tc.why, got, tc.want)
		}
	}
}

// 被限流的响应必须是真 429 + 统一错误信封（前端读 body.code）。
func TestGlobalRateLimitResponseShape(t *testing.T) {
	gin.SetMode(gin.TestMode)
	l := NewGlobalRateLimiter(GlobalRateOptions{RPS: 0.001, Burst: 1, MaxIPs: 10})

	r := gin.New()
	r.Use(l.Handler())
	r.GET("/api/plans", func(c *gin.Context) { c.String(http.StatusOK, "ok") })

	call := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/plans", nil)
		req.RemoteAddr = "7.7.7.7:999"
		r.ServeHTTP(w, req)
		return w
	}
	if w := call(); w.Code != http.StatusOK {
		t.Fatalf("首访应 200，实际 %d", w.Code)
	}
	w := call()
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("第二次应 429，实际 %d", w.Code)
	}
	if body := w.Body.String(); !containsAll(body, `"code":429`, `"msg"`, `"data":null`) {
		t.Fatalf("429 响应体格式不对: %s", body)
	}
}

// IP 表达到上限时不能把正常用户挡在外面（宁可漏限一次）。
func TestGlobalRateLimiterEvictsWhenFull(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewGlobalRateLimiter(GlobalRateOptions{
		RPS: 1, Burst: 1, MaxIPs: 2,
		Now: func() time.Time { return now },
	})
	// 塞满两个 IP
	l.Allow("a")
	l.Allow("b")
	// 静默足够久，旧桶应被清掉
	now = now.Add(time.Hour)
	if !l.Allow("c") {
		t.Fatal("旧桶清理后新 IP 必须放行")
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
