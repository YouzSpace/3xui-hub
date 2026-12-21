package subscription

import (
	"strings"
	"testing"
)

func surgeTestLink(t *testing.T) string {
	t.Helper()
	for _, c := range matrixCombos() {
		if c.name == "vless/tcp/none" {
			return matrixLinkOf(t, c)
		}
	}
	t.Fatal("matrix 里没有 vless/tcp/none 组合")
	return ""
}

// TestSurgeInfoLinesAreComments：信息条目只能写注释，绝不能进 [Proxy]（否则 Surge 整份解析失败）。
func TestSurgeInfoLinesAreComments(t *testing.T) {
	svc := &Service{}
	user := &User{ID: 7, UUID: matrixUUID}
	cfg := &siteConfigReader{values: map[string]string{"sub_show_expire": "1", "sub_show_traffic": "1"}}
	plan := &Plan{Type: "period", Months: 1}

	out := svc.generateSurge(user, plan, []string{surgeTestLink(t)}, cfg, newSkipStats())
	if out == "" {
		t.Fatal("generateSurge 输出为空")
	}
	if !strings.Contains(out, "# 到期: ") || !strings.Contains(out, "# 当月: ") {
		t.Errorf("信息条目没有写成 # 注释行:\n%s", out)
	}
	idx := strings.Index(out, "[Proxy]\n")
	if idx < 0 {
		t.Fatal("缺 [Proxy] 段")
	}
	section := out[idx+len("[Proxy]\n"):]
	if end := strings.Index(section, "\n\n"); end >= 0 {
		section = section[:end]
	}
	for _, line := range strings.Split(section, "\n") {
		if strings.Contains(line, "到期: ") || strings.Contains(line, "当月: ") {
			t.Errorf("信息条目混进 [Proxy]（Surge 会当节点解析失败）: %q", line)
		}
		if line != "" && !strings.Contains(line, " = ") {
			t.Errorf("[Proxy] 出现非节点行: %q", line)
		}
	}
}

// TestSurgeNameWithCommaIsQuoted：含逗号的节点名必须按 Surge 手册引号包裹，否则会被拆成两个策略。
func TestSurgeNameWithCommaIsQuoted(t *testing.T) {
	if got := surgeName("香港 01, 高速"); got != `"香港 01, 高速"` {
		t.Fatalf("surgeName 含逗号应加引号，got %q", got)
	}

	svc := &Service{}
	user := &User{ID: 7, UUID: matrixUUID}
	cfg := &siteConfigReader{values: map[string]string{}}
	link := surgeTestLink(t)
	if h := strings.LastIndex(link, "#"); h >= 0 {
		link = link[:h] + "#" + urlencode("香港 01, 高速")
	}

	out := svc.generateSurge(user, nil, []string{link}, cfg, newSkipStats())
	if !strings.Contains(out, `"香港 01, 高速" = vless`) {
		t.Errorf("[Proxy] 含逗号节点名未用引号包裹:\n%s", out)
	}
	if !strings.Contains(out, `Proxy = select, "香港 01, 高速", DIRECT`) {
		t.Errorf("[Proxy Group] 含逗号节点名未用引号包裹:\n%s", out)
	}
}

// TestSurgeAllSkippedNoEmptyGroup：只剩信息条目、真实节点全被跳过时不能输出 `select, , DIRECT`。
func TestSurgeAllSkippedNoEmptyGroup(t *testing.T) {
	svc := &Service{}
	user := &User{ID: 7, UUID: matrixUUID}
	cfg := &siteConfigReader{values: map[string]string{"sub_show_expire": "1"}}

	var skippedLink string
	for _, c := range matrixCombos() {
		if strings.Contains(c.name, "+http") {
			skippedLink = matrixLinkOf(t, c)
			break
		}
	}
	if skippedLink == "" {
		t.Fatal("matrix 里没有 Surge 跳过的组合")
	}

	out := svc.generateSurge(user, nil, []string{skippedLink}, cfg, newSkipStats())
	if strings.Contains(out, "select, , DIRECT") {
		t.Errorf("没有真实节点时输出了空策略名:\n%s", out)
	}
	if out != "" {
		t.Errorf("没有真实节点时应不输出配置，got:\n%s", out)
	}
}
