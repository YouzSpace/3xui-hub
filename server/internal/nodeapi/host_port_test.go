package nodeapi

import (
	"net/http/httptest"
	"testing"
)

// register 下发的 ws.url 必须保留 Host 里的端口。
//
// 回归背景：hostOfRequest 曾按 Symfony 口径剥端口，导致非标准端口直连
// （http://1.2.3.4:8080，install.sh 之外的测试/内网部署）时面板下发
// ws://1.2.3.4/node-ws —— agent 实际连 80 端口，WS 永远握手失败、只能降级 HTTP。
// 生产走 nginx 反代时 Host 本就不含端口，保留逻辑对它逐字节无影响。
func TestHostOfRequestKeepsPort(t *testing.T) {
	cases := []struct {
		name string
		host string
		want string
	}{
		{"非标准端口直连", "1.2.3.4:8080", "1.2.3.4:8080"},
		{"nginx 反代无端口", "example.com", "example.com"},
		{"标准端口显式写出", "example.com:443", "example.com:443"},
		{"IPv6 字面量带端口", "[::1]:8099", "[::1]:8099"},
		{"IPv6 字面量无端口", "[::1]", "[::1]"},
		{"空 Host", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/api/node/register", nil)
			r.Host = tc.host
			if got := hostOfRequest(r); got != tc.want {
				t.Fatalf("hostOfRequest(Host=%q) = %q, want %q", tc.host, got, tc.want)
			}
		})
	}
}
