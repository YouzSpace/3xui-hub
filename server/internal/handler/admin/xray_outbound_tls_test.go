package admin

// 出站 TLS 参数组装的单测：settings 子对象层级统一 + 留空不落键。
//
// 与 PR 原实现的关键差别：PR 在没配 ECH 时把 pinnedPeerCertSha256 / verifyPeerCertByName
// 写到 tlsSettings 顶层，配了 ECH 才写进 settings 子对象。这里统一成：只要这两项任一有值，
// 就建 settings 子对象写进去。

import (
	"testing"

	"controlhub-server/internal/protocol/security"
)

// tlsSettingsFromBytes 解析 security.TLS 的输出并取 tlsSettings 对象。
func tlsSettingsFromBytes(t *testing.T, raw []byte) *jsObj {
	t.Helper()
	parsed, err := parseOrderedJS(raw)
	if err != nil {
		t.Fatalf("解析 TLS 段失败: %v", err)
	}
	tls, ok := jsonGet(parsed, "tlsSettings").(*jsObj)
	if !ok {
		t.Fatalf("TLS 段里没有 tlsSettings: %s", string(raw))
	}
	return tls
}

// TestOutboundTLSNoExtraKeys：零值 extra → 只落 serverName，不落任何可选键。
func TestOutboundTLSNoExtraKeys(t *testing.T) {
	tls := tlsSettingsFromBytes(t, security.TLS("upstream.example.com", false, security.OutboundTLSExtra{}))
	if got := jsonDefaultString(tls, "", "serverName"); got != "upstream.example.com" {
		t.Fatalf("serverName 应落库，got %q", got)
	}
	for _, key := range []string{"alpn", "fingerprint", "minVersion", "maxVersion", "settings", "disableSystemRoot"} {
		if jsonGet(tls, key) != nil {
			t.Fatalf("零值 extra 时不应落 %s，实际 %v", key, jsonGet(tls, key))
		}
	}
}

// TestOutboundTLSVerifyOnlyGoesIntoSettings：只配 verifyPeerCertByName 时也必须落进
// settings 子对象（不能写到 tlsSettings 顶层）。
func TestOutboundTLSVerifyOnlyGoesIntoSettings(t *testing.T) {
	tls := tlsSettingsFromBytes(t, security.TLS("upstream.example.com", false, security.OutboundTLSExtra{
		VerifyPeerCertByName: "upstream.example.com",
	}))
	if jsonGet(tls, "verifyPeerCertByName") != nil {
		t.Fatalf("verifyPeerCertByName 不应写在 tlsSettings 顶层")
	}
	settings, ok := jsonGet(tls, "settings").(*jsObj)
	if !ok {
		t.Fatalf("应建 settings 子对象")
	}
	if got := jsonDefaultString(settings, "", "verifyPeerCertByName"); got != "upstream.example.com" {
		t.Fatalf("settings.verifyPeerCertByName 应落库，got %q", got)
	}
}

// TestOutboundTLSPinnedOnlyGoesIntoSettings：只配 pinnedPeerCertSha256 同样进 settings。
func TestOutboundTLSPinnedOnlyGoesIntoSettings(t *testing.T) {
	pin := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tls := tlsSettingsFromBytes(t, security.TLS("upstream.example.com", false, security.OutboundTLSExtra{
		PinnedPeerCertSha256: []string{pin},
	}))
	if jsonGet(tls, "pinnedPeerCertSha256") != nil {
		t.Fatalf("pinnedPeerCertSha256 不应写在 tlsSettings 顶层")
	}
	settings, ok := jsonGet(tls, "settings").(*jsObj)
	if !ok {
		t.Fatalf("应建 settings 子对象")
	}
	pins, _ := jsonGet(settings, "pinnedPeerCertSha256").(jsArr)
	if len(pins) != 1 || pins[0] != pin {
		t.Fatalf("settings.pinnedPeerCertSha256 应落库，got %v", jsonGet(settings, "pinnedPeerCertSha256"))
	}
}

