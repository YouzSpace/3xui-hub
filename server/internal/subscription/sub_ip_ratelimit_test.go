package subscription

// 订阅「按 IP 兜底限流」的用例。
//
// 背景（Issue #187 追加）：订阅原有的限流按 **token** 计数，攻击者用海量随机 token
// 时每个都是「第一次」，等于没有限制 —— 这是全站限流豁免清单里最实际的一条免费通道。
// 修法：在 token 桶之前加一层按 IP 的桶（1 分钟窗口）。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// newIPGuardHandler 构造一个只开按 IP 限流的 handler（token 限流关掉，
// 这样「被挡住」只可能是 IP 层做的）。
func newIPGuardHandler(repo Repository, perMinute int64, now func() time.Time) *Handler {
	h := &Handler{Service: NewService(repo), Repo: repo, now: now}
	h.ipLimiter = newTokenLimiterWindow(perMinute, time.Minute, func() time.Time { return h.now() })
	h.generator = func(ctx context.Context, u *User, f Format) (generateOutcome, error) {
		return generateOutcome{}, nil
	}
	return h
}

// serveSub 用指定来源 IP 请求一次订阅，返回状态码。
func serveSub(h *Handler, token, ip string) int {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/sub/:token", h.Show)
	req := httptest.NewRequest(http.MethodGet, "/api/sub/"+token, nil)
	req.RemoteAddr = ip + ":12345"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec.Code
}

// TestSubRandomTokensBlockedByIP 验证：换 token 也绕不过 IP 层。
//
// 这是本条修复的核心：攻击者拿 100 个不同的随机 token 打同一个 IP，
// 按 token 计数时每次都是「第一次」→ 全部放行；按 IP 计数则必须被拦。
func TestSubRandomTokensBlockedByIP(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	h := newIPGuardHandler(&fakeRepo{}, 5, clock)

	const ip = "203.0.113.50"
	// 前 5 个随机 token：都在额度内（不存在的 token 走 404/其它，但**不是 429**）。
	for i := 0; i < 5; i++ {
		if code := serveSub(h, "random_token_"+string(rune('a'+i)), ip); code == http.StatusTooManyRequests {
			t.Fatalf("额度内第 %d 个 token 不该 429", i+1)
		}
	}
	// 第 6 个：即使 token 又是全新的，也必须被 IP 层拦。
	if code := serveSub(h, "random_token_brand_new", ip); code != http.StatusTooManyRequests {
		t.Fatalf("换新 token 也应被 IP 层拦住（429），实际 %d", code)
	}
}

// TestSubIPGuardPerIPIndependent 验证：不同 IP 各自计数。
func TestSubIPGuardPerIPIndependent(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	h := newIPGuardHandler(&fakeRepo{}, 2, clock)

	for i := 0; i < 3; i++ {
		serveSub(h, "t"+string(rune('a'+i)), "198.51.100.1")
	}
	if code := serveSub(h, "t_z", "198.51.100.1"); code != http.StatusTooManyRequests {
		t.Fatalf("IP1 应已被限，实际 %d", code)
	}
	if code := serveSub(h, "t_y", "198.51.100.2"); code == http.StatusTooManyRequests {
		t.Fatal("IP2 不该被牵连")
	}
}

// TestSubIPGuardResetsNextMinute 验证：跨过 1 分钟窗口后恢复。
func TestSubIPGuardResetsNextMinute(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	h := newIPGuardHandler(&fakeRepo{}, 2, clock)

	const ip = "203.0.113.51"
	for i := 0; i < 3; i++ {
		serveSub(h, "r"+string(rune('a'+i)), ip)
	}
	if code := serveSub(h, "r_z", ip); code != http.StatusTooManyRequests {
		t.Fatalf("应已被限，实际 %d", code)
	}

	now = now.Add(time.Minute + time.Second)
	if code := serveSub(h, "r_after", ip); code == http.StatusTooManyRequests {
		t.Fatal("跨过 1 分钟窗口后应恢复")
	}
}

// TestSubIPGuardDisabledWhenZero 验证：perMinute <= 0 时该层关闭（返回 nil，不影响老部署）。
func TestSubIPGuardDisabledWhenZero(t *testing.T) {
	if l := newTokenLimiterWindow(0, time.Minute, nil); l != nil {
		t.Fatal("limit=0 应返回 nil（关闭）")
	}
	if l := newTokenLimiterWindow(5, 0, nil); l != nil {
		t.Fatal("window=0 应返回 nil（关闭）")
	}
}
