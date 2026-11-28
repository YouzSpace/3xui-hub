package nodeapi

// REALITY 兼容（issue #152）：realitySettings.minClientVer 留空时必须显式落 1.0.0。
//
// 留空时内核按默认 26.3.27 卡客户端版本，mihomo / sing-box 握手失败；
// 1.0.0 等价于「不限制」。显式值（如 1.8.0）保持原样下发，不被覆盖。

import (
	"encoding/json"
	"testing"
)

// renderRealityStream 渲染一个 vless+reality 入站，返回 streamSettings.realitySettings。
func renderRealityStream(t *testing.T, stream string) map[string]any {
	t.Helper()
	body, err := RenderJSON(renderGoldenData(RenderInbound{
		ID:             1,
		Tag:            "reality",
		Protocol:       "vless",
		Port:           443,
		Settings:       json.RawMessage(`{"decryption":"none"}`),
		StreamSettings: json.RawMessage(stream),
		Sniffing:       json.RawMessage(`{"enabled":true}`),
	}), nil)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	var doc struct {
		Inbounds []struct {
			StreamSettings struct {
				RealitySettings map[string]any `json:"realitySettings"`
			} `json:"streamSettings"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("解析渲染结果失败: %v", err)
	}
	if len(doc.Inbounds) != 1 {
		t.Fatalf("入站数量 = %d，期望 1", len(doc.Inbounds))
	}
	return doc.Inbounds[0].StreamSettings.RealitySettings
}

// TestRealityMinClientVerDefaultsTo100：minClientVer 缺失 / 空串 / 字段不存在三种形态都补 1.0.0。
func TestRealityMinClientVerDefaultsTo100(t *testing.T) {
	cases := []struct {
		name   string
		stream string
	}{
		{"字段缺失", `{"network":"tcp","security":"reality"}`},
		{"空串", `{"network":"tcp","security":"reality","realitySettings":{"minClientVer":""}}`},
		{"null", `{"network":"tcp","security":"reality","realitySettings":{"minClientVer":null}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rs := renderRealityStream(t, c.stream)
			if got, _ := rs["minClientVer"].(string); got != "1.0.0" {
				t.Fatalf("minClientVer = %#v，期望 \"1.0.0\"（留空会按 26.3.27 卡客户端）", rs["minClientVer"])
			}
		})
	}
}

// TestRealityMinClientVerExplicitPreserved：显式值原样下发，不被默认值覆盖。
func TestRealityMinClientVerExplicitPreserved(t *testing.T) {
	rs := renderRealityStream(t,
		`{"network":"tcp","security":"reality","realitySettings":{"minClientVer":"1.8.0"}}`)
	if got, _ := rs["minClientVer"].(string); got != "1.8.0" {
		t.Fatalf("minClientVer = %#v，期望 \"1.8.0\"", rs["minClientVer"])
	}
}

// TestRealityMinClientVerFieldOrder：minClientVer 必须出现在 realityAdvDefaults 的既有位置
// （xver / show 之后，maxClientVer 之前），保持在产物里字段顺序稳定。
func TestRealityMinClientVerFieldOrder(t *testing.T) {
	rs := renderRealityStream(t, `{"network":"tcp","security":"reality"}`)
	got := make([]string, 0, len(rs))
	for _, k := range realityAdvDefaultKeys() {
		if _, has := rs[k]; has {
			got = append(got, k)
		}
	}
	if len(got) == 0 || got[len(got)-1] != "minClientVer" {
		t.Fatalf("realitySettings 高级字段 = %v，minClientVer 应在既有默认表位置", got)
	}
}

// realityAdvDefaultKeys 取默认表的键顺序（保序 var，不能当 map 遍历）。
func realityAdvDefaultKeys() []string {
	out := make([]string, 0, len(realityAdvDefaults))
	for _, m := range realityAdvDefaults {
		out = append(out, m.Key)
	}
	return out
}
