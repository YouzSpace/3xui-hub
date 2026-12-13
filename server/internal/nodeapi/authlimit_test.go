package nodeapi

// 节点鉴权失败节流（M12）：未认证请求不能无限触发 O(N) 解密。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"controlhub-server/internal/httpx"

	"github.com/gin-gonic/gin"
)

func fixedLimiter(perMinute int) (*httpx.GlobalRateLimiter, *time.Time) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	l := httpx.NewGlobalRateLimiter(httpx.GlobalRateOptions{
		PerMinute:  perMinute,
		BanMinutes: 5,
		Now:        func() time.Time { return now },
	})
	return l, &now
}

func TestWithClientIPRoundTrip(t *testing.T) {
	ctx := WithClientIP(context.Background(), "203.0.113.7")
	if got := clientIPFromContext(ctx); got != "203.0.113.7" {
		t.Fatalf("clientIPFromContext = %q", got)
	}
	if got := clientIPFromContext(context.Background()); got != "" {
		t.Fatalf("无 IP 时应为空，得到 %q", got)
	}
}

func TestAuthFailureLimiterBansAfterThreshold(t *testing.T) {
	l, _ := fixedLimiter(1)
	r := &Repo{authLimiter: l}
	const ip = "203.0.113.8"

	r.noteAuthFailure(ip)
	if r.authBlocked(ip) {
		t.Fatal("第一次失败不应立即封禁")
	}
	r.noteAuthFailure(ip)
	if !r.authBlocked(ip) {
		t.Fatal("超过每分钟失败阈值后应封禁")
	}
}

func TestAuthenticateBannedIPSkipsDB(t *testing.T) {
	l, _ := fixedLimiter(1)
	const ip = "203.0.113.10"
	// DB 为 nil：只要代码还在预检后查库就会 panic，正好证明封禁预检提前返回。
	r := &Repo{authLimiter: l}
	r.noteAuthFailure(ip)
	r.noteAuthFailure(ip)

	_, err := r.Authenticate(WithClientIP(context.Background(), ip), "bogus", []byte("0123456789abcdef0123456789abcdef"))
	if !errors.Is(err, ErrInvalidSecret) {
		t.Fatalf("封禁 IP 应返回 ErrInvalidSecret，实际 %v", err)
	}
}

func TestAuthFailureLimiterFromEnv(t *testing.T) {
	t.Setenv(envNodeAuthFailPerMinute, "1")
	l := newAuthFailureLimiterFromEnv()
	r := &Repo{authLimiter: l}
	const ip = "203.0.113.11"
	r.noteAuthFailure(ip)
	r.noteAuthFailure(ip)
	if !r.authBlocked(ip) {
		t.Fatal("NODE_AUTH_FAIL_PER_MINUTE=1 时第二次失败应封禁")
	}
}

func TestNodeAuthRejectsBannedIP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	l, _ := fixedLimiter(1)
	const ip = "203.0.113.12"
	l.Allow(ip) // 第 1 次
	l.Allow(ip) // 第 2 次触发封禁

	h := &Handler{Repo: &Repo{authLimiter: l}, AppKey: []byte("0123456789abcdef0123456789abcdef")}
	r := gin.New()
	r.POST("/api/node-api/register", h.NodeAuth(), func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})
	req := httptest.NewRequest(http.MethodPost, "/api/node-api/register", nil)
	req.RemoteAddr = ip + ":12345"
	req.Header.Set("X-Node-Secret", "bogus")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("封禁 IP 应 401，得到 %d: %s", rec.Code, rec.Body.String())
	}
}
