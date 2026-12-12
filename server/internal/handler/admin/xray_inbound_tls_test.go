package admin

// TLS 入站参数的落库单测（本仓口径：**请求显式带了才落键**）。
//
// 与 PR 原实现的关键差别：
//   - 新建入站不带 TLS 参数 → tlsSettings 里不出现 minVersion / maxVersion / alpn / 开关，
//     让内核按自己的默认值走（存量入站升级后配置逐字节不变）；
//   - 请求显式带值 → 按请求落键；显式空串 = 清空（不落键）；
//   - 编辑：请求没带的键沿用库里旧值；
//   - 高级可选（cipherSuites / echServerKeys / echConfigList / curvePreferences / settings）
//     留空不落键；
//   - pinnedSha256Field：合法 64 位 hex 保留、非法过滤、全非法 → 不落键。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// newTLSInput 构造最小 TLS 入站请求（证书引用 5，其余默认）。
func newTLSInput() map[string]any {
	return map[string]any{
		"protocol":        "vless",
		"tag":             "in-tls",
		"port":            8443,
		"security":        "tls",
		"network":         "tcp",
		"tls_server_name": "example.com",
		"tls_cert_id":     5,
	}
}

// tlsSettingsOf 从 input 构造结果里取 tlsSettings（测试失败直接 Fatal）。
func tlsSettingsOf(t *testing.T, d *NodeDomain, input map[string]any, existing *XrayInboundRecord) *jsObj {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/nodes/42/xray-inbounds", nil)
	in, ok := d.buildInboundInput(c, &NodeRecord{ID: 1}, input, existing)
	if !ok {
		t.Fatalf("buildInboundInput 失败: TLS 入站被拒: %s", rec.Body.String())
	}
	parsed, err := parseOrderedJS(in.StreamSettings)
	if err != nil {
		t.Fatalf("解析 stream_settings 失败: %v", err)
	}
	tls, ok := jsonGet(parsed, "tlsSettings").(*jsObj)
	if !ok {
		t.Fatalf("stream_settings 里没有 tlsSettings 对象")
	}
	return tls
}

// TestTLSInboundNoDefaultKeys：新建入站不带 TLS 参数时不得落任何默认键。
//
// 这是本任务最关键的口径：PR 原实现会无条件写 min 1.2 / max 1.3 / alpn [h2]，
// 这里必须保持「不落键」（内核默认）。
func TestTLSInboundNoDefaultKeys(t *testing.T) {
	d := NewNodeDomain(NodeDeps{Store: newProtocolStore()})
	tls := tlsSettingsOf(t, d, newTLSInput(), nil)

	for _, key := range []string{
		"minVersion", "maxVersion", "alpn",
		"rejectUnknownSni", "disableSystemRoot", "enableSessionResumption",
		"cipherSuites", "echServerKeys", "echConfigList", "masterKeyLog",
		"curvePreferences", "settings",
	} {
		if jsonGet(tls, key) != nil {
			t.Fatalf("未显式传 %s 时不应落键，实际 %v", key, jsonGet(tls, key))
		}
	}
}

