package clientmatrix

import "testing"

// 这 5 条规则升级前散在 parse.go 里，任何一条漏掉都会让节点在某客户端静默消失。
// 表驱动钉死每条规则的两侧（该跳的跳、不该跳的放行）。
func TestSupports(t *testing.T) {
	cases := []struct {
		name   string
		client Client
		node   Node
		want   bool
		reason string
	}{
		// --- Clash / mihomo ---
		{
			name:   "clash xhttp vless 支持（mihomo 的 xhttp 只给 vless）",
			client: Clash, node: Node{Protocol: "vless", Transport: "xhttp"}, want: true,
		},
		{
			name:   "clash xhttp vmess 跳过",
			client: Clash, node: Node{Protocol: "vmess", Transport: "xhttp"},
			want: false, reason: ReasonClashXhttp,
		},
		{
			name:   "clash xhttp trojan 跳过",
			client: Clash, node: Node{Protocol: "trojan", Transport: "xhttp"},
			want: false, reason: ReasonClashXhttp,
		},
		{
			name:   "clash trojan tcp http 伪装跳过",
			client: Clash, node: Node{Protocol: "trojan", Transport: "tcp", HeaderType: "http"},
			want: false, reason: ReasonClashTrojanTCPHTTP,
		},
		{
			name:   "clash trojan tcp 无伪装支持",
			client: Clash, node: Node{Protocol: "trojan", Transport: "tcp", HeaderType: "none"}, want: true,
		},
		{
			name:   "clash vless ws 支持",
			client: Clash, node: Node{Protocol: "vless", Transport: "ws"}, want: true,
		},

		// --- sing-box ---
		{
			name:   "singbox tcp http 伪装跳过（无忠实对应）",
			client: SingBox, node: Node{Protocol: "vmess", Transport: "tcp", HeaderType: "http"},
			want: false, reason: ReasonSingboxTCPHTTP,
		},
		{
			name:   "singbox xhttp 跳过",
			client: SingBox, node: Node{Protocol: "vless", Transport: "xhttp"},
			want: false, reason: ReasonSingboxXhttp,
		},
		{
			name:   "singbox kcp 跳过（未知传输）",
			client: SingBox, node: Node{Protocol: "vmess", Transport: "kcp"},
			want: false, reason: ReasonSingboxTransport,
		},
		{
			name:   "singbox httpupgrade 支持",
			client: SingBox, node: Node{Protocol: "vless", Transport: "httpupgrade"}, want: true,
		},
		{
			name:   "singbox grpc 支持",
			client: SingBox, node: Node{Protocol: "vmess", Transport: "grpc"}, want: true,
		},
		{
			name:   "singbox 空传输按 tcp 支持",
			client: SingBox, node: Node{Protocol: "vless"}, want: true,
		},
		{
			name:   "singbox none 传输支持",
			client: SingBox, node: Node{Protocol: "trojan", Transport: "none"}, want: true,
		},
		{
			name:   "singbox vless 未启用 encryption 支持",
			client: SingBox, node: Node{Protocol: "vless", Encryption: "none"}, want: true,
		},
		{
			name:   "singbox vless 启用 VLESS Encryption 跳过",
			client: SingBox, node: Node{Protocol: "vless", Encryption: "mlkem768x25519plus.native.0rtt.key"},
			want: false, reason: ReasonSingboxVlessEncryption,
		},
		{
			name:   "clash vless 启用 VLESS Encryption 仍支持",
			client: Clash, node: Node{Protocol: "vless", Encryption: "mlkem768x25519plus.native.0rtt.key"}, want: true,
		},

		// --- 边界 ---
		{
			name:   "大小写与空白不影响判定",
			client: Clash, node: Node{Protocol: "Trojan", Transport: " TCP ", HeaderType: "HTTP"},
			want: false, reason: ReasonClashTrojanTCPHTTP,
		},
		{
			name:   "surge xhttp vless 支持",
			client: Surge, node: Node{Protocol: "vless", Transport: "xhttp"}, want: true,
		},
		{
			name:   "surge xhttp vmess 支持（vless 专属例外不适用）",
			client: Surge, node: Node{Protocol: "vmess", Transport: "xhttp"}, want: true,
		},
		{
			name:   "surge tcp http 伪装跳过（无忠实对应）",
			client: Surge, node: Node{Protocol: "vmess", Transport: "tcp", HeaderType: "http"},
			want: false, reason: ReasonSurgeHeader,
		},
		{
			name:   "surge 未知传输跳过",
			client: Surge, node: Node{Protocol: "vmess", Transport: "kcp"},
			want: false, reason: ReasonSurgeTransport,
		},
		{
			name:   "未知客户端不拦（宁可输出也不静默丢）",
			client: Client("quantumult"), node: Node{Protocol: "vless", Transport: "xhttp"}, want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Supports(tc.client, tc.node)
			if got.Supported != tc.want {
				t.Fatalf("Supported=%v，期望 %v（reason=%q）", got.Supported, tc.want, got.Reason)
			}
			if tc.want {
				if got.Reason != "" {
					t.Fatalf("支持时不该有 reason，实际 %q", got.Reason)
				}
				return
			}
			if got.Reason != tc.reason {
				t.Fatalf("reason=%q，期望 %q", got.Reason, tc.reason)
			}
		})
	}
}

// 跳过原因是面板统计的键，改名会让历史口径断裂 —— 钉死字符串值。
func TestReasonStringsAreStable(t *testing.T) {
	want := map[string]string{
		ReasonClashXhttp:             "clash-xhttp",
		ReasonClashTrojanTCPHTTP:     "clash-trojan-tcphttp",
		ReasonSingboxXhttp:           "xhttp",
		ReasonSingboxTCPHTTP:         "singbox-tcphttp",
		ReasonSingboxTransport:       "singbox-transport",
		ReasonSingboxVlessEncryption: "singbox-vless-encryption",
		ReasonSurgeHeader:            "surge-tcp-http",
		ReasonSurgeTransport:         "surge-transport",
	}
	for got, expect := range want {
		if got != expect {
			t.Fatalf("跳过原因被改成 %q，应为 %q（面板统计键不能变）", got, expect)
		}
	}
}