// TestOutboundTLSFullExtra：版本/alpn/指纹/ECH/pinned/vcn 同落，settings 合并在同一对象。
func TestOutboundTLSFullExtra(t *testing.T) {
	pin := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	tls := tlsSettingsFromBytes(t, security.TLS("upstream.example.com", false, security.OutboundTLSExtra{
		Fingerprint:          "chrome",
		ALPN:                 []string{"h2", "h3"},
		MinVersion:           "1.2",
		MaxVersion:           "1.3",
		ECHConfigList:        "cf-ech.com+https://dns.example.com/dns-query",
		PinnedPeerCertSha256: []string{pin},
		VerifyPeerCertByName: "upstream.example.com",
		DisableSystemRoot:    true,
	}))
	if got := jsonDefaultString(tls, "", "fingerprint"); got != "chrome" {
		t.Fatalf("fingerprint 应落库，got %q", got)
	}
	if got := jsonDefaultString(tls, "", "minVersion"); got != "1.2" {
		t.Fatalf("minVersion 应落库，got %q", got)
	}
	if got := jsonDefaultString(tls, "", "maxVersion"); got != "1.3" {
		t.Fatalf("maxVersion 应落库，got %q", got)
	}
	alpn, _ := jsonGet(tls, "alpn").(jsArr)
	if len(alpn) != 2 || alpn[0] != "h2" || alpn[1] != "h3" {
		t.Fatalf("alpn 应为 [h2 h3]，got %v", jsonGet(tls, "alpn"))
	}
	if !jsonBoolAt(tls, "disableSystemRoot") {
		t.Fatalf("disableSystemRoot 应落 true")
	}
	settings, ok := jsonGet(tls, "settings").(*jsObj)
	if !ok {
		t.Fatalf("应建 settings 子对象")
	}
	if got := jsonDefaultString(settings, "", "echConfigList"); got != "cf-ech.com+https://dns.example.com/dns-query" {
		t.Fatalf("settings.echConfigList 应落库，got %q", got)
	}
	if got := jsonDefaultString(settings, "", "verifyPeerCertByName"); got != "upstream.example.com" {
		t.Fatalf("settings.verifyPeerCertByName 应落库，got %q", got)
	}
	pins, _ := jsonGet(settings, "pinnedPeerCertSha256").(jsArr)
	if len(pins) != 1 || pins[0] != pin {
		t.Fatalf("settings.pinnedPeerCertSha256 应落库，got %v", jsonGet(settings, "pinnedPeerCertSha256"))
	}
}

// TestOutboundTLSHysteriaH3：HY2 强制 alpn=[h3]，不受 extra.ALPN 影响。
func TestOutboundTLSHysteriaH3(t *testing.T) {
	tls := tlsSettingsFromBytes(t, security.TLS("upstream.example.com", true, security.OutboundTLSExtra{
		ALPN: []string{"h2"},
	}))
	alpn, _ := jsonGet(tls, "alpn").(jsArr)
	if len(alpn) != 1 || alpn[0] != "h3" {
		t.Fatalf("HY2 的 alpn 应固定为 [h3]，got %v", jsonGet(tls, "alpn"))
	}
}

// TestOutboundTLSExtraFromInput：outboundTLSExtra 的输入过滤（非法版本/alpn 丢弃）。
func TestOutboundTLSExtraFromInput(t *testing.T) {
	e := outboundTLSExtra(map[string]any{
		"tls_min_version":     "9.9", // 非法
		"tls_max_version":     "1.3",
		"tls_alpn":            []any{"h2", "bogus"},
		"tls_fingerprint":     " chrome ",
		"tls_ech_config_list": "cf-ech.com+https://dns.example.com/dns-query",
	})
	if e.MinVersion != "" {
		t.Fatalf("非法版本应被丢弃，got %q", e.MinVersion)
	}
	if e.MaxVersion != "1.3" {
		t.Fatalf("合法版本应保留，got %q", e.MaxVersion)
	}
	if len(e.ALPN) != 1 || e.ALPN[0] != "h2" {
		t.Fatalf("alpn 非法项应被过滤，got %v", e.ALPN)
	}
	if e.Fingerprint != "chrome" {
		t.Fatalf("fingerprint 应去空格，got %q", e.Fingerprint)
	}
	if e.ECHConfigList == "" {
		t.Fatalf("echConfigList 应保留")
	}
}
