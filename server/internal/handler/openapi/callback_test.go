package openapi

import (
	"net/http"
	"net/url"
	"testing"
)

func TestValidateCallbackURL(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{"公网 https", "https://example.com/callback", false},
		{"公网 http + IP", "http://1.1.1.1/cb", false},
		{"空地址", "", true},
		{"非 http 协议", "ftp://example.com/cb", true},
		{"localhost", "http://localhost/cb", true},
		{"回环 IP", "http://127.0.0.1/cb", true},
		{"私有 IP", "http://10.1.2.3/cb", true},
		{"IPv6 回环", "http://[::1]/cb", true},
		{"云厂商 metadata", "http://169.254.169.254/latest/meta-data", true},
		{"内网域名", "http://x.internal/cb", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateCallbackURL(tc.raw)
			if tc.wantErr && err == nil {
				t.Fatalf("validateCallbackURL(%q) 应拒绝", tc.raw)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("validateCallbackURL(%q) 应放行，实际: %v", tc.raw, err)
			}
		})
	}
}

// 回调 302 跳到内网必须在 CheckRedirect 被拒绝（不能只信首次校验）。
func TestCallbackClientRedirectGuard(t *testing.T) {
	if callbackClient.CheckRedirect == nil {
		t.Fatal("callbackClient 必须设置 CheckRedirect")
	}
	via := []*http.Request{{URL: mustParseURL(t, "https://example.com/cb")}}

	// 跳到回环 → 拒绝。
	privateReq := &http.Request{URL: mustParseURL(t, "http://127.0.0.1/secret")}
	if err := callbackClient.CheckRedirect(privateReq, via); err == nil {
		t.Fatal("302 跳转到 127.0.0.1 必须被拒绝")
	}

	// 跳到公网 → 放行。
	publicReq := &http.Request{URL: mustParseURL(t, "https://example.com/next")}
	if err := callbackClient.CheckRedirect(publicReq, via); err != nil {
		t.Fatalf("跳转到公网不应被拒绝: %v", err)
	}

	// 超过 3 跳 → 拒绝。
	tooMany := make([]*http.Request, 3)
	if err := callbackClient.CheckRedirect(publicReq, tooMany); err == nil {
		t.Fatal("超过 3 次重定向必须被拒绝")
	}
}

// callbackClient 必须走 SafeTransport（dial 期拦截域名解析到内网）。
func TestCallbackClientUsesSafeTransport(t *testing.T) {
	if callbackClient.Transport == nil {
		t.Fatal("callbackClient 不能使用默认 Transport（没有 SSRF 拦截）")
	}
}

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", raw, err)
	}
	return u
}
