package httpx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// Issue #187：全局桶改成 60 秒固定窗口计数后，单 IP 总量必须被拦住。
func TestGlobalRateLimiterWindowCounts(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewGlobalRateLimiter(GlobalRateOptions{
		PerMinute: 3,
		Now:       func() time.Time { return now },
	})

	// 窗口内 3 次放行，第 4 次拒
	for i := 0; i < 3; i++ {
		if ok, _ := l.Allow(context.Background(), "1.1.1.1"); !ok {
			t.Fatalf("第 %d 次不该被拒（上限 3）", i+1)
		}
	}
	ok, retry := l.Allow(context.Background(), "1.1.1.1")
	if ok {
		t.Fatal("第 4 次应被拒（窗口上限 3）")
	}
	// 超速会触发累进封禁（第 1 次封 banFirstMinutes），所以 Retry-After 是封禁时长，
	// 不再局限于窗口长度。
	if retry <= 0 || retry > time.Duration(l.banFirstMinutes)*time.Minute {
		t.Fatalf("Retry-After 应在封禁时长内，得到 %v", retry)
	}
	// 换个 IP 不受影响
	if ok, _ := l.Allow(context.Background(), "2.2.2.2"); !ok {
		t.Fatal("另一个 IP 不该受影响")
	}
	// 封禁到期后重新放行（封禁期内即使窗口过期也拒 —— 见 TestGlobalRateBanProgression）
	now = now.Add(time.Duration(l.banFirstMinutes)*time.Minute + time.Second)
	for i := 0; i < 3; i++ {
		if ok, _ := l.Allow(context.Background(), "1.1.1.1"); !ok {
			t.Fatalf("封禁到期后第 %d 次应放行", i+1)
		}
	}
	if ok, _ := l.Allow(context.Background(), "1.1.1.1"); ok {
		t.Fatal("新窗口的第 4 次应被拒")
	}
}

// Issue #187 不足 1：慢速持续扫描（旧令牌桶放行）必须被窗口计数拦住。
func TestGlobalRateLimiterSlowScanBlocked(t *testing.T) {
	now := time.Unix(0, 0)
	// 1 次/秒持续 60 秒：任何「每秒速率」判据都不会拦，但 60 发 > 30 的窗口上限必拦。
	l := NewGlobalRateLimiter(GlobalRateOptions{
		PerMinute: 30,
		Now:       func() time.Time { return now },
	})
	allowed, blocked := 0, 0
	for i := 0; i < 60; i++ { // 每 1 秒一发，全部落在同一个 60 秒窗口内
		now = now.Add(time.Second)
		if ok, _ := l.Allow(context.Background(), "3.3.3.3"); ok {
			allowed++
		} else {
			blocked++
		}
	}
	if allowed != 30 || blocked != 30 {
		t.Fatalf("慢速扫描应恰好 30 放行 / 30 被拦，实际 %d / %d", allowed, blocked)
	}
}

// 共享出口（CDN / 大 NAT）判定成立后阈值放大倍数生效（Issue #187 验收 8）。
func TestGlobalRateLimiterSharedExitMultiplier(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewGlobalRateLimiter(GlobalRateOptions{
		PerMinute: 5,
		Shared: func(ip string) bool { return ip == "cdn" },
		Now:   func() time.Time { return now },
	})
	// 普通 IP：第 6 次拒
	for i := 0; i < 5; i++ {
		if ok, _ := l.Allow(context.Background(), "5.5.5.5"); !ok {
			t.Fatalf("普通 IP 第 %d 次不该被拒", i+1)
		}
	}
	if ok, _ := l.Allow(context.Background(), "5.5.5.5"); ok {
		t.Fatal("普通 IP 第 6 次应被拒")
	}
	// 共享出口：阈值 ×10 = 50，前 50 次全放行
	for i := 0; i < 50; i++ {
		if ok, _ := l.Allow(context.Background(), "cdn"); !ok {
			t.Fatalf("共享出口第 %d 次不该被拒（阈值应放大到 50）", i+1)
		}
	}
	if ok, _ := l.Allow(context.Background(), "cdn"); ok {
		t.Fatal("共享出口第 51 次应被拒")
	}
}

// 计数后端（store）出错时放行 + 打告警，不把用户挡在门外（Issue #187 验收 9）。
func TestGlobalRateLimiterStoreErrorAllows(t *testing.T) {
	now := time.Unix(0, 0)
	logs := 0
	l := NewGlobalRateLimiter(GlobalRateOptions{
		PerMinute: 1,
		Store:     failingStore{},
		Logf:      func(string, ...any) { logs++ },
		Now:       func() time.Time { return now },
	})
	for i := 0; i < 5; i++ {
		if ok, _ := l.Allow(context.Background(), "6.6.6.6"); !ok {
			t.Fatalf("store 出错时第 %d 次必须放行", i+1)
		}
	}
	if logs == 0 {
		t.Fatal("store 出错必须打告警日志")
	}
}

type failingStore struct{}

func (failingStore) BumpWindow(_ context.Context, _ string, _ time.Duration) (int64, time.Time, error) {
	return 0, time.Time{}, errors.New("db down")
}

