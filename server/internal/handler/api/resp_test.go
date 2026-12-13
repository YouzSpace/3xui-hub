package api

// 用户端 API 响应一律 Cache-Control: no-store。
//
// 正文含登录态、流量、订单等个人数据；被 CDN / 浏览器缓存后，换设备也会读到
// 别人的（或过期的）数据。三个出口（success / fail / failStatus）都要覆盖。
//
// 变异锚点：删掉 resp.go 里任一 c.Header("Cache-Control", "no-store")，本用例变红。

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func newRespTestContext() (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/x", nil)
	return c, rec
}

func TestResponsesSetNoStore(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		c, rec := newRespTestContext()
		success(c, jo("ok", true))
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("success 响应应带 Cache-Control: no-store，实际 %q", got)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("success 应 HTTP 200，实际 %d", rec.Code)
		}
	})

	t.Run("fail", func(t *testing.T) {
		c, rec := newRespTestContext()
		fail(c, "未认证", 401)
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("fail 响应应带 Cache-Control: no-store，实际 %q", got)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("fail 应 HTTP 200（业务码在正文），实际 %d", rec.Code)
		}
	})

	t.Run("failStatus", func(t *testing.T) {
		c, rec := newRespTestContext()
		failStatus(c, "太频繁", 429, http.StatusTooManyRequests)
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("failStatus 响应应带 Cache-Control: no-store，实际 %q", got)
		}
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("failStatus 应使用给定 HTTP status，实际 %d", rec.Code)
		}
	})
}
