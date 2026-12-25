package domainops

import (
	"bytes"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var fixedTime = time.Date(2026, 12, 4, 19, 20, 27, 0, time.UTC)

// goldenPath 返回金样本路径。
//
// 样本随仓库提供（testdata/domains.golden.conf，域名已白标为 example.com），
// 不再依赖仓库外的临时文件 —— 否则 clone 下来的人跑测试只会 skip，等于没测。
// 需要拿真实机器的产物重新对拍时，用 DOMAINOPS_GOLDEN 指过去（记得同样白标）。
func goldenPath(t *testing.T) string {
	t.Helper()
	candidates := []string{
		filepath.Join("testdata", "domains.golden.conf"),
	}
	if p := os.Getenv("DOMAINOPS_GOLDEN"); p != "" {
		candidates = append([]string{p}, candidates...)
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			abs, _ := filepath.Abs(p)
			return abs
		}
	}
	t.Skipf("金样本不存在（尝试过 %v）；可用 DOMAINOPS_GOLDEN 指定", candidates)
	return ""
}

// dropHeader 去掉前 n 行（含行尾换行），保留其余全部字节。
func dropHeader(t *testing.T, data []byte, n int) []byte {
	t.Helper()
	for i := 0; i < n; i++ {
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			t.Fatalf("样本不足 %d 行", n)
		}
		data = data[idx+1:]
	}
	return data
}

// TestRenderGolden 对拍金样本：忽略 header 3 行，正文逐字节相等。
//
// 样本是旧助手在测试机上的产物（该机 PANEL_PORT=8080），本包有两处有意修正（见包注释），
// 因此先对「期望值」做同义替换再比较：$proxy_add_x_forwarded_for → $remote_addr。
// 端口方面样本本就是 8080，与下面输入一致，无需替换；除此之外必须逐字节相等。
func TestRenderGolden(t *testing.T) {
	golden := goldenPath(t)
	raw, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("读金样本: %v", err)
	}
	want := dropHeader(t, raw, 3)
	want = bytes.ReplaceAll(want, []byte("$proxy_add_x_forwarded_for"), []byte("$remote_addr"))

	r := Renderer{Config: Config{
		Env:         Environment{Kind: KindStandard, ConfDir: "/etc/nginx/conf.d", CertDir: "/etc/nginx/ssl"},
		WebRoot:     DefaultWebRoot,
		BackendPort: 8080,
	}}
	content, skipped := r.RenderNginx([]string{"example.com"}, fixedTime)
	if len(skipped) != 0 {
		t.Fatalf("不应有跳过项，got %v", skipped)
	}
	got := dropHeader(t, content, 3)

	if !bytes.Equal(got, want) {
		t.Fatalf("正文与金样本不一致\n--- got (%d bytes) ---\n%s\n--- want (%d bytes) ---\n%s",
			len(got), got, len(want), want)
	}
}

// TestRenderUsesPanelPort 确认反代端口跟 PANEL_PORT 走，且 XFF 用覆盖语义。
func TestRenderUsesPanelPort(t *testing.T) {
	r := Renderer{Config: Config{
		Env:         Environment{Kind: KindStandard, ConfDir: "/etc/nginx/conf.d", CertDir: "/etc/nginx/ssl"},
		WebRoot:     DefaultWebRoot,
		BackendPort: 18080,
	}}
	content, _ := r.RenderNginx([]string{"example.com"}, fixedTime)
	s := string(content)
	if !strings.Contains(s, "proxy_pass http://127.0.0.1:18080;") {
		t.Errorf("未使用 PANEL_PORT=18080 反代")
	}
	if strings.Contains(s, ":8080") {
		t.Errorf("仍出现写死的 8080")
	}
	if strings.Contains(s, "proxy_add_x_forwarded_for") {
		t.Errorf("仍使用 $proxy_add_x_forwarded_for")
	}
	if !strings.Contains(s, "proxy_set_header X-Forwarded-For $remote_addr;") {
		t.Errorf("缺少 $remote_addr 覆盖语义")
	}
}

// TestRenderBTUsesBTpaths 宝塔环境证书路径为按域名分目录。
func TestRenderBTUsesBTpaths(t *testing.T) {
	r := Renderer{Config: Config{
		Env:         Environment{Kind: KindBT, ConfDir: "/www/server/panel/vhost/nginx", CertDir: "/www/server/panel/vhost/cert"},
		WebRoot:     DefaultWebRoot,
		BackendPort: DefaultPanelPort,
	}}
	content, _ := r.RenderNginx([]string{"example.com"}, fixedTime)
	s := string(content)
	want := []string{
		"ssl_certificate     /www/server/panel/vhost/cert/example.com/fullchain.pem;",
		"ssl_certificate_key /www/server/panel/vhost/cert/example.com/privkey.pem;",
		"# env: bt",
	}
	for _, w := range want {
		if !strings.Contains(s, w) {
			t.Errorf("缺少 %q", w)
		}
	}
}

