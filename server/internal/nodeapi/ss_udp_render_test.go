package nodeapi

// 回归测试：节点实际下发的配置里，shadowsocks 入站必须开 UDP。
//
// 背景（2026-12-06 线上故障）：入站 settings 只写了 {method, password}，没写 network。
// xray 的 NetworkList.Build() 在字段缺省（nil）时只返回 [TCP]
// （xray-core infra/conf/common.go），于是入站**只监听 TCP**：UDP 报文到了内核没有
// 对应 socket，被静默丢弃 —— 不报错、不留日志。
//
// 症状极具误导性：纯 TCP 应用全正常（Telegram、直接填 IP 的 App），但设备上所有
// DNS（UDP 53）全挂，浏览器报「找不到 DNS」。谁的 DNS 走隧道谁就挂 —— v2rayNG 默认
// 不开本地 DNS，DNS 包被塞进隧道 → 全死；PC 系统代理 / FlClash（内置 DNS）只发 TCP
// → 完全正常，所以看起来像「只有某个客户端不兼容」。
//
// ⚠️ 这个包（nodeapi）是**节点实际拿到的配置**的实现；driver/xray 里有一份平行实现。
// 两处都必须补，否则改了测试还是绿的、线上照样挂。

import (
	"encoding/json"
	"strings"
	"testing"
)

// renderSSInbound 单渲染一个 shadowsocks 入站，返回 JSON 串。
func renderSSInbound(t *testing.T, protocol, settings string) string {
	t.Helper()
	d := &RenderData{
		Node: RenderNode{ID: 1, Name: "T", Host: "t.example.com", DriverType: "xray"},
		Inbounds: []RenderInbound{{
			ID:             1,
			Tag:            "ss",
			Protocol:       protocol,
			Port:           2097,
			Listen:         "0.0.0.0",
			Settings:       json.RawMessage(settings),
			StreamSettings: json.RawMessage(`{"network":"tcp","security":"none"}`),
		}},
	}
	body, err := RenderJSON(d, nil)
	if err != nil {
		t.Fatalf("RenderJSON 出错: %v", err)
	}
	return string(body)
}

// TestRenderShadowsocksAlwaysEnablesUDP 老数据（settings 无 network）必须补 tcp,udp。
func TestRenderShadowsocksAlwaysEnablesUDP(t *testing.T) {
	methods := []string{
		"2022-blake3-aes-256-gcm",
		"2022-blake3-aes-128-gcm",
		"aes-256-gcm",
		"chacha20-ietf-poly1305",
	}
	for _, m := range methods {
		t.Run(m, func(t *testing.T) {
			got := renderSSInbound(t, "shadowsocks",
				`{"method":"`+m+`","password":"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="}`)
			if !strings.Contains(got, `"network":"tcp,udp"`) {
				t.Fatalf("%s 入站缺少 network=tcp,udp（UDP 会被内核静默丢弃，设备 DNS 全挂）:\n%s", m, got)
			}
		})
	}
}

// TestRenderShadowsocksExplicitNetworkPreserved 管理员显式写的 network 不许覆盖。
func TestRenderShadowsocksExplicitNetworkPreserved(t *testing.T) {
	cases := []struct{ name, network string }{
		{"只开 tcp", "tcp"},
		{"已写 tcp,udp", "tcp,udp"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := renderSSInbound(t, "shadowsocks",
				`{"method":"2022-blake3-aes-256-gcm","network":"`+c.network+`"}`)
			if !strings.Contains(got, `"network":"`+c.network+`"`) {
				t.Fatalf("显式 network=%s 被改写了:\n%s", c.network, got)
			}
		})
	}
}

// TestRenderNonShadowsocksNotTouched 其它协议不许被塞 network 到 settings 里。
func TestRenderNonShadowsocksNotTouched(t *testing.T) {
	got := renderSSInbound(t, "vless", `{"decryption":"none"}`)
	// streamSettings 里本来就有 network:"tcp"，只断言 settings 段没多出来。
	idx := strings.Index(got, `"settings":{`)
	if idx < 0 {
		t.Fatalf("找不到 settings 段: %s", got)
	}
	settingsSeg := got[idx:]
	if end := strings.Index(settingsSeg, `},"streamSettings"`); end > 0 {
		settingsSeg = settingsSeg[:end]
	}
	if strings.Contains(settingsSeg, `"network"`) {
		t.Fatalf("vless 的 settings 被塞了 network:\n%s", settingsSeg)
	}
}

// TestRenderShadowsocksUDPNotDuplicated network 键只能出现一次（有序 JSON 重复键内核报错）。
func TestRenderShadowsocksUDPNotDuplicated(t *testing.T) {
	got := renderSSInbound(t, "shadowsocks",
		`{"method":"2022-blake3-aes-256-gcm","password":"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="}`)
	if n := strings.Count(got, `"network":"tcp,udp"`); n != 1 {
		t.Fatalf("settings 里 network=tcp,udp 出现 %d 次，应恰好 1 次:\n%s", n, got)
	}
}
