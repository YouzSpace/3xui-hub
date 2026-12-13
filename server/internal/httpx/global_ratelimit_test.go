package httpx

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// 安全审计 6.2（2026-12 重写）：固定窗口计数下，慢扫必须被拦。
//
// 这是本次重写的核心回归：原令牌桶按 elapsed*rps 补令牌，6 次/秒的持续扫描
// （每秒消耗 6、每秒补 5）在 20 RPS 配置下永远补得上，永不触发。固定窗口
// 只看「这一分钟来了多少次」，360 次必然撞线 300。
func TestGlobalRateLimiterSlowScanBlocked(t *testing.T) {
	now := time.Unix(0, 0) // 整分钟边界
	l := NewGlobalRateLimiter(GlobalRateOptions{
		PerMinute: 300,
		MaxIPs:    100,
		Now:       func() time.Time { return now },
	})

	blocked := false
	// 6 次/秒持续 60 秒 = 360 次，超过每分钟 300 的阈值。
	for sec := 0; sec < 60 && !blocked; sec++ {
		for i := 0; i < 6; i++ {
			if !l.Allow("4.4.4.4") {
				blocked = true
				break
			}
			now = now.Add(150 * time.Millisecond)
		}
	}
	if !blocked {
		t.Fatal("6 次/秒持续 60 秒（360 次）必须被拦，实际全程放行")
	}
}

// 正常用户（一分钟几十次页面/接口请求）不能被误伤。
func TestGlobalRateLimiterNormalUserAllowed(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewGlobalRateLimiter(GlobalRateOptions{
		PerMinute: 300,
		MaxIPs:    100,
		Now:       func() time.Time { return now },
	})
	for i := 0; i < 60; i++ {
		if !l.Allow("8.8.8.8") {
			t.Fatalf("正常用户第 %d 次请求不该被拒", i+1)
		}
		now = now.Add(time.Second)
	}
	// 换分钟窗口后继续正常访问也不受影响。
	now = now.Add(2 * time.Minute)
	for i := 0; i < 60; i++ {
		if !l.Allow("8.8.8.8") {
			t.Fatalf("新窗口第 %d 次请求不该被拒", i+1)
		}
	}
}

// 窗口按整分钟重置：上一分钟打满，下一分钟重新计数。
func TestGlobalRateLimiterWindowResets(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewGlobalRateLimiter(GlobalRateOptions{
		PerMinute: 2, MaxIPs: 10,
		Now: func() time.Time { return now },
	})
	if !l.Allow("3.3.3.3") || !l.Allow("3.3.3.3") {
		t.Fatal("前两次应放行")
	}
	if l.Allow("3.3.3.3") {
		t.Fatal("第 3 次应超阈值")
	}
	// 越过封禁期与窗口边界后重新计数。
	now = now.Add(6 * time.Minute)
	if !l.Allow("3.3.3.3") {
		t.Fatal("新窗口应重新放行")
	}
}

// 封禁累进：第 1、2 次各 5 分钟，第 3 次起 30 分钟。
func TestGlobalRateLimiterBanEscalation(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewGlobalRateLimiter(GlobalRateOptions{
		PerMinute:  2,
		BanMinutes: 30,
		MaxIPs:     10,
		Now:        func() time.Time { return now },
	})

	triggerBan := func() RateDecision {
		t.Helper()
		// 新窗口内先放行 2 次，第 3 次触发封禁。
		if d := l.Check("9.9.9.9", "/api/plans", "GET"); !d.Allowed || d.Banned {
			t.Fatalf("窗口第 1 次应放行，得到 %+v", d)
		}
		if d := l.Check("9.9.9.9", "/api/plans", "GET"); !d.Allowed || d.Banned {
			t.Fatalf("窗口第 2 次应放行，得到 %+v", d)
		}
		d := l.Check("9.9.9.9", "/api/plans", "GET")
		if d.Allowed || !d.Banned {
			t.Fatalf("第 3 次应触发封禁，得到 %+v", d)
		}
		return d
	}

	if d := triggerBan(); d.RetryAfter != 5*time.Minute {
		t.Fatalf("第 1 次封禁应为 5 分钟，实际 %v", d.RetryAfter)
	}
	// 封禁期内直接拒，不续期。
	if d := l.Check("9.9.9.9", "/api/plans", "GET"); d.Allowed || d.RetryAfter > 5*time.Minute {
		t.Fatalf("封禁期内应拒绝且不续期，得到 %+v", d)
	}

	now = now.Add(5 * time.Minute) // 第一次封禁到期
	if d := triggerBan(); d.RetryAfter != 5*time.Minute {
		t.Fatalf("第 2 次封禁应为 5 分钟，实际 %v", d.RetryAfter)
	}

	now = now.Add(5 * time.Minute) // 第二次封禁到期
	if d := triggerBan(); d.RetryAfter != 30*time.Minute {
		t.Fatalf("第 3 次封禁应为 30 分钟，实际 %v", d.RetryAfter)
	}
}

