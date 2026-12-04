package admin

// REALITY 兼容（issue #152）：表单留空 minClientVer 时落库值必须是 1.0.0。
//
// 留空会让内核按默认 26.3.27 卡客户端，mihomo / sing-box 握手失败；
// 1.0.0 等价于「不限制」。显式值原样保留。

import (
	"errors"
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
			settings, _ := d.realitySettings(c.input, "PUBKEY", nil)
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
	settings, _ := d.realitySettings(map[string]any{"min_client_ver": " 1.8.0 "}, "PUBKEY", nil)
	if got, _ := settings.get("minClientVer"); got != "1.8.0" {
		t.Fatalf("minClientVer = %#v，期望 \"1.8.0\"（应 trim 后原样保留）", got)
	}
}

// TestResolveRealitySpares：保存时逐条拨测，通过的保留、失败的丢弃并给原因；
// 超过 3 条 / 与主目标重复的也丢弃；server_name 原样带进落库形状。
func TestResolveRealitySpares(t *testing.T) {
	// 拨测桩：只有 ok 列表里的 dest 通过。
	orig := realitySpareProbe
	defer func() { realitySpareProbe = orig }()
	pass := map[string]bool{"good1.com:443": true, "good2.com:443": true}
	realitySpareProbe = func(host, port, sni string) error {
		if pass[host+":"+port] {
			return nil
		}
		return errors.New("TLS 握手失败：connection refused")
	}

	raw := []any{
		map[string]any{"dest": "good1.com:443", "server_name": "good1.com"},
		map[string]any{"dest": "bad.com:443"},
		map[string]any{"dest": "good2.com:443"},
		map[string]any{"dest": "dead.example.com:443"}, // 与主目标重复
		map[string]any{"dest": "extra.com:443"},        // 超上限（前面已 3 条）
	}
	kept, rejected := resolveRealitySpares(raw, "dead.example.com:443")
	if len(kept) != 2 {
		t.Fatalf("应保留 2 条可用备用，实际 %d：%+v", len(kept), kept)
	}
	if kept[0].Dest != "good1.com:443" || kept[0].ServerName != "good1.com" {
		t.Fatalf("第一条保留不对：%+v", kept[0])
	}
	if kept[1].Dest != "good2.com:443" {
		t.Fatalf("第二条保留不对：%+v", kept[1])
	}
	if len(rejected) != 3 {
		t.Fatalf("应丢弃 3 条（失败 / 重复 / 超上限），实际 %d：%+v", len(rejected), rejected)
	}
	for _, r := range rejected {
		if r.Reason == "" {
			t.Fatalf("丢弃条目必须带原因：%+v", r)
		}
	}
}

// TestResolveRealitySparesEmpty：空数组 = 清空，不报错。
func TestResolveRealitySparesEmpty(t *testing.T) {
	kept, rejected := resolveRealitySpares([]any{}, "main:443")
	if len(kept) != 0 || len(rejected) != 0 {
		t.Fatalf("空数组应清空，实际 kept=%v rejected=%v", kept, rejected)
	}
}

// TestRealitySparesRoundTrip：落库形状 → 回填形状 双向一致。
func TestRealitySparesRoundTrip(t *testing.T) {
	spares := []realitySpareEntry{{Dest: "s1.com:443", ServerName: "s1.com"}, {Dest: "s2.com:443"}}
	arr := realitySparesToJSArr(spares)
	if len(arr) != 2 {
		t.Fatalf("落库数组长度 = %d", len(arr))
	}
	// 第二条没有 serverName：不应落空键
	if _, ok := arr[1].(*jsObj).get("serverName"); ok {
		t.Fatal("空 server_name 不应写进落库形状")
	}
	present := realitySparesPresent(arr)
	if len(present) != 2 {
		t.Fatalf("回填数组长度 = %d", len(present))
	}
	if got := jsonGetString(present[1], "server_name"); got != "" {
		t.Fatalf("回填空 server_name 应为空串，实际 %q", got)
	}
}