// TestTLSInboundExplicitValues：显式传值必须按请求落键。
func TestTLSInboundExplicitValues(t *testing.T) {
	d := NewNodeDomain(NodeDeps{Store: newProtocolStore()})
	in := newTLSInput()
	in["tls_min_version"] = "1.3"
	in["tls_max_version"] = "1.3"
	in["tls_alpn"] = []any{"h3"}
	in["tls_reject_unknown_sni"] = true
	in["tls_session_resumption"] = true
	in["tls_cipher_suites"] = "TLS_AES_128_GCM_SHA256"
	in["tls_ech_config_list"] = "cf-ech.com+https://dns.example.com/dns-query"
	in["tls_fingerprint"] = "chrome"
	in["tls_pinned_peer_cert_sha256"] = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA,short"

	tls := tlsSettingsOf(t, d, in, nil)

	if got := jsonDefaultString(tls, "", "minVersion"); got != "1.3" {
		t.Fatalf("minVersion 应为 1.3，got %q", got)
	}
	if got := jsonDefaultString(tls, "", "maxVersion"); got != "1.3" {
		t.Fatalf("maxVersion 应为 1.3，got %q", got)
	}
	alpn, _ := jsonGet(tls, "alpn").(jsArr)
	if len(alpn) != 1 || alpn[0] != "h3" {
		t.Fatalf("alpn 应为 [h3]，got %v", jsonGet(tls, "alpn"))
	}
	if !jsonBoolAt(tls, "rejectUnknownSni") || !jsonBoolAt(tls, "enableSessionResumption") {
		t.Fatalf("开关应按请求落 true")
	}
	if got := jsonDefaultString(tls, "", "cipherSuites"); got != "TLS_AES_128_GCM_SHA256" {
		t.Fatalf("cipherSuites 应落库，got %q", got)
	}
	client, ok := jsonGet(tls, "settings").(*jsObj)
	if !ok {
		t.Fatalf("settings 段应落库（有 fingerprint/ech/pinned）")
	}
	if got := jsonDefaultString(client, "", "fingerprint"); got != "chrome" {
		t.Fatalf("settings.fingerprint 应为 chrome，got %q", got)
	}
	if got := jsonDefaultString(client, "", "echConfigList"); got != "cf-ech.com+https://dns.example.com/dns-query" {
		t.Fatalf("settings.echConfigList 应落库，got %q", got)
	}
	// pinned：合法 64 hex 保留（转小写），非法项过滤
	pins, _ := jsonGet(client, "pinnedPeerCertSha256").(jsArr)
	if len(pins) != 1 {
		t.Fatalf("pinned 应只保留 1 条合法 hex，got %v", pins)
	}
	if pins[0].(string) != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("pinned 应转小写，got %v", pins[0])
	}
}

// TestTLSInboundALPNExplicitEmpty：显式传空数组 = 清空（落 []）。
func TestTLSInboundALPNExplicitEmpty(t *testing.T) {
	d := NewNodeDomain(NodeDeps{Store: newProtocolStore()})
	in := newTLSInput()
	in["tls_alpn"] = []any{} // 显式清空 = 不限制
	tls := tlsSettingsOf(t, d, in, nil)
	alpn, ok := jsonGet(tls, "alpn").(jsArr)
	if !ok || len(alpn) != 0 {
		t.Fatalf("显式清空 alpn 应落 []，got %v", jsonGet(tls, "alpn"))
	}
}

// TestTLSInboundEditKeepsOldValues：编辑老入站、请求不带 TLS 参数 → 库里旧值原样保留。
//
// 变异验证用：把 tlsVersionChoice 的「没带沿用旧值」改成无条件默认，这条必须变红。
func TestTLSInboundEditKeepsOldValues(t *testing.T) {
	d := NewNodeDomain(NodeDeps{Store: newProtocolStore()})
	existing := &XrayInboundRecord{
		ID:     9,
		NodeID: 1,
		Tag:    "in-tls",
		StreamSettings: []byte(`{"network":"tcp","security":"tls","tlsSettings":{` +
			`"serverName":"example.com","minVersion":"1.1","maxVersion":"1.2",` +
			`"alpn":["h3"],"rejectUnknownSni":true,` +
			`"cipherSuites":"TLS_AES_256_GCM_SHA384",` +
			`"settings":{"fingerprint":"firefox"}}}`),
	}
	in := newTLSInput()
	// 编辑请求不带任何 tls_* 新字段：必须沿用旧值。
	tls := tlsSettingsOf(t, d, in, existing)

	if got := jsonDefaultString(tls, "", "minVersion"); got != "1.1" {
		t.Fatalf("编辑未带 minVersion 应沿用旧值 1.1，got %q", got)
	}
	if got := jsonDefaultString(tls, "", "maxVersion"); got != "1.2" {
		t.Fatalf("编辑未带 maxVersion 应沿用旧值 1.2，got %q", got)
	}
	alpn, _ := jsonGet(tls, "alpn").(jsArr)
	if len(alpn) != 1 || alpn[0] != "h3" {
		t.Fatalf("编辑未带 alpn 应沿用旧值 [h3]，got %v", jsonGet(tls, "alpn"))
	}
	if !jsonBoolAt(tls, "rejectUnknownSni") {
		t.Fatalf("编辑未带 rejectUnknownSni 应沿用旧值 true")
	}
	if got := jsonDefaultString(tls, "", "cipherSuites"); got != "TLS_AES_256_GCM_SHA384" {
		t.Fatalf("编辑未带 cipherSuites 应沿用旧值，got %q", got)
	}
	if got := jsonDefaultString(jsonGet(tls, "settings"), "", "fingerprint"); got != "firefox" {
		t.Fatalf("编辑未带 fingerprint 应沿用旧值 firefox，got %q", got)
	}
}

