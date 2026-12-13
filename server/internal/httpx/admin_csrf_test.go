package httpx

// 管理端 CSRF 同源校验（L17）的纯函数单测。
//
// 规则：
//   - GET/HEAD/OPTIONS 放行；
//   - 写请求优先看 Origin，没有再看 Referer；
//   - 头存在但解析失败 / 不同源 → false；两者都没有 → true（curl / 服务端）；
//   - 只认请求 Host，不采信 X-Forwarded-Host。

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func csrfTestContext(method, host, origin, referer string) *gin.Context {
	gin.SetMode(gin.TestMode)
	req := httptest.NewRequest(method, "/admin-api/probe", nil)
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req
	return c
}

func TestAdminSameOrigin(t *testing.T) {
	cases := []struct {
		name    string
		method  string
		host    string
		origin  string
		referer string
		want    bool
	}{
		{name: "GET 放行（即使跨源）", method: http.MethodGet, host: "panel.example.com", origin: "https://evil.example", want: true},
		{name: "HEAD 放行", method: http.MethodHead, host: "panel.example.com", origin: "https://evil.example", want: true},
		{name: "OPTIONS 放行（预检）", method: http.MethodOptions, host: "panel.example.com", origin: "https://evil.example", want: true},
		{name: "无 Origin/Referer 放行（curl/服务端）", method: http.MethodPost, host: "panel.example.com", want: true},
		{name: "同源 Origin 放行", method: http.MethodPost, host: "panel.example.com", origin: "https://panel.example.com", want: true},
		{name: "同源 Origin 大小写不敏感", method: http.MethodPost, host: "panel.example.com", origin: "https://PANEL.EXAMPLE.COM", want: true},
		{name: "Host 带端口仍同源", method: http.MethodPost, host: "panel.example.com:8443", origin: "https://panel.example.com", want: true},
		{name: "不同源 Origin 拒绝", method: http.MethodPost, host: "panel.example.com", origin: "https://evil.example", want: false},
		{name: "Origin 为 null 拒绝", method: http.MethodPost, host: "panel.example.com", origin: "null", want: false},
		{name: "Origin 解析失败拒绝", method: http.MethodPost, host: "panel.example.com", origin: "://not a url", want: false},
		{name: "同源 Referer 放行", method: http.MethodPost, host: "panel.example.com", referer: "https://panel.example.com/admin/users", want: true},
		{name: "不同源 Referer 拒绝", method: http.MethodPost, host: "panel.example.com", referer: "https://evil.example/admin", want: false},
		{name: "Origin 不同源时 Referer 同源也不能救", method: http.MethodPost, host: "panel.example.com", origin: "https://evil.example", referer: "https://panel.example.com/admin", want: false},
		{name: "篡改 X-Forwarded-Host 无效", method: http.MethodPost, host: "attacker.example", origin: "https://panel.example.com", want: false},
		{name: "DELETE 同源放行", method: http.MethodDelete, host: "panel.example.com", origin: "https://panel.example.com", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := csrfTestContext(tc.method, tc.host, tc.origin, tc.referer)
			if tc.name == "篡改 X-Forwarded-Host 无效" {
				c.Request.Header.Set("X-Forwarded-Host", "panel.example.com")
			}
			if got := adminSameOrigin(c); got != tc.want {
				t.Fatalf("adminSameOrigin() = %v，期望 %v（method=%s host=%q origin=%q referer=%q）",
					got, tc.want, tc.method, tc.host, tc.origin, tc.referer)
			}
		})
	}
}

func TestRequestHostOnly(t *testing.T) {
	cases := map[string]string{
		"panel.example.com":      "panel.example.com",
		"panel.example.com:8443": "panel.example.com",
		"[2001:db8::1]:8080":     "2001:db8::1",
		"[2001:db8::1]":          "2001:db8::1",
		"":                       "",
	}
	for in, want := range cases {
		if got := requestHostOnly(in); got != want {
			t.Fatalf("requestHostOnly(%q) = %q，期望 %q", in, got, want)
		}
	}
}
