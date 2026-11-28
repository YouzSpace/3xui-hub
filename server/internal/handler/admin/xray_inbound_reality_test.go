package admin

// REALITY 兼容（issue #152）：表单留空 minClientVer 时落库值必须是 1.0.0。
//
// 留空会让内核按默认 26.3.27 卡客户端，mihomo / sing-box 握手失败；
// 1.0.0 等价于「不限制」。显式值原样保留。

import (
	"testing"
)

// TestRealitySettingsMinClientVerDefault：三种「留空」形态（缺键 / 空串 / 纯空白）都落 1.0.0。
func TestRealitySettingsMinClientVerDefault(t *testing.T) {
	cases := []struct {
		name  string
		input map[string]any
	}{
		{"缺键", map[string]any{}},
		{"空串", map[string]any{"min_client_ver": ""}},
		{"纯空白", map[string]any{"min_client_ver": "   "}},
	}
	d := &NodeDomain{}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			settings := d.realitySettings(c.input, "PUBKEY")
			got, _ := settings.get("minClientVer")
			if got != "1.0.0" {
				t.Fatalf("minClientVer = %#v，期望 \"1.0.0\"（留空会按 26.3.27 卡客户端）", got)
			}
		})
	}
}

// TestRealitySettingsMinClientVerExplicit：显式值原样落库。
func TestRealitySettingsMinClientVerExplicit(t *testing.T) {
	d := &NodeDomain{}
	settings := d.realitySettings(map[string]any{"min_client_ver": " 1.8.0 "}, "PUBKEY")
	if got, _ := settings.get("minClientVer"); got != "1.8.0" {
		t.Fatalf("minClientVer = %#v，期望 \"1.8.0\"（应 trim 后原样保留）", got)
	}
}
