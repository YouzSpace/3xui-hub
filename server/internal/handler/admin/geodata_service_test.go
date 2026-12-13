package admin

// geodata 下载的 fail-closed 用例：响应体上限、可选 expected_sha256 校验。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func newTestGeoService(t *testing.T, body []byte) (*geodataServiceImpl, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	return &geodataServiceImpl{
		dir:     dir,
		httpCli: srv.Client(),
		now:     func() time.Time { return time.Unix(1700000000, 0).UTC() },
	}, srv
}

func TestGeodataUpdateRejectsOversizeBody(t *testing.T) {
	t.Setenv("GEODATA_MAX_BYTES", "1024")

	body := bytes.Repeat([]byte("x"), 4096)
	g, srv := newTestGeoService(t, body)

	target := g.filePath("geoip.dat")
	if err := os.WriteFile(target, []byte("old-content"), 0644); err != nil {
		t.Fatalf("prepare old file: %v", err)
	}

	res := g.updateOne(context.Background(), "geoip.dat", srv.URL)
	if res.Status != "failed" {
		t.Fatalf("status = %q, want failed (message=%q)", res.Status, res.Message)
	}
	if !strings.Contains(res.Message, "超过上限") {
		t.Fatalf("message = %q, want mention of 超过上限", res.Message)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if string(got) != "old-content" {
		t.Fatalf("old file overwritten: got %q", got)
	}
}

func TestGeodataUpdateRejectsSHA256Mismatch(t *testing.T) {
	body := bytes.Repeat([]byte("geo-payload-"), 10000) // ~120KB，超过下限
	g, srv := newTestGeoService(t, body)

	target := g.filePath("geoip.dat")
	if err := os.WriteFile(target, []byte("old-content"), 0644); err != nil {
		t.Fatalf("prepare old file: %v", err)
	}
	g.writeManifest(map[string]geoManifestEntry{
		"geoip.dat": {ExpectedSHA256: strings.Repeat("0", 64)},
	})

	res := g.updateOne(context.Background(), "geoip.dat", srv.URL)
	if res.Status != "failed" {
		t.Fatalf("status = %q, want failed (message=%q)", res.Status, res.Message)
	}
	if !strings.Contains(res.Message, "SHA-256 不匹配") {
		t.Fatalf("message = %q, want 不匹配", res.Message)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if string(got) != "old-content" {
		t.Fatalf("old file overwritten on hash mismatch: got %q", got)
	}
}

func TestGeodataUpdateAcceptsMatchingSHA256(t *testing.T) {
	body := bytes.Repeat([]byte("geo-payload-"), 10000)
	sum := sha256.Sum256(body)
	sha := hex.EncodeToString(sum[:])

	g, srv := newTestGeoService(t, body)
	// 用大写验证期望值归一化。
	g.writeManifest(map[string]geoManifestEntry{
		"geoip.dat": {ExpectedSHA256: strings.ToUpper(sha)},
	})

	res := g.updateOne(context.Background(), "geoip.dat", srv.URL)
	if res.Status != "updated" {
		t.Fatalf("status = %q, want updated (message=%q)", res.Status, res.Message)
	}
	if res.SHA256 != sha {
		t.Fatalf("result sha = %q, want %q", res.SHA256, sha)
	}
	got, err := os.ReadFile(g.filePath("geoip.dat"))
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("target content mismatch: got %d bytes, want %d", len(got), len(body))
	}
	entry := g.readManifest()["geoip.dat"]
	if entry.SHA256 != sha {
		t.Fatalf("manifest sha = %q, want %q", entry.SHA256, sha)
	}
	if entry.ExpectedSHA256 != strings.ToUpper(sha) {
		t.Fatalf("expected_sha256 not preserved: %q", entry.ExpectedSHA256)
	}
}

func TestGeoMaxBytesEnvParse(t *testing.T) {
	t.Setenv("GEODATA_MAX_BYTES", "2048")
	if got := geoMaxBytes(); got != 2048 {
		t.Fatalf("geoMaxBytes() = %d, want 2048", got)
	}
	t.Setenv("GEODATA_MAX_BYTES", "not-a-number")
	if got := geoMaxBytes(); got != geoDefaultMaxBytes {
		t.Fatalf("geoMaxBytes() fallback = %d, want %d", got, geoDefaultMaxBytes)
	}
}
