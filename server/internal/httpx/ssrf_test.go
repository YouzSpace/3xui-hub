package httpx

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestIsBlockedHost(t *testing.T) {
	cases := []struct {
		host string
		want bool
	}{
		// 内网 / 保留 / 本地名 → 拦
		{"127.0.0.1", true},
		{"10.0.0.1", true},
		{"172.16.5.5", true},
		{"192.168.1.1", true},
		{"169.254.169.254", true},
		{"0.0.0.0", true},
		{"::1", true},
		{"fe80::1", true},
		{"fd00::1", true},
		{"localhost", true},
		{"x.local", true},
		{"x.internal", true},
		// 带端口 / 方括号也要拦
		{"127.0.0.1:8080", true},
		{"[::1]:443", true},
		{"localhost:80", true},
		// 公网 → 放行
		{"1.1.1.1", false},
		{"example.com", false},
		{"2001:4860::8888", false},
	}
	for _, tc := range cases {
		t.Run(tc.host, func(t *testing.T) {
			if got := IsBlockedHost(tc.host); got != tc.want {
				t.Fatalf("IsBlockedHost(%q) = %v, want %v", tc.host, got, tc.want)
			}
		})
	}
}

func TestIsBlockedIP(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"127.0.0.1", true},
		{"10.1.2.3", true},
		{"::ffff:127.0.0.1", true}, // IPv4-mapped 先 Unmap
		{"224.0.0.1", true},
		{"1.1.1.1", false},
		{"2001:4860::8888", false},
	}
	for _, tc := range cases {
		t.Run(tc.ip, func(t *testing.T) {
			ip := net.ParseIP(tc.ip)
			if ip == nil {
				t.Fatalf("net.ParseIP(%q) = nil", tc.ip)
			}
			if got := IsBlockedIP(ip); got != tc.want {
				t.Fatalf("IsBlockedIP(%s) = %v, want %v", tc.ip, got, tc.want)
			}
		})
	}
}

func TestNewSafeClientRejectsLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("SSRF 防护失效：请求到达了回环地址")
	}))
	defer srv.Close()

	client := NewSafeClient(3 * time.Second)
	resp, err := client.Get(srv.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatal("SafeClient 访问 127.0.0.1 应该失败")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "ssrf") {
		t.Fatalf("错误应包含 ssrf，实际: %v", err)
	}
}

func TestSubscribeClientEnvSwitch(t *testing.T) {
	t.Setenv(allowPrivateSubscribeEnv, "1")
	if _, ok := NewSubscribeClient(time.Second).Transport.(*http.Transport); ok {
		// 放行开关打开时是普通 http.Client（Transport 为 nil，走 DefaultTransport）
		t.Fatal("开关打开时不应再挂 SafeTransport")
	}

	t.Setenv(allowPrivateSubscribeEnv, "")
	if _, ok := NewSubscribeClient(time.Second).Transport.(*http.Transport); !ok {
		t.Fatal("默认应使用 SafeTransport")
	}
}
