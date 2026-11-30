package httpx

// 管理端会话 cookie 的 Secure 口径测试（反代场景）。
//
// 面板几乎都挂在 nginx/Caddy 反代之后：Go 收到的是明文 HTTP，只看 r.TLS 会让
// session cookie 永远不带 Secure。这里盯住四种输入 + 两条下发路径（设置/清除），
// 保证两边同口径 —— 口径不一致会留下删不掉的会话 cookie。

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"controlhub-server/internal/config"

	"github.com/gin-gonic/gin"
)

// sessionCookie 走一次 SetAdminSession，返回下发的 session cookie。
func sessionCookie(t *testing.T, req *http.Request) *http.Cookie {
	t.Helper()
	gin.SetMode(gin.TestMode)
	app := NewApp(nil, &config.Config{})
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	app.SetAdminSession(c, 1)
	for _, ck := range w.Result().Cookies() {
		if ck.Name == AdminSessionCookie {
			return ck
		}
	}
	t.Fatal("SetAdminSession 没有下发会话 cookie")
	return nil
}

// clearCookie 走一次 ClearAdminSession，返回下发的清除 cookie。
func clearCookie(t *testing.T, req *http.Request) *http.Cookie {
	t.Helper()
	gin.SetMode(gin.TestMode)
	app := NewApp(nil, &config.Config{})
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	app.ClearAdminSession(c)
	for _, ck := range w.Result().Cookies() {
		if ck.Name == AdminSessionCookie {
			return ck
		}
	}
	t.Fatal("ClearAdminSession 没有下发清除 cookie")
	return nil
}

func newCookieRequest(tlsOn bool, xfp string) *http.Request {
	req := httptest.NewRequest("POST", "/admin-api/login", nil)
	if tlsOn {
		req.TLS = &tls.ConnectionState{}
	}
	if xfp != "" {
		req.Header.Set("X-Forwarded-Proto", xfp)
	}
	return req
}

func TestAdminSessionCookieSecure(t *testing.T) {
	cases := []struct {
		name    string
		tlsOn   bool
		xfp     string
		envVal string
		envSet bool
		want   bool
	}{
		{name: "直连 TLS", tlsOn: true, want: true},
		{name: "反代 XFP=https", xfp: "https", want: true},
		{name: "反代 XFP=https 大小写与空白", xfp: " HTTPS ", want: true},
		{name: "反代 XFP=http", xfp: "http", want: false},
		{name: "无 TLS 无 XFP", want: false},
		{name: "env 强制开（XFP=http 也加 Secure）", xfp: "http", envVal: "1", envSet: true, want: true},
		{name: "env 强制关（直连 TLS 也去掉）", tlsOn: true, envVal: "0", envSet: true, want: false},
		{name: "env 取值无法识别走自动", xfp: "https", envVal: "yes", envSet: true, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.envSet {
				t.Setenv("COOKIE_SECURE", tc.envVal)
			} else {
				// 显式清掉，避免外部环境干扰
				t.Setenv("COOKIE_SECURE", "")
			}
			if got := sessionCookie(t, newCookieRequest(tc.tlsOn, tc.xfp)).Secure; got != tc.want {
				t.Fatalf("设置 cookie Secure=%v，期望 %v", got, tc.want)
			}
			if got := clearCookie(t, newCookieRequest(tc.tlsOn, tc.xfp)).Secure; got != tc.want {
				t.Fatalf("清除 cookie Secure=%v，期望 %v（必须与设置同口径）", got, tc.want)
			}
		})
	}
}

// 清除 cookie 的 MaxAge 必须为 -1（让浏览器丢弃），别为了 Secure 改坏注销。
func TestClearAdminSessionStillExpiresCookie(t *testing.T) {
	t.Setenv("COOKIE_SECURE", "")
	ck := clearCookie(t, newCookieRequest(false, "https"))
	if ck.MaxAge >= 0 {
		t.Fatalf("清除 cookie MaxAge=%d，应为负数", ck.MaxAge)
	}
	if !ck.HttpOnly {
		t.Fatal("清除 cookie 也必须 HttpOnly")
	}
}
