package web

import (
	"strings"
	"testing"
)

// testIndex 是一份最小可用的 index.html 片段，head 结构与本仓库 frontend/index.html 一致。
const testIndex = `<!doctype html>
<html lang="zh-CN">
  <head>
    <meta charset="UTF-8" />
    <title>ControlHub</title>
    <meta name="description" content="静态默认描述" />
    <meta name="keywords" content="静态,默认,关键词" />
    <meta property="og:title" content="ControlHub" />
    <meta property="og:description" content="静态默认描述" />
  </head>
  <body><div id="app"></div></body>
</html>`

// TestApplySiteMeta_ReplacesAll 验证四个位置全部被后台配置覆盖。
func TestApplySiteMeta_ReplacesAll(t *testing.T) {
	got := string(applySiteMeta([]byte(testIndex), SiteMeta{
		Title:       "青云加速 - 高速稳定",
		Description: "覆盖全球的加速服务",
		Keywords:    "加速,节点,稳定",
	}))

	cases := []struct{ name, want string }{
		{"title", "<title>青云加速 - 高速稳定</title>"},
		{"description", `<meta name="description" content="覆盖全球的加速服务" />`},
		{"keywords", `<meta name="keywords" content="加速,节点,稳定" />`},
		{"og:title", `<meta property="og:title" content="青云加速 - 高速稳定" />`},
		{"og:description", `<meta property="og:description" content="覆盖全球的加速服务" />`},
	}
	for _, c := range cases {
		if !strings.Contains(got, c.want) {
			t.Errorf("%s 未替换，期望包含 %q\n实际:\n%s", c.name, c.want, got)
		}
	}
	// 静态默认值必须全部消失，否则说明只换了一部分
	for _, stale := range []string{"静态默认描述", "静态,默认,关键词"} {
		if strings.Contains(got, stale) {
			t.Errorf("静态默认值 %q 仍存在:\n%s", stale, got)
		}
	}
}

// TestApplySiteMeta_EmptyFieldsKeepStatic 验证空字段不覆盖静态默认值。
func TestApplySiteMeta_EmptyFieldsKeepStatic(t *testing.T) {
	got := string(applySiteMeta([]byte(testIndex), SiteMeta{Title: "只有标题"}))

	if !strings.Contains(got, "<title>只有标题</title>") {
		t.Error("标题未替换")
	}
	for _, keep := range []string{"静态默认描述", "静态,默认,关键词"} {
		if !strings.Contains(got, keep) {
			t.Errorf("空字段不该清掉静态值 %q，实际:\n%s", keep, got)
		}
	}
}

// TestApplySiteMeta_AllEmptyReturnsOriginal 全空时原样返回（连字符串拷贝都省掉）。
func TestApplySiteMeta_AllEmptyReturnsOriginal(t *testing.T) {
	src := []byte(testIndex)
	got := applySiteMeta(src, SiteMeta{})
	if string(got) != testIndex {
		t.Errorf("全空时应当原样返回\n实际:\n%s", got)
	}
}

// TestApplySiteMeta_MissingTagsDoNotPanic 标签不存在时保持原样，不能崩（自定义构建的 dist）。
// keywords 是例外：静态 index.html 刻意不含它，缺了就插入（单独在下面覆盖）。
func TestApplySiteMeta_MissingTagsDoNotPanic(t *testing.T) {
	bare := []byte(`<!doctype html><html><head></head><body></body></html>`)
	got := string(applySiteMeta(bare, SiteMeta{Title: "标题", Description: "描述"}))
	if got != string(bare) {
		t.Errorf("没有对应标签时应当原样返回\n实际:\n%s", got)
	}
}

// TestApplySiteMeta_EscapesHTML 验证管理端填的内容被转义，不能注入标签。
func TestApplySiteMeta_EscapesHTML(t *testing.T) {
	got := string(applySiteMeta([]byte(testIndex), SiteMeta{
		Title:       `</title><script>alert(1)</script>`,
		Description: `描述" onclick="x`,
	}))

	if strings.Contains(got, "<script>alert(1)</script>") {
		t.Errorf("title 里的标签未被转义，存在 XSS:\n%s", got)
	}
	if !strings.Contains(got, "&lt;script&gt;") {
		t.Errorf("期望 title 被转义，实际:\n%s", got)
	}
	// Go 的 html.EscapeString 把双引号转成 &#34;（与 &quot; 等价，HTML 属性里都合法）
	if !strings.Contains(got, "&#34;") {
		t.Errorf("期望 description 的引号被转义，实际:\n%s", got)
	}
}