// 触发封禁的那一刻写审计，且每个封禁只写一条（不逐请求写）。
func TestGlobalRateLimiterBanWritesAudit(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewGlobalRateLimiter(GlobalRateOptions{
		PerMinute: 1, MaxIPs: 10,
		Now: func() time.Time { return now },
	})
	var events []BanEvent
	l.SetBanAudit(func(ev BanEvent) { events = append(events, ev) })

	l.Check("7.7.7.7", "/wp-admin", "GET") // 1 次，放行
	l.Check("7.7.7.7", "/wp-admin", "GET") // 2 次，触发封禁
	l.Check("7.7.7.7", "/wp-admin", "GET") // 封禁期内，不再写
	l.Check("7.7.7.7", "/wp-admin", "GET")

	if len(events) != 1 {
		t.Fatalf("一次封禁应只写一条审计，实际 %d 条", len(events))
	}
	ev := events[0]
	if ev.Action != BanActionRateLimit {
		t.Fatalf("action 应为 %q，得到 %q", BanActionRateLimit, ev.Action)
	}
	if ev.IP != "7.7.7.7" || ev.WindowCount != 2 || ev.Threshold != 1 || ev.Strike != 1 {
		t.Fatalf("审计字段不对: %+v", ev)
	}
	want := "窗口内 2 次请求，阈值 1；第 1 次封禁 5 分钟"
	if got := ev.Detail(); got != want {
		t.Fatalf("审计说明应为 %q，得到 %q", want, got)
	}
}

