package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// 安全审计 6.1：未授权必须在 HTTP 层就是 401，不能靠 body 里的 code。
//
// 为什么钉死：nginx 日志只记 HTTP status。如果这里退回 200，日志里「读到数据」和
// 「未登录被拒」又会变成同一个样子，入侵检测和限流规则全部失效。
func TestAdminFailWritesRealHTTPStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name string
		code int
		want int
	}{
		{"未登录", 401, http.StatusUnauthorized},
		{"无权限", 403, http.StatusForbidden},
		{"接口不存在", 404, http.StatusNotFound},
		{"参数错误", 422, http.StatusUnprocessableEntity},
		{"限流", 429, http.StatusTooManyRequests},
		{"服务器错误", 500, http.StatusInternalServerError},
		// 业务自定义码不是 HTTP 语义：保持 200，避免浏览器/代理误判成协议错误
		{"业务提示", 1001, http.StatusOK},
		{"成功码", 0, http.StatusOK},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)

			adminFail(c, "测试", tc.code)

			if w.Code != tc.want {
				t.Fatalf("HTTP status=%d，期望 %d", w.Code, tc.want)
			}
			// body 里的业务 code 必须保留：前端读的是它（兼容老逻辑）
			if body := w.Body.String(); !strings.Contains(body, `"code":`) {
				t.Fatalf("body 丢了 code 字段: %s", body)
			}
		})
	}
}

// success 路径不能被误伤：正常响应仍必须是 200。
func TestStatusForCodeKeepsSuccessAt200(t *testing.T) {
	for _, code := range []int{0, 200, 1001, 9999} {
		if got := StatusForCode(code); got != http.StatusOK {
			t.Fatalf("code=%d 映射成 %d，应为 200（自定义码不是 HTTP 语义）", code, got)
		}
	}
}