// TestApplySiteMeta_OnlyFirstMatch 只替换第一处（index.html 里同类标签本就只有一个）。
func TestApplySiteMeta_OnlyFirstMatch(t *testing.T) {
	two := []byte(`<html><head><title>a</title><title>b</title></head></html>`)
	got := string(applySiteMeta(two, SiteMeta{Title: "新"}))
	if !strings.Contains(got, "<title>新</title>") {
		t.Errorf("第一处未替换:\n%s", got)
	}
	if !strings.Contains(got, "<title>b</title>") {
		t.Errorf("第二处不该被改动:\n%s", got)
	}
}

// ── 管理端路径注入 ──

// TestInjectAdminPath_PublicPagesGetNothing 公开页面不得暴露后台路径。
// 自定义后台路径防的就是「抓首页就知道路径」，所以首页 / 用户端登录 / 落地页都不能带。
func TestInjectAdminPath_PublicPagesGetNothing(t *testing.T) {
	for _, p := range []string{"/", "/login", "/register", "/pricing", "/help/faq"} {
		got := string(injectAdminPath([]byte(testIndex), "example", p))
		if strings.Contains(got, "__ADMIN_PATH__") {
			t.Errorf("%s 不应注入后台路径，实际:\n%s", p, got)
		}
	}
}

// TestInjectAdminPath_AdminPathsGetScript 访问后台路径时注入，前端路由才能拼对前缀。
func TestInjectAdminPath_AdminPathsGetScript(t *testing.T) {
	for _, p := range []string{"/example", "/example/login", "/example/dashboard", "/example/users/12"} {
		got := string(injectAdminPath([]byte(testIndex), "example", p))
		if !strings.Contains(got, `<script>window.__ADMIN_PATH__="example";</script>`) {
			t.Errorf("%s 应当注入后台路径，实际:\n%s", p, got)
		}
	}
}

// TestInjectAdminPath_BoundaryNotConfused 前缀相似但不是后台路径的不能误判。
func TestInjectAdminPath_BoundaryNotConfused(t *testing.T) {
	for _, p := range []string{"/panelx", "/panelx/login", "/panels", "/ad" } {
		got := string(injectAdminPath([]byte(testIndex), "panel", p))
		if strings.Contains(got, "__ADMIN_PATH__") {
			t.Errorf("%s 不是 /panel 之下，不该注入，实际:\n%s", p, got)
		}
	}
}

// TestInjectAdminPath_EmptyPathNoOp adminPath 为空时保持原样。
func TestInjectAdminPath_EmptyPathNoOp(t *testing.T) {
	got := string(injectAdminPath([]byte(testIndex), "", "/dashboard"))
	if got != testIndex {
		t.Errorf("空路径不该改动 HTML，实际:\n%s", got)
	}
}

// TestApplySiteMeta_InsertsKeywordsWhenMissing 静态 index.html 不含 keywords 时，
// 后台填了要插入（而不是像替换那样找不到就放弃）。
func TestApplySiteMeta_InsertsKeywordsWhenMissing(t *testing.T) {
	noKw := []byte(`<html><head><title>ControlHub</title></head><body></body></html>`)
	got := string(applySiteMeta(noKw, SiteMeta{Keywords: "甲,乙"}))
	if !strings.Contains(got, `<meta name="keywords" content="甲,乙" />`) {
		t.Errorf("keywords 未插入，实际:\n%s", got)
	}
	if !strings.Contains(got, "</head>") {
		t.Errorf("插入时把 </head> 弄丢了:\n%s", got)
	}
}

// TestApplySiteMeta_NoKeywordsNoMeta 后台没填 keywords 时，HTML 里也不该凭空出现。
func TestApplySiteMeta_NoKeywordsNoMeta(t *testing.T) {
	noKw := []byte(`<html><head><title>ControlHub</title></head><body></body></html>`)
	got := string(applySiteMeta(noKw, SiteMeta{Title: "有标题"}))
	if strings.Contains(got, "keywords") {
		t.Errorf("后台没配 keywords 却出现了标签:\n%s", got)
	}
}
