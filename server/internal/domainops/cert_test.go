package domainops

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// leafFixture 现场生成自签证书的 PEM（CN=example.com，NotAfter=2027-01-11T04:51:49Z）。
// 不落盘、不入库：仓库禁止提交证书/私钥。
func leafFixture(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("生成私钥: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(20261205),
		Subject:      pkix.Name{CommonName: "example.com"},
		DNSNames:     []string{"example.com"},
		NotBefore:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2027, 1, 11, 4, 51, 49, 0, time.UTC),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("签发测试证书: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestCertStatusNone(t *testing.T) {
	env := Environment{Kind: KindStandard, CertDir: t.TempDir()}
	st := env.CertStatusFor("missing.example", time.Now())
	if st.Status != SSLNone {
		t.Errorf("Status = %q, want %q", st.Status, SSLNone)
	}
	if st.Err != nil {
		t.Errorf("无证书不应带 Err: %v", st.Err)
	}
}

func TestCertStatusOK(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "example.com.pem"), leafFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	env := Environment{Kind: KindStandard, CertDir: filepath.ToSlash(dir)}
	// 到期 2027-01-11，取 2026-12-05 评估（剩 >14 天）→ ok
	now := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	st := env.CertStatusFor("example.com", now)
	if st.Status != SSLOK {
		t.Errorf("Status = %q, want %q (err=%v)", st.Status, SSLOK, st.Err)
	}
	wantExp := time.Date(2027, 1, 11, 4, 51, 49, 0, time.UTC)
	if !st.ExpiresAt.Equal(wantExp) {
		t.Errorf("ExpiresAt = %v, want %v", st.ExpiresAt, wantExp)
	}
}

func TestCertStatusExpiring(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "example.com.pem"), leafFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	env := Environment{Kind: KindStandard, CertDir: filepath.ToSlash(dir)}
	// 距到期 2027-01-11 只剩 5 天 → expiring
	now := time.Date(2027, 1, 6, 12, 0, 0, 0, time.UTC)
	st := env.CertStatusFor("example.com", now)
	if st.Status != SSLExpiring {
		t.Errorf("Status = %q, want %q", st.Status, SSLExpiring)
	}
}

func TestCertStatusFailedOnGarbage(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bad.example.pem"), []byte("not a pem"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := Environment{Kind: KindStandard, CertDir: filepath.ToSlash(dir)}
	st := env.CertStatusFor("bad.example", time.Now())
	if st.Status != SSLFailed {
		t.Errorf("Status = %q, want %q", st.Status, SSLFailed)
	}
	if st.Err == nil {
		t.Errorf("解析失败应带 Err")
	}
}

func TestCertStatusBTPaths(t *testing.T) {
	dir := t.TempDir()
	leaf := leafFixture(t)
	if err := os.MkdirAll(filepath.Join(dir, "example.com"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "example.com", "fullchain.pem"), leaf, 0o644); err != nil {
		t.Fatal(err)
	}
	env := Environment{Kind: KindBT, CertDir: filepath.ToSlash(dir)}
	st := env.CertStatusFor("example.com", time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC))
	if st.Status != SSLOK {
		t.Fatalf("Status = %q, want %q (err=%v)", st.Status, SSLOK, st.Err)
	}
	if st.Path != filepath.ToSlash(filepath.Join(dir, "example.com", "fullchain.pem")) {
		t.Errorf("Path = %q", st.Path)
	}
}