// TestRenderScanBlockBeforeAPIRegion 确认扫描拦截块位于 API 正则之前，且覆盖高频伪路径。
func TestRenderScanBlockBeforeAPIRegion(t *testing.T) {
	r := Renderer{Config: Config{
		Env:         Environment{Kind: KindStandard, ConfDir: "/etc/nginx/conf.d", CertDir: "/etc/nginx/ssl"},
		WebRoot:     DefaultWebRoot,
		BackendPort: DefaultPanelPort,
	}}
	content, _ := r.RenderNginx([]string{"example.com"}, fixedTime)
	s := string(content)
	scanIdx := strings.Index(s, `location ~* (\.env|\.git|wp-|config\.(json|js)`)
	apiIdx := strings.Index(s, `location ~ ^/(api|admin-api)`)
	if scanIdx < 0 {
		t.Fatalf("缺少扫描拦截 location:\n%s", s)
	}
	if apiIdx < 0 {
		t.Fatalf("缺少 API location:\n%s", s)
	}
	if scanIdx > apiIdx {
		t.Errorf("扫描拦截 location 必须在 API 正则之前（scan=%d api=%d）", scanIdx, apiIdx)
	}
	for _, want := range []string{`\.env`, `\.git`, `wp-`, `config\.(json|js)`, `phpmyadmin`, `\.bak$`, `\.sql$`, `\.old$`, `^/(env\.js|api|api/v1/guest/comm/config)$`} {
		if !strings.Contains(s[scanIdx:apiIdx], want) {
			t.Errorf("扫描拦截 location 缺少特征 %q", want)
		}
	}
}

// TestRenderSkipsConflictAndInvalid 被其它 conf 占用的域名、非法域名都跳过。
func TestRenderSkipsConflictAndInvalid(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "other.conf")
	if err := os.WriteFile(other, []byte("server {\n  server_name example.com, Other.example;\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	in := RenderInput{
		Domains:     []string{"example.com", "free.example", "INVALID..x"},
		Conflicts:   ConfConflicts(filepath.ToSlash(dir), OwnConfName),
		Env:         Environment{Kind: KindStandard, ConfDir: filepath.ToSlash(dir), CertDir: "/etc/nginx/ssl"},
		WebRoot:     DefaultWebRoot,
		BackendPort: 8080,
		GeneratedAt: fixedTime,
	}
	content, skipped := Render(in)
	s := string(content)
	if path, ok := skipped["example.com"]; !ok || path != filepath.ToSlash(other) {
		t.Errorf("example.com 应被 %s 占用跳过，got skipped=%v", other, skipped)
	}
	if !strings.Contains(s, "server_name free.example;") {
		t.Errorf("free.example 应被渲染")
	}
	if strings.Contains(s, "server_name example.com;") {
		t.Errorf("example.com 不应被渲染")
	}
	if strings.Contains(s, "INVALID") {
		t.Errorf("非法域名不应出现在 conf 中")
	}
}

// TestConflictsIgnoresOwnConfAndUnderscore 确认跳过自有文件、`_` 与大小写归一。
func TestConflictsIgnoresOwnConfAndUnderscore(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(OwnConfName, "server { server_name own.example; }\n")
	write("site.conf", "server {\n    server_name _;\n}\nserver {\n    server_name Mixed.Example ;\n}\n")
	write("notconf.txt", "server_name ignored.example;\n")

	got := ConfConflicts(filepath.ToSlash(dir), OwnConfName)
	if _, ok := got["own.example"]; ok {
		t.Errorf("自有 conf 不应算冲突")
	}
	if _, ok := got["_"]; ok {
		t.Errorf("`_` 不应算冲突")
	}
	if _, ok := got["ignored.example"]; ok {
		t.Errorf("非 .conf 文件不应扫描")
	}
	if p, ok := got["mixed.example"]; !ok || path.Base(p) != "site.conf" {
		t.Errorf("mixed.example 应由 site.conf 提供，got %v", got)
	}
}

// TestRenderEmptyDomainsOnlyHeader 无域名时只有 header。
func TestRenderEmptyDomainsOnlyHeader(t *testing.T) {
	content, skipped := Render(RenderInput{
		Env:         Environment{Kind: KindStandard},
		WebRoot:     DefaultWebRoot,
		BackendPort: 8080,
		GeneratedAt: fixedTime,
	})
	want := "# Generated by ControlHub — DO NOT EDIT（表驱动整份重建）\n" +
		"# generated_at: 2026-12-04T19:20:27Z\n" +
		"# env: standard\n\n"
	if string(content) != want {
		t.Errorf("got %q want %q", content, want)
	}
	if len(skipped) != 0 {
		t.Errorf("skipped = %v", skipped)
	}
}