// TestTLSInboundEditLegacyNoKeys：编辑「老入站」（库里 tlsSettings 只有 serverName），
// 请求也不带任何 TLS 新字段 → 一个默认键都不许凭空写出来。
//
// 这是任务书点名的那条验收口径：编辑不能自动写入 minVersion / maxVersion / alpn。
func TestTLSInboundEditLegacyNoKeys(t *testing.T) {
	d := NewNodeDomain(NodeDeps{Store: newProtocolStore()})
	existing := &XrayInboundRecord{
		ID:             9,
		NodeID:         1,
		Tag:            "in-tls",
		StreamSettings: []byte(`{"network":"tcp","security":"tls","tlsSettings":{"serverName":"example.com"}}`),
	}
	tls := tlsSettingsOf(t, d, newTLSInput(), existing)

	if got := jsonDefaultString(tls, "", "serverName"); got != "example.com" {
		t.Fatalf("serverName 应保留，got %q", got)
	}
	for _, key := range []string{
		"minVersion", "maxVersion", "alpn",
		"rejectUnknownSni", "disableSystemRoot", "enableSessionResumption",
		"cipherSuites", "echServerKeys", "echConfigList", "masterKeyLog",
		"curvePreferences", "settings",
	} {
		if jsonGet(tls, key) != nil {
			t.Fatalf("编辑老入站不应凭空写入 %s，实际 %v", key, jsonGet(tls, key))
		}
	}
}

// TestTLSVersionChoiceFallsBack：非法版本值 → 沿用旧值；都没有 → 不落键。
func TestTLSVersionChoiceFallsBack(t *testing.T) {
	if got := tlsVersionChoice(map[string]any{"k": "9.9"}, "k", nil, "minVersion"); got != "" {
		t.Fatalf("非法值且无旧值应返回空（不落键），got %q", got)
	}
	prev := mustJS(t, `{"minVersion":"1.1"}`)
	if got := tlsVersionChoice(map[string]any{"k": "bogus"}, "k", prev, "minVersion"); got != "1.1" {
		t.Fatalf("非法值应回落旧值 1.1，got %q", got)
	}
	if got := tlsVersionChoice(map[string]any{"k": "1.3"}, "k", prev, "minVersion"); got != "1.3" {
		t.Fatalf("合法值应优先于旧值，got %q", got)
	}
}

// TestPinnedSha256Field：合法 64 位 hex 保留、非法过滤、全非法 → nil。
func TestPinnedSha256Field(t *testing.T) {
	if got := pinnedSha256Field(nil); got != nil {
		t.Fatalf("nil 应返回 nil")
	}
	got := pinnedSha256Field("AABB" + strings.Repeat("00", 30) + ",xyz")
	if len(got) != 1 || !strings.HasPrefix(got[0], "aabb") {
		t.Fatalf("非法项应被过滤，got %v", got)
	}
	if got := pinnedSha256Field("short,also-short"); got != nil {
		t.Fatalf("全非法应返回 nil，got %v", got)
	}
}

// mustJS 解析 JSON 串成 *jsObj（测试辅助）。
func mustJS(t *testing.T, s string) *jsObj {
	t.Helper()
	v, err := parseOrderedJS([]byte(s))
	if err != nil {
		t.Fatalf("解析 JSON 失败: %v", err)
	}
	obj, ok := v.(*jsObj)
	if !ok {
		t.Fatalf("应为对象: %s", s)
	}
	return obj
}
