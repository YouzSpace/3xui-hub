package xray

// Golden 回归测试（续 2）：shadowsocks 入站必须开 UDP。
//
// 真实现场（2026-12-06，香港/美国两台落地节点）：入站 settings 只写了
// {method, password}，没写 network。xray 的 NetworkList.Build() 在字段缺省（nil）时
// 只返回 [TCP]（infra/conf/common.go），于是入站**只监听 TCP**：UDP 报文到了内核
// 没有对应 socket，被静默丢弃。
//
// 症状极具误导性 —— 纯 TCP 应用（Telegram、直连 IP 的 App）完全正常，设备上所有
// DNS（UDP 53）却全挂，浏览器报「找不到 DNS」。看起来像代理没连上，实际是 UDP 没开。
//
// 这批测试钉住两条防线：
//  1. 渲染层 ensureShadowsocksUDP 对**存量老数据**（settings 里没有 network）自动补
//     tcp,udp —— 老用户升级面板即生效，不用跑一次性 SQL。
//  2. 管理员显式写过的 network 一律不动（不覆盖人工配置）。

import (
	"encoding/json"
	"strings"
	"testing"

	"controlhub-server/internal/driver/internal/phpjson"
)

// renderInboundJSON 渲染单个入站片段并编码成字符串，供断言使用。
func renderInboundJSON(t *testing.T, ib Inbound) string {
	t.Helper()
	frag, err := renderInbound(&Data{}, ib, nil, false)
	if err != nil {
		t.Fatalf("renderInbound(%s) 出错: %v", ib.Protocol, err)
	}
	body, err := phpjson.EncodeUnescaped(frag)
	if err != nil {
		t.Fatalf("编码入站片段出错: %v", err)
	}
	return string(body)
}

// TestShadowsocksLegacySettingsGetUDP 老数据（settings 无 network）渲染时必须补上 tcp,udp。
func TestShadowsocksLegacySettingsGetUDP(t *testing.T) {
	for _, method := range []string{"2022-blake3-aes-256-gcm", "2022-blake3-aes-128-gcm", "aes-256-gcm", "chacha20-ietf-poly1305"} {
		t.Run(method, func(t *testing.T) {
			ib := Inbound{
				ID:       102,
				Tag:      "ss-legacy",
				Protocol: "shadowsocks",
				Port:     2097,
				// 存量数据的真实形状：只有 method + password，没有 network。
				Settings: json.RawMessage(`{"method":"` + method + `","password":"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="}`),
			}
			got := renderInboundJSON(t, ib)
			if !strings.Contains(got, `"network":"tcp,udp"`) {
				t.Fatalf("%s 老数据未补 network=tcp,udp（UDP 会被静默丢弃，设备 DNS 全挂）：%s", method, got)
			}
		})
	}
}

// TestShadowsocksExplicitNetworkPreserved 管理员显式写过的 network 不许被覆盖。
func TestShadowsocksExplicitNetworkPreserved(t *testing.T) {
	cases := []struct{ name, network, want string }{
		{"只开 tcp", "tcp", `"network":"tcp"`},
		{"tcp+udp", "tcp,udp", `"network":"tcp,udp"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ib := Inbound{
				ID:       1,
				Tag:      "ss-custom",
				Protocol: "shadowsocks",
				Port:     8388,
				Settings: json.RawMessage(`{"method":"2022-blake3-aes-256-gcm","network":"` + c.network + `"}`),
			}
			got := renderInboundJSON(t, ib)
			if !strings.Contains(got, c.want) {
				t.Fatalf("显式 network=%s 被改写了：%s", c.network, got)
			}
		})
	}
}

// TestNonShadowsocksNotTouched 其它协议的 settings 不许被塞 network。
func TestNonShadowsocksNotTouched(t *testing.T) {
	ib := Inbound{
		ID:       98,
		Tag:      "vless-reality",
		Protocol: "vless",
		Port:     443,
		Settings: json.RawMessage(`{"decryption":"none"}`),
	}
	got := renderInboundJSON(t, ib)
	if strings.Contains(got, `"network"`) {
		t.Fatalf("vless 入站被塞了 network：%s", got)
	}
}

// TestShadowsocksUDPNotDuplicated network 键只能出现一次（有序 JSON 里重复键会让内核报错）。
func TestShadowsocksUDPNotDuplicated(t *testing.T) {
	ib := Inbound{
		ID:       102,
		Tag:      "ss-legacy",
		Protocol: "shadowsocks",
		Port:     2097,
		Settings: json.RawMessage(`{"method":"2022-blake3-aes-256-gcm","password":"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="}`),
	}
	got := renderInboundJSON(t, ib)
	if n := strings.Count(got, `"network"`); n != 1 {
		t.Fatalf("network 键出现 %d 次，应恰好 1 次：%s", n, got)
	}
}