// 路径范围：全站受限；节点心跳、健康检查、静态资源不受限。
func TestGlobalRateLimitHandlerScope(t *testing.T) {
	gin.SetMode(gin.TestMode)

	l := NewGlobalRateLimiter(GlobalRateOptions{PerMinute: 1, MaxIPs: 10})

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
		// 同一 IP 的第一次请求用掉唯一额度，所以「受限路径」第二次必 429
		{"/api/plans", http.StatusOK, "首访放行"},
		{"/api/plans", http.StatusTooManyRequests, "超过每分钟上限必须 429"},
		{"/admin-api/nodes", http.StatusTooManyRequests, "管理端同样受限"},
		// 2026-12 起根路径也受限：扫描器打 /admin123、/backup.zip 不能再绕过
		{"/admin123", http.StatusTooManyRequests, "根路径扫描受限"},
		{"/backup.zip", http.StatusTooManyRequests, "扫描备份文件受限"},
		{"/", http.StatusTooManyRequests, "首页同样计数（额度已耗尽）"},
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

// 被限流的响应必须是真 429 + Retry-After + 中文提示 + 统一错误信封。
func TestGlobalRateLimitResponseShape(t *testing.T) {
	gin.SetMode(gin.TestMode)
	l := NewGlobalRateLimiter(GlobalRateOptions{PerMinute: 1, MaxIPs: 10})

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
	if body := w.Body.String(); !containsAll(body, `"code":429`, `"msg"`, `"data":null`, "已临时封禁") {
		t.Fatalf("429 响应体格式不对: %s", body)
	}
	ra := w.Header().Get("Retry-After")
	sec, err := strconv.Atoi(ra)
	if err != nil || sec <= 0 {
		t.Fatalf("Retry-After 应为正整数秒，实际 %q", ra)
	}
	if sec > 300 {
		t.Fatalf("首次封禁的 Retry-After 不应超过 300 秒，实际 %d", sec)
	}
}

// IP 表达到上限时不能把正常用户挡在外面（宁可漏限一次）。
func TestGlobalRateLimiterEvictsWhenFull(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewGlobalRateLimiter(GlobalRateOptions{
		PerMinute: 1, MaxIPs: 2,
		Now: func() time.Time { return now },
	})
	// 塞满两个 IP
	l.Allow("a")
	l.Allow("b")
	// 窗口过期后旧表应被清掉
	now = now.Add(2 * time.Minute)
	if !l.Allow("c") {
		t.Fatal("旧窗口清理后新 IP 必须放行")
	}
}

// 环境变量构造：键名/换算/开关是部署时的唯一入口，写错一个字符就会静默回退默认值。
func TestNewGlobalRateLimiterFromEnv(t *testing.T) {
	clear := func() {
		for _, k := range []string{
			"RATE_LIMIT_DISABLED", "RATE_LIMIT_PER_MINUTE", "RATE_LIMIT_RPS",
			"RATE_LIMIT_BAN_MINUTES", "RATE_LIMIT_MAX_IPS",
		} {
			t.Setenv(k, "")
		}
	}

	t.Run("默认值", func(t *testing.T) {
		clear()
		l := NewGlobalRateLimiterFromEnv(nil)
		if l == nil {
			t.Fatal("未关闭时应返回限流器")
		}
		if l.perMin != 300 || l.banMin != 30 || l.maxIPs != 20000 {
			t.Fatalf("默认值应为 300/30/20000，得到 %d/%d/%d", l.perMin, l.banMin, l.maxIPs)
		}
	})

	t.Run("每分钟上限与封禁时长", func(t *testing.T) {
		clear()
		t.Setenv("RATE_LIMIT_PER_MINUTE", "40")
		t.Setenv("RATE_LIMIT_BAN_MINUTES", "45")
		l := NewGlobalRateLimiterFromEnv(nil)
		if l.perMin != 40 || l.banMin != 45 {
			t.Fatalf("应为 40/45，得到 %d/%d", l.perMin, l.banMin)
		}
	})

	t.Run("旧键RPS换算", func(t *testing.T) {
		clear()
		t.Setenv("RATE_LIMIT_RPS", "2")
		l := NewGlobalRateLimiterFromEnv(nil)
		if l.perMin != 120 {
			t.Fatalf("RPS=2 应换算为每分钟 120，得到 %d", l.perMin)
		}
	})

	t.Run("显式关闭", func(t *testing.T) {
		clear()
		t.Setenv("RATE_LIMIT_DISABLED", "1")
		if l := NewGlobalRateLimiterFromEnv(nil); l != nil {
			t.Fatal("RATE_LIMIT_DISABLED=1 应返回 nil")
		}
	})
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

// TestGlobalRateLimiterBannedWithoutCounting 钉死只读预检语义：
// Banned 不计数、不续期，封禁到期后自动恢复；供节点鉴权在查库前使用（M12）。
func TestGlobalRateLimiterBannedWithoutCounting(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	l := NewGlobalRateLimiter(GlobalRateOptions{PerMinute: 1, BanMinutes: 5, Now: clock})

	if _, banned := l.Banned("203.0.113.9"); banned {
		t.Fatal("未触发封禁时 Banned 应为 false")
	}
	if !l.Allow("203.0.113.9") {
		t.Fatal("第一次请求应放行")
	}
	if l.Allow("203.0.113.9") {
		t.Fatal("第二次请求应触发封禁")
	}
	retry, banned := l.Banned("203.0.113.9")
	if !banned || retry <= 0 {
		t.Fatalf("封禁期内 Banned 应返回 true + 剩余时长，得到 banned=%v retry=%v", banned, retry)
	}
	// 反复预检不能把封禁时间越推越长。
	for i := 0; i < 10; i++ {
		if _, again := l.Banned("203.0.113.9"); !again {
			t.Fatal("封禁期内重复预检不应解除封禁")
		}
	}
	if later, _ := l.Banned("203.0.113.9"); later > retry {
		t.Fatalf("Banned 不应延长封禁：%v > %v", later, retry)
	}
	now = now.Add(6 * time.Minute)
	if _, banned := l.Banned("203.0.113.9"); banned {
		t.Fatal("封禁到期后 Banned 应恢复 false")
	}
}
