package nodeapi

// 节点通道传输安全判定：HTTPS/WSS 放行，明文 HTTP 默认拒绝；
// 没有代理头时只放行本机回环直连（本地开发/单测）。

import (
	"crypto/tls"
	"net/http/httptest"
	"testing"
)

func TestRequestIsSecure(t *testing.T) {
	cases := []struct {
		name       string
		remoteAddr string
		xfp        string
		tls        bool
		want       bool
	}{
		{"直连 TLS", "203.0.113.9:443", "", true, true},
		{"本机反代声明 https", "127.0.0.1:80", "https", false, true},
		{"本机反代声明 http", "127.0.0.1:80", "http", false, false},
		{"公网伪造 XFP https", "203.0.113.9:80", "https", false, false},
		{"明文公网直连", "203.0.113.9:80", "", false, false},
		{"本机回环无代理头", "127.0.0.1:8080", "", false, true},
		{"IPv6 回环", "[::1]:8080", "", false, true},
	}
	for _, tc := range cases {
		r := httptest.NewRequest("POST", "http://panel/api/node-api/register", nil)
		r.RemoteAddr = tc.remoteAddr
		if tc.xfp != "" {
			r.Header.Set("X-Forwarded-Proto", tc.xfp)
		}
		if tc.tls {
			r.TLS = &tls.ConnectionState{}
		}
		if got := RequestIsSecure(r); got != tc.want {
			t.Fatalf("%s: RequestIsSecure = %v, want %v", tc.name, got, tc.want)
		}
	}
}
