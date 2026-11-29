package subscription

// sing-box 模板的校验与渲染测试。
//
// 重点不是「字符串替换对不对」（那太浅），而是「换完还能不能被客户端解析」：
// 每一条渲染结果都再 json.Unmarshal 一遍，模拟 sing-box 真实读配置的动作。
//
// 变异测试锚点：
//   - ValidateSingboxTemplate 去掉占位符检查 → TestValidateSingboxTemplate 的「无占位符」用例会红；
//   - 去掉 JSON 合法性检查 → 「非法 JSON」用例会红；
//   - RenderSingboxTemplate 把 __ALL__ 换成带方括号的数组 → 所有渲染用例都红（嵌套数组）。

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateSingboxTemplate(t *testing.T) {
	cases := []struct {
		name    string
		tmpl    string
		wantErr bool
	}{
		{"内置默认模板", DefaultSingboxTemplate, false},
		{"只有 ALL 占位符", `{"outbounds":["__ALL__"]}`, false},
		{"只有 TAGS 占位符", `{"outbounds":[{"type":"selector","tag":"proxy","outbounds":["__TAGS__"]}]}`, false},
		{"两个占位符都有", `{"outbounds":["__ALL__"],"x":["__TAGS__"]}`, false},
		{"空模板", "  ", true},
		{"没有占位符", `{"outbounds":[]}`, true},
		{"非法 JSON", `{"outbounds":["__ALL__",`, true},
		{"是数组不是对象", `["__ALL__"]`, true},
	}
	for _, tc := range cases {
		err := ValidateSingboxTemplate(tc.tmpl)
		if tc.wantErr && err == nil {
			t.Fatalf("%s：应当报错却没报", tc.name)
		}
		if !tc.wantErr && err != nil {
			t.Fatalf("%s：不应报错，得到 %v", tc.name, err)
		}
	}
}

func TestRenderSingboxTemplate(t *testing.T) {
	tmpl := `{
  "outbounds": [
    {"type":"direct","tag":"direct"},
    {"type":"selector","tag":"proxy","outbounds":["direct","__TAGS__"]},
    "__ALL__"
  ]
}`
	outbounds := `{"type":"vless","tag":"HK-01","server":"1.1.1.1"},
{"type":"trojan","tag":"JP-01","server":"2.2.2.2"}`
	tags := `"HK-01","JP-01"`

	got := RenderSingboxTemplate(tmpl, outbounds, tags)

	// 1) 必须还是合法 JSON
	var doc struct {
		Outbounds []struct {
			Type      string   `json:"type"`
			Tag       string   `json:"tag"`
			Outbounds []string `json:"outbounds"`
		} `json:"outbounds"`
	}
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("渲染结果不是合法 JSON: %v\n%s", err, got)
	}

	// 2) 节点出站被展开成数组元素（不能变成嵌套数组）
	if len(doc.Outbounds) != 4 {
		t.Fatalf("应得到 4 个出站（direct + selector + 2 节点，节点必须平铺），得到 %d:\n%s",
			len(doc.Outbounds), got)
	}
	if doc.Outbounds[2].Tag != "HK-01" || doc.Outbounds[3].Tag != "JP-01" {
		t.Fatalf("节点出站顺序/内容不对: %+v", doc.Outbounds)
	}

	// 3) selector 的 outbounds 拿到 tag 列表
	sel := doc.Outbounds[1]
	if sel.Type != "selector" {
		t.Fatalf("第二个出站应是 selector，得到 %q", sel.Type)
	}
	if len(sel.Outbounds) != 3 || sel.Outbounds[1] != "HK-01" || sel.Outbounds[2] != "JP-01" {
		t.Fatalf("selector 的 outbounds 应为 [direct HK-01 JP-01]，得到 %+v", sel.Outbounds)
	}
}

func TestRenderSingboxTemplateOnlyAll(t *testing.T) {
	tmpl := `{"outbounds":["__ALL__"]}`
	got := RenderSingboxTemplate(tmpl, `{"type":"vless","tag":"A"}`, `"A"`)
	var doc struct {
		Outbounds []map[string]any `json:"outbounds"`
	}
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("渲染结果不是合法 JSON: %v\n%s", err, got)
	}
	if len(doc.Outbounds) != 1 {
		t.Fatalf("应有 1 个出站，得到 %d: %s", len(doc.Outbounds), got)
	}
}

func TestDefaultTemplateSurvivesValidationAndRender(t *testing.T) {
	if err := ValidateSingboxTemplate(DefaultSingboxTemplate); err != nil {
		t.Fatalf("内置默认模板通不过自己的校验: %v", err)
	}
	got := RenderSingboxTemplate(DefaultSingboxTemplate, `{"type":"vless","tag":"N1"}`, `"N1"`)
	var doc map[string]any
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("默认模板渲染后不是合法 JSON: %v\n%s", err, got)
	}
	outbounds, _ := doc["outbounds"].([]any)
	if len(outbounds) != 3 {
		t.Fatalf("默认模板应产出 3 个出站（direct + selector + 节点），得到 %d:\n%s", len(outbounds), got)
	}
	if !strings.Contains(got, `"final": "proxy"`) && !strings.Contains(got, `"final":"proxy"`) {
		t.Fatalf("默认模板的 route.final 丢了:\n%s", got)
	}
}
