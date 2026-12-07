package admin

// Manifest() 的路径来源用例。
//
// 部署目录变了（进程工作目录不再是 server/）之后，写死的 ../assets 会落空，
// 「升级 agent」就会报「面板 manifest 里没有该架构的 agent 资产」。
// 所以 NODE_ASSET_ROOT 必须优先，且与 AssetHandler 用同一个变量。

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// writeManifest 在 dir 下写一个最小可用的 manifest.json。
func writeManifest(t *testing.T, dir, version, arch, file, sha string) {
	t.Helper()
	body := `{"agent":{"version":"` + version + `","assets":[{` +
		`"arch":"` + arch + `","file":"` + file + `","sha256":"` + sha + `"}]}}`
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(body), 0o644); err != nil {
		t.Fatalf("写测试 manifest 失败: %v", err)
	}
}

// TestManifestReadsNodeAssetRoot NODE_ASSET_ROOT 指向临时目录时必须读那里的文件。
func TestManifestReadsNodeAssetRoot(t *testing.T) {
	root := t.TempDir()
	writeManifest(t, root, "9.9.9", "linux-64", "controlhub-agent-linux-64", "deadbeef")
	t.Setenv("NODE_ASSET_ROOT", root)

	ops := NewRealNodeOps(NodeConfig{}, nil, nil)
	got, err := ops.Manifest(context.Background())
	if err != nil {
		t.Fatalf("Manifest 返回错误: %v", err)
	}
	if got == nil {
		t.Fatalf("设置了 NODE_ASSET_ROOT=%s 且 manifest.json 存在，Manifest 仍返回 nil", root)
	}
	if got.Version != "9.9.9" {
		t.Fatalf("manifest 版本 = %q，期望 9.9.9", got.Version)
	}
	if len(got.Assets) != 1 || got.Assets[0].Arch != "linux-64" ||
		got.Assets[0].File != "controlhub-agent-linux-64" || got.Assets[0].SHA256 != "deadbeef" {
		t.Fatalf("manifest 资产解析不对: %+v", got.Assets)
	}
}

// TestManifestNodeAssetRootWins 环境变量与旧相对路径同时存在时，必须用环境变量那份：
// 否则会把另一个 manifest 的 version/sha256 下发出去，节点侧 sha 校验必失败。
func TestManifestNodeAssetRootWins(t *testing.T) {
	base := t.TempDir()
	workDir := filepath.Join(base, "server")
	legacyDir := filepath.Join(base, "assets")
	for _, d := range []string{workDir, legacyDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("建目录 %s 失败: %v", d, err)
		}
	}
	// 旧相对路径 ../assets/manifest.json（相对工作目录 server/）。
	writeManifest(t, legacyDir, "1.0.0", "linux-64", "legacy-agent", "legacy-sha")
	// 环境变量指向的新目录。
	envDir := filepath.Join(base, "deploy-assets")
	if err := os.MkdirAll(envDir, 0o755); err != nil {
		t.Fatalf("建目录 %s 失败: %v", envDir, err)
	}
	writeManifest(t, envDir, "2.0.0", "linux-64", "new-agent", "new-sha")

	t.Chdir(workDir)
	t.Setenv("NODE_ASSET_ROOT", envDir)

	ops := NewRealNodeOps(NodeConfig{}, nil, nil)
	got, err := ops.Manifest(context.Background())
	if err != nil {
		t.Fatalf("Manifest 返回错误: %v", err)
	}
	if got == nil || got.Version != "2.0.0" {
		t.Fatalf("Manifest = %+v，期望读 NODE_ASSET_ROOT 的 2.0.0", got)
	}
}

// TestManifestNodeAssetRootNoFallback 环境变量设了但那里没有 manifest 时返回 nil，
// 不能静默回退到旧相对路径（回退等于下发另一份 manifest）。
func TestManifestNodeAssetRootNoFallback(t *testing.T) {
	base := t.TempDir()
	workDir := filepath.Join(base, "server")
	legacyDir := filepath.Join(base, "assets")
	for _, d := range []string{workDir, legacyDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("建目录 %s 失败: %v", d, err)
		}
	}
	writeManifest(t, legacyDir, "1.0.0", "linux-64", "legacy-agent", "legacy-sha")

	emptyDir := filepath.Join(base, "empty-assets")
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		t.Fatalf("建目录 %s 失败: %v", emptyDir, err)
	}

	t.Chdir(workDir)
	t.Setenv("NODE_ASSET_ROOT", emptyDir)

	ops := NewRealNodeOps(NodeConfig{}, nil, nil)
	got, err := ops.Manifest(context.Background())
	if err != nil {
		t.Fatalf("Manifest 返回错误: %v", err)
	}
	if got != nil {
		t.Fatalf("NODE_ASSET_ROOT 下没有 manifest.json 时应返回 nil，实际读到 %+v", got)
	}
}

// TestManifestFallsBackToRelativePaths 未设置 NODE_ASSET_ROOT 时保持旧部署行为：
// 按历史顺序读 ../assets/manifest.json。
func TestManifestFallsBackToRelativePaths(t *testing.T) {
	base := t.TempDir()
	workDir := filepath.Join(base, "server")
	legacyDir := filepath.Join(base, "assets")
	for _, d := range []string{workDir, legacyDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("建目录 %s 失败: %v", d, err)
		}
	}
	writeManifest(t, legacyDir, "1.0.0", "linux-64", "legacy-agent", "legacy-sha")

	t.Chdir(workDir)
	t.Setenv("NODE_ASSET_ROOT", "")

	ops := NewRealNodeOps(NodeConfig{}, nil, nil)
	got, err := ops.Manifest(context.Background())
	if err != nil {
		t.Fatalf("Manifest 返回错误: %v", err)
	}
	if got == nil || got.Version != "1.0.0" {
		t.Fatalf("未设置 NODE_ASSET_ROOT 时应回退 ../assets，实际 %+v", got)
	}
}
