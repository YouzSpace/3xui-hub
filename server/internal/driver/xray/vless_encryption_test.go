package xray

// VLESS Encryption 渲染与中转测试：
// 入站配置只认 settings.decryption，顶层 settings.encryption 仅供订阅/出站，
// 渲染前必须剥离；自动中转出站则要把目标入站的 encryption 写进用户对象。

import (
	"encoding/json"
	"strings"
	"testing"

	"controlhub-server/internal/driver/internal/phpjson"
)

func TestRenderVlessInboundStripsTopLevelEncryption(t *testing.T) {
	dec := "mlkem768x25519plus.native.600s.decryption-key"
	enc := "mlkem768x25519plus.native.0rtt.encryption-key"
	ib := Inbound{
		ID:             1,
		Tag:            "vless-enc",
		Protocol:       "vless",
		Port:           443,
		Settings:       json.RawMessage(`{"decryption":"` + dec + `","encryption":"` + enc + `"}`),
		StreamSettings: json.RawMessage(`{"network":"tcp","security":"none"}`),
	}
	got := renderInboundJSON(t, ib)
	if !strings.Contains(got, `"decryption":"`+dec+`"`) {
		t.Fatalf("服务端 decryption 必须保留: %s", got)
	}
	if strings.Contains(got, `"encryption":"`+enc+`"`) {
		t.Fatalf("入站渲染不应下发顶层 settings.encryption（Xray 会拒绝配置）: %s", got)
	}
}

func TestRenderNonVlessInboundKeepsEncryptionKey(t *testing.T) {
	ib := Inbound{
		ID:             2,
		Tag:            "vmess",
		Protocol:       "vmess",
		Port:           8080,
		Settings:       json.RawMessage(`{"encryption":"legacy-value"}`),
		StreamSettings: json.RawMessage(`{"network":"tcp","security":"none"}`),
	}
	got := renderInboundJSON(t, ib)
	if !strings.Contains(got, `"encryption":"legacy-value"`) {
		t.Fatalf("非 VLESS 协议的 settings.encryption 不应被剥离: %s", got)
	}
}

func TestRelayOutboundCarriesVlessEncryption(t *testing.T) {
	enc := "mlkem768x25519plus.native.0rtt.client-key"
	target := Inbound{
		ID:             9,
		Tag:            "vless-target",
		Protocol:       "vless",
		Port:           443,
		Settings:       json.RawMessage(`{"decryption":"mlkem768x25519plus.native.600s.server-key","encryption":"` + enc + `"}`),
		StreamSettings: json.RawMessage(`{"network":"tcp","security":"none"}`),
	}
	plan, err := EnsureRelayForXrayInbound(target, "11111111-1111-1111-1111-111111111111", RelayOptions{
		SourceName:   "src",
		TargetNodeID: 2,
		TargetHost:   "target.example.com",
		TargetName:   "target",
		TargetPort:   443,
	})
	if err != nil {
		t.Fatalf("EnsureRelayForXrayInbound 出错: %v", err)
	}
	body, err := phpjson.EncodeUnescaped(plan.Settings)
	if err != nil {
		t.Fatalf("编码中转 settings 出错: %v", err)
	}
	if !strings.Contains(string(body), `"encryption":"`+enc+`"`) {
		t.Fatalf("中转出站未携带目标入站的 encryption: %s", body)
	}
	if strings.Contains(string(body), ".600s.") {
		t.Fatalf("中转出站不应误用服务端 decryption: %s", body)
	}
}

func TestRelayOutboundVlessEncryptionDefaultsToNone(t *testing.T) {
	cases := map[string]string{
		"legacy": `{"decryption":"none"}`,
		"empty":  `{}`,
		"none":   `{"decryption":"none","encryption":"none"}`,
	}
	for name, settings := range cases {
		t.Run(name, func(t *testing.T) {
			target := Inbound{
				ID:             10,
				Tag:            "vless-target",
				Protocol:       "vless",
				Port:           443,
				Settings:       json.RawMessage(settings),
				StreamSettings: json.RawMessage(`{"network":"tcp","security":"none"}`),
			}
			plan, err := EnsureRelayForXrayInbound(target, "11111111-1111-1111-1111-111111111111", RelayOptions{
				SourceName:   "src",
				TargetNodeID: 2,
				TargetHost:   "target.example.com",
				TargetName:   "target",
				TargetPort:   443,
			})
			if err != nil {
				t.Fatalf("EnsureRelayForXrayInbound 出错: %v", err)
			}
			body, err := phpjson.EncodeUnescaped(plan.Settings)
			if err != nil {
				t.Fatalf("编码中转 settings 出错: %v", err)
			}
			if !strings.Contains(string(body), `"encryption":"none"`) {
				t.Fatalf("未启用 VLESS Encryption 时中转应回落 encryption=none: %s", body)
			}
		})
	}
}
