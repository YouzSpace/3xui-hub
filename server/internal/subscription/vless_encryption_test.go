package subscription

// VLESS Encryption 订阅链路：
//   - Xray URI 只有非 none 才追加 encryption 参数；
//   - Clash/mihomo 把 encryption 透传成 proxy.encryption；
//   - sing-box 暂不支持该字段，必须跳过并计入 singbox-vless-encryption。

import (
	"strings"
	"testing"
)

func vlessEncTestInbound(settings string) XrayInbound {
	return XrayInbound{
		ID:             71,
		NodeID:         1,
		Tag:            "vless-enc",
		Protocol:       "vless",
		Port:           443,
		Settings:       settings,
		StreamSettings: `{"network":"tcp","security":"none"}`,
		Enabled:        true,
	}
}

func TestXrayVlessURIEncryptionParam(t *testing.T) {
	node := Node{Name: "US01", Host: "us1.example.com"}
	user := &User{ID: 25, UUID: "ddeca4bb-be29-418f-bc49-641ddd05c593"}
	enc := "mlkem768x25519plus.native.0rtt.client-key"

	link := xrayVlessURI(node, vlessEncTestInbound(`{"decryption":"none","encryption":"`+enc+`"}`), user, "us1.example.com")
	if !strings.Contains(link, "encryption="+enc) {
		t.Fatalf("订阅链接缺少 encryption 参数: %s", link)
	}

	for name, settings := range map[string]string{
		"legacy": `{"decryption":"none"}`,
		"none":   `{"decryption":"none","encryption":"none"}`,
		"empty":  ``,
	} {
		t.Run(name, func(t *testing.T) {
			link := xrayVlessURI(node, vlessEncTestInbound(settings), user, "us1.example.com")
			if strings.Contains(link, "encryption=") {
				t.Fatalf("未启用 VLESS Encryption 时不应写 encryption 参数: %s", link)
			}
		})
	}
}

func TestClashVlessEncryptionRoundTrip(t *testing.T) {
	node := Node{Name: "US01", Host: "us1.example.com"}
	user := &User{ID: 25, UUID: "ddeca4bb-be29-418f-bc49-641ddd05c593"}
	enc := "mlkem768x25519plus.native.0rtt.client-key"
	link := xrayVlessURI(node, vlessEncTestInbound(`{"decryption":"none","encryption":"`+enc+`"}`), user, "us1.example.com")

	s := &Service{}
	cfg := &siteConfigReader{values: map[string]string{}}
	skipped := newSkipStats()
	proxy := s.parseLinkToClashProxy(link, map[string]int{}, cfg, skipped)
	if proxy == nil {
		t.Fatalf("Clash 应能解析带 VLESS Encryption 的链接: %s", link)
	}
	if got := jsonFieldString(proxy, "encryption"); got != enc {
		t.Fatalf("Clash proxy.encryption = %q，期望 %q", got, enc)
	}
	if skipped.sum() != 0 {
		t.Fatalf("Clash 不应跳过 VLESS Encryption 节点: %s", skipped.String())
	}
}

func TestSingboxSkipsVlessEncryption(t *testing.T) {
	node := Node{Name: "US01", Host: "us1.example.com"}
	user := &User{ID: 25, UUID: "ddeca4bb-be29-418f-bc49-641ddd05c593"}
	enc := "mlkem768x25519plus.native.0rtt.client-key"
	link := xrayVlessURI(node, vlessEncTestInbound(`{"decryption":"none","encryption":"`+enc+`"}`), user, "us1.example.com")

	s := &Service{}
	cfg := &siteConfigReader{values: map[string]string{}}
	skipped := newSkipStats()
	outbound := s.parseLinkToSingboxOutbound(link, map[string]int{}, cfg, skipped)
	if outbound != nil {
		t.Fatalf("sing-box 暂不支持 VLESS Encryption，不应产出节点: %v", outbound)
	}
	if skipped.counts[skipSingboxVlessEnc] != 1 {
		t.Fatalf("应计入 singbox-vless-encryption 一次，实际统计: %s", skipped.String())
	}
	if !strings.Contains(skipped.String(), "singbox-vless-encryption=1") {
		t.Fatalf("跳过原因输出不符: %s", skipped.String())
	}

	legacyLink := xrayVlessURI(node, vlessEncTestInbound(`{"decryption":"none"}`), user, "us1.example.com")
	legacyOutbound := s.parseLinkToSingboxOutbound(legacyLink, map[string]int{}, cfg, newSkipStats())
	if legacyOutbound == nil {
		t.Fatal("普通 VLESS 节点仍应下发给 sing-box")
	}
	if got := jsonFieldString(legacyOutbound, "encryption"); got != "" {
		t.Fatalf("sing-box 出站不应输出 encryption 字段，实际 %q", got)
	}
}
