package nodeapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// gostFile / gostPayload 顶替真实的 gost .tar.gz（18MB）：这里只关心字节与 sha256 对不对得上。
const gostFile = "gost_3.3.3_linux_amd64.tar.gz"

var gostPayload = []byte("fake-gost-tarball-payload")

// TestGostBinaryAsset 覆盖 /node-bin/gost-linux-<arch> 的分发（前置机隧道模式取 gost）：
//  1. manifest 登记了该 arch 且本地文件一致 → 200 + application/gzip + X-SHA256，正文原样；
//  2. manifest 没有该 arch → 404「gost asset missing: arm64」；
//  3. 本地文件被改（sha256 对不上）→ 500「checksum mismatch」，绝不把坏文件推给节点；
//  4. 新增的静态路由不吃掉同级的静态路由 /node-bin/manifest.json。
//
// 全程不联网：manifest 不带 url，ensureRemoteAsset 只剩「本地命中」一条路。
func TestGostBinaryAsset(t *testing.T) {
	gin.SetMode(gin.TestMode)

	sum := sha256.Sum256(gostPayload)
	sumHex := hex.EncodeToString(sum[:])

	// setup 造一个面板资产目录：manifest.json 只有 gost 段（default=3.3.3，只登记 amd64），
	// gost/<file> 预置与 manifest 的 sha256/size 一致的内容，并挂好资产路由。
	setup := func(t *testing.T) (string, *gin.Engine) {
		t.Helper()
		root := t.TempDir()
		writeGostManifest(t, root, []manifestAsset{{
			Arch:   "linux-64",
			File:   gostFile,
			SHA256: sumHex,
			Size:   int64(len(gostPayload)),
		}})
		dir := filepath.Join(root, "gost")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("建 gost 缓存目录失败: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, gostFile), gostPayload, 0o644); err != nil {
			t.Fatalf("预置 gost 文件失败: %v", err)
		}
		r := gin.New()
		NewAssetHandler(root, "").RegisterRoutes(r)
		return root, r
	}

	get := func(r *gin.Engine, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	t.Run("amd64 下发并带 sha256 头", func(t *testing.T) {
		_, r := setup(t)

		w := get(r, "/node-bin/gost-linux-amd64")
		if w.Code != http.StatusOK {
			t.Fatalf("状态码 = %d，期望 200，body=%s", w.Code, w.Body.String())
		}
		if ct := w.Header().Get("Content-Type"); ct != "application/gzip" {
			t.Fatalf("Content-Type = %q，期望 application/gzip", ct)
		}
		if got := w.Header().Get("X-SHA256"); got != sumHex {
			t.Fatalf("X-SHA256 = %q，期望 %q", got, sumHex)
		}
		if got := w.Body.Bytes(); !bytes.Equal(got, gostPayload) {
			t.Fatalf("响应体 = %q，期望 %q", got, gostPayload)
		}
	})

	t.Run("manifest 无该 arch 时 404", func(t *testing.T) {
		_, r := setup(t)

		w := get(r, "/node-bin/gost-linux-arm64")
		if w.Code != http.StatusNotFound {
			t.Fatalf("状态码 = %d，期望 404，body=%s", w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "gost asset missing: arm64") {
			t.Fatalf("响应未提示缺该 arch: %s", w.Body.String())
		}
	})

	t.Run("本地文件被篡改时拒发", func(t *testing.T) {
		root, r := setup(t)

		local := filepath.Join(root, "gost", gostFile)
		if err := os.WriteFile(local, []byte("tampered-gost-tarball"), 0o644); err != nil {
			t.Fatalf("篡改本地文件失败: %v", err)
		}

		w := get(r, "/node-bin/gost-linux-amd64")
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("状态码 = %d，期望 500，body=%s", w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "checksum mismatch") {
			t.Fatalf("响应未提示校验失败: %s", w.Body.String())
		}
	})

	t.Run("不影响 manifest.json 静态路由", func(t *testing.T) {
		_, r := setup(t)

		w := get(r, "/node-bin/manifest.json")
		if w.Code != http.StatusOK {
			t.Fatalf("状态码 = %d，期望 200，body=%s", w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), `"gost"`) {
			t.Fatalf("manifest.json 响应不是本测试写的那份: %s", w.Body.String())
		}
	})
}

// TestRepoManifestGostSection 确认仓库里真实的 assets/manifest.json 与路由的 arch 映射对得上
// （amd64 → linux-64、arm64 → linux-arm64）：route 通配写错或 manifest 换了 arch 键都会在这里炸，
// 而不是等到前置机装 gost 时 404。
func TestRepoManifestGostSection(t *testing.T) {
	_, sections := loadRepoManifest(t)

	for short, manifestArch := range gostArchMap {
		if asset := findGostAsset(sections, manifestArch); asset == nil {
			t.Fatalf("真实 manifest 的 gost 段缺 arch=%s（路由 %s）", manifestArch, short)
		} else if asset.File == "" || asset.SHA256 == "" {
			t.Fatalf("真实 manifest 的 gost/%s 条目缺 file/sha256: %+v", manifestArch, *asset)
		}
	}
}

// writeGostManifest 写一份只含 gost 段的 manifest.json（结构与仓库 assets/manifest.json 的 gost 段一致：
// default 指定版本，versions.<version>.assets 里按 arch 列资产）。
func writeGostManifest(t *testing.T, root string, assets []manifestAsset) {
	t.Helper()
	m := map[string]any{
		"gost": map[string]any{
			"default": "3.3.3",
			"versions": map[string]any{
				"3.3.3": map[string]any{"assets": assets},
			},
		},
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatalf("序列化 manifest 失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "manifest.json"), raw, 0o644); err != nil {
		t.Fatalf("写 manifest 失败: %v", err)
	}
}
