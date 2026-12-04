package domainops

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testRenderer(t *testing.T) Renderer {
	t.Helper()
	dir := t.TempDir()
	return Renderer{Config: Config{
		Env:         Environment{Kind: KindStandard, ConfDir: dir, CertDir: "/etc/nginx/ssl"},
		WebRoot:     DefaultWebRoot,
		BackendPort: 8080,
	}}
}

// TestApplyWritesTarget 校验通过时落盘目标文件、内容与渲染一致、无残留临时文件。
func TestApplyWritesTarget(t *testing.T) {
	r := testRenderer(t)
	target := r.Config.OwnConfPath()

	res, err := r.Apply([]string{"example.com"}, fixedTime, func(string) error { return nil })
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if res.Path != target {
		t.Errorf("Path = %q, want %q", res.Path, target)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("目标应已写入: %v", err)
	}
	want, _ := r.RenderNginx([]string{"example.com"}, fixedTime)
	if string(got) != string(want) {
		t.Errorf("落盘内容与渲染不一致")
	}
	assertNoTemp(t, r.Config.Env.ConfDir)
}

// TestApplyKeepsTargetWhenTestFails 校验失败时绝不替换原文件，且清理临时文件。
func TestApplyKeepsTargetWhenTestFails(t *testing.T) {
	r := testRenderer(t)
	target := r.Config.OwnConfPath()
	original := []byte("ORIGINAL CONFIG\n")
	if err := os.WriteFile(target, original, 0o644); err != nil {
		t.Fatal(err)
	}

	boom := errors.New("nginx: configuration file test failed")
	_, err := r.Apply([]string{"example.com"}, fixedTime, func(string) error { return boom })
	if err == nil {
		t.Fatal("test 失败时 Apply 应返回错误")
	}
	if !errors.Is(err, boom) {
		t.Errorf("错误应包装原始错误链，got %v", err)
	}
	got, readErr := os.ReadFile(target)
	if readErr != nil {
		t.Fatalf("原文件应保留: %v", readErr)
	}
	if string(got) != string(original) {
		t.Errorf("test 失败却替换了目标: %q", got)
	}
	assertNoTemp(t, r.Config.Env.ConfDir)
}

// TestApplyReportsSkipped 被其它 conf 占用的域名进入 Skipped，且不出现在目标文件。
func TestApplyReportsSkipped(t *testing.T) {
	r := testRenderer(t)
	other := filepath.Join(r.Config.Env.ConfDir, "other.conf")
	if err := os.WriteFile(other, []byte("server { server_name example.com; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := r.Apply([]string{"example.com", "free.example"}, fixedTime, func(string) error { return nil })
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(res.Skipped) != 1 || res.Skipped[0] != "example.com" {
		t.Errorf("Skipped = %v, want [example.com]", res.Skipped)
	}
	got, _ := os.ReadFile(res.Path)
	if strings.Contains(string(got), "server_name example.com;") {
		t.Errorf("被占用域名不应写入")
	}
	if !strings.Contains(string(got), "server_name free.example;") {
		t.Errorf("free.example 应写入")
	}
}

func assertNoTemp(t *testing.T, dir string) {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(dir, "."+OwnConfName+".tmp-*.conf"))
	if len(matches) != 0 {
		t.Errorf("残留临时文件: %v", matches)
	}
}
