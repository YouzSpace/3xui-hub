package admin

// B1 批（TLS 入站参数对齐 3x-ui）的落库单测：
//   - 新建：表单协商自动填充 → 落库带默认值（min 1.2 / max 1.3 / alpn [h2,http/1.1] / 开关 false）
//   - 编辑：请求没带 = 沿用落库旧值；带了 = 按请求（含显式清空 alpn → []）
//   - 高级可选：留空不落键（cipherSuites / echServerKeys / echConfigList / curvePreferences / settings 段）
//   - pinnedSha256Field：合法 64 位 hex 保留、非法过滤、全非法 → 不落键
//   - tlsVersionField：非法值回落旧值再回落默认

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
		"protocol":       "vless",
		"tag":            "in-tls",
		"port":           8443,
		"security":       "tls",
		"network":        "tcp",
		"tls_server_name": "example.com",
		"tls_cert_id":    5,
	}
}



// tlsSettingsOf 从 input 构造结果里取 tlsSettings（测试失败直接 Fatal）。
func tlsSettingsOf(t *testing.T, d *NodeDomain, input map[string]any) *jsObj {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/nodes/42/xray-inbounds", nil)
	in, ok := d.buildInboundInput(c, &NodeRecord{ID: 1}, input, nil)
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

func TestTLSInboundDefaults(t *testing.T) {
	d := NewNodeDomain(NodeDeps{Store: newProtocolStore()})
	tls := tlsSettingsOf(t, d, newTLSInput())

	// 默认三件套必须显式落库（所见即所得，对齐 3x-ui 表单自动填充）
	if got := jsonDefaultString(tls, "", "minVersion"); got != "1.2" {
		t.Fatalf("minVersion 默认应为 1.2，got %q", got)
	}
	if got := jsonDefaultString(tls, "", "maxVersion"); got != "1.3" {
		t.Fatalf("maxVersion 默认应为 1.3，got %q", got)
	}
	alpn, ok := jsonGet(tls, "alpn").(jsArr)
	if !ok || len(alpn) != 1 || alpn[0] != "h2" {
		t.Fatalf("alpn 默认应为 [h2]，got %v", jsonGet(tls, "alpn"))
	}
	// 开关默认 false 且落库
	if jsonBoolAt(tls, "rejectUnknownSni") {
		t.Fatalf("rejectUnknownSni 默认应落 false")
	}
	if jsonBoolAt(tls, "enableSessionResumption") {
		t.Fatalf("enableSessionResumption 默认应落 false")
	}
	// 高级可选留空不落键
	for _, key := range []string{"cipherSuites", "echServerKeys", "echConfigList", "masterKeyLog", "curvePreferences", "settings"} {
		if jsonGet(tls, key) != nil {
			t.Fatalf("留空时 %s 不应落键", key)
		}
	}
}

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

	tls := tlsSettingsOf(t, d, in)

	if got := jsonDefaultString(tls, "", "minVersion"); got != "1.3" {
		t.Fatalf("minVersion 应为 1.3，got %q", got)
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
	// pinned：合法 64 hex 保留（转小写），非法项过滤
	pins, _ := jsonGet(client, "pinnedPeerCertSha256").(jsArr)
	if len(pins) != 1 {
		t.Fatalf("pinned 应只保留 1 条合法 hex，got %v", pins)
	}
	if pins[0].(string) != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("pinned 应转小写，got %v", pins[0])
	}
}

func TestTLSInboundALPNExplicitEmpty(t *testing.T) {
	d := NewNodeDomain(NodeDeps{Store: newProtocolStore()})
	in := newTLSInput()
	in["tls_alpn"] = []any{} // 显式清空 = 不限制
	tls := tlsSettingsOf(t, d, in)
	alpn, ok := jsonGet(tls, "alpn").(jsArr)
	if !ok || len(alpn) != 0 {
		t.Fatalf("显式清空 alpn 应落 []，got %v", jsonGet(tls, "alpn"))
	}
}

func TestTLSVersionFieldFallsBack(t *testing.T) {
	// 非法版本值：先回落旧值，再回落默认
	if got := tlsVersionField(map[string]any{"k": "9.9"}, "k", nil, "minVersion", "1.2"); got != "1.2" {
		t.Fatalf("非法值应回落默认 1.2，got %q", got)
	}
	prev := mustJS(t, `{"minVersion":"1.1"}`)
	if got := tlsVersionField(map[string]any{"k": "bogus"}, "k", prev, "minVersion", "1.2"); got != "1.1" {
		t.Fatalf("非法值应回落旧值 1.1，got %q", got)
	}
}

func TestPinnedSha256Field(t *testing.T) {
	if got := pinnedSha256Field(nil); got != nil {
		t.Fatalf("nil 应返回 nil")
	}
	got := pinnedSha256Field("AABB" + strings.Repeat("00", 30) + ",xyz")
	if len(got) != 1 || !strings.HasPrefix(got[0], "aabb") {
		t.Fatalf("非法项应被过滤，got %v", got)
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