// 路径范围：全站受限；节点心跳、健康检查、订阅分发、支付回调、静态资源不受限。
func TestGlobalRateLimitHandlerScope(t *testing.T) {
	gin.SetMode(gin.TestMode)

	blocked := make(chan string, 64)
	l := NewGlobalRateLimiter(GlobalRateOptions{
		PerMinute: 1,
		Logf:      func(f string, a ...any) { blocked <- f },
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
		// 同一 IP 的第一次请求用掉唯一的额度，所以「受限路径」第二次必 429
		{"/api/plans", http.StatusOK, "首访放行"},
		{"/api/plans", http.StatusTooManyRequests, "超过窗口上限必须 429"},
		{"/admin-api/nodes", http.StatusTooManyRequests, "管理端同样受限"},
		// 根路径也受限：扫描器打 /admin123、/backup.zip 不能绕过
		{"/admin123", http.StatusTooManyRequests, "根路径扫描受限"},
		{"/backup.zip", http.StatusTooManyRequests, "扫描备份文件受限"},
		{"/", http.StatusTooManyRequests, "首页同样计数（额度已耗尽）"},
		// 节点 agent 心跳不能被限 —— 限了节点会掉线
		{"/api/node-api/config", http.StatusOK, "节点拉配置永不限流"},
		{"/api/node-api/alive", http.StatusOK, "节点心跳永不限流"},
		{"/api/ping", http.StatusOK, "健康检查不限流"},
		// 订阅分发独立成桶（Issue #187 验收 4）
		{"/api/sub/sub_abc", http.StatusOK, "订阅分发不限流"},
		// 支付回调来自第三方支付方，不能当扫描器限掉
		{"/api/payment/notify", http.StatusOK, "支付回调不限流"},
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

// 被限流的响应必须是真 429 + 统一错误信封 + Retry-After 头（Issue #187 验收 10）。
func TestGlobalRateLimitResponseShape(t *testing.T) {
	gin.SetMode(gin.TestMode)
	l := NewGlobalRateLimiter(GlobalRateOptions{PerMinute: 1})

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
	// 超速会触发封禁，Retry-After 是封禁时长（默认 5 分钟 = 300 秒），不再是窗口剩余。
	seconds, err := strconv.Atoi(w.Header().Get("Retry-After"))
	if err != nil || seconds < 1 || seconds > 24*3600 {
		t.Fatalf("Retry-After 应为正数秒（封禁时长），得到 %q", w.Header().Get("Retry-After"))
	}
	// 提示文案要告诉用户「多久后能再来」，而不是干巴巴一句「请求过于频繁」。
	if msg := w.Body.String(); !containsAll(msg, "分钟") && !containsAll(msg, "小时") && !containsAll(msg, "秒") {
		t.Fatalf("429 提示应带可读时长，得到 %s", msg)
	}
}

// ---- MemRateStore（进程内计数后端）----

// 窗口过期后重新计数；与限流器共用时钟时行为一致。
func TestMemRateStoreWindowExpires(t *testing.T) {
	now := time.Unix(0, 0)
	s := NewMemRateStore()
	s.SetNow(func() time.Time { return now })
	for i := 0; i < 3; i++ {
		n, _, err := s.BumpWindow(context.Background(), "k", time.Minute)
		if err != nil || n != int64(i+1) {
			t.Fatalf("第 %d 次计数应为 %d，得到 %d err=%v", i+1, i+1, n, err)
		}
	}
	now = now.Add(time.Minute + time.Second)
	n, end, err := s.BumpWindow(context.Background(), "k", time.Minute)
	if err != nil || n != 1 {
		t.Fatalf("窗口过期后应从 1 重新计数，得到 %d err=%v", n, err)
	}
	if end.Sub(now) != time.Minute {
		t.Fatalf("新窗口结束时刻应为 now+window，差值 %v", end.Sub(now))
	}
}

// IP 表达到上限时先清过期；清完还满则静默放行（不计数、不建窗口、不报错）。
func TestMemRateStoreEvictsWhenFull(t *testing.T) {
	now := time.Unix(0, 0)
	s := NewMemRateStore()
	s.SetNow(func() time.Time { return now })
	s.maxIPs = 2
	for _, k := range []string{"a", "b"} {
		if _, _, err := s.BumpWindow(context.Background(), k, time.Minute); err != nil {
			t.Fatalf("填表不应报错: %v", err)
		}
	}
	// 满了：新 key 放行（不报错），原窗口不动
	if n, _, err := s.BumpWindow(context.Background(), "c", time.Minute); err != nil || n != 0 {
		t.Fatalf("表满时应静默放行（n=0, err=nil），得到 n=%d err=%v", n, err)
	}
	// 静默足够久，旧窗口被清掉后新 IP 正常计数
	now = now.Add(time.Hour)
	n, _, err := s.BumpWindow(context.Background(), "c", time.Minute)
	if err != nil || n != 1 {
		t.Fatalf("过期清理后应正常计数 1，得到 %d err=%v", n, err)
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
