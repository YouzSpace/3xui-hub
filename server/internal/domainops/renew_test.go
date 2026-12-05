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

// writeLeaf 在 certDir 写一张 notAfter 指定的自签证书（标准环境 <域名>.pem）。
func writeLeaf(t *testing.T, certDir, domain string, notAfter time.Time) Environment {
	t.Helper()
	env := Environment{Kind: KindStandard, CertDir: filepath.ToSlash(certDir)}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: domain},
		DNSNames:     []string{domain},
		NotBefore:    notAfter.Add(-90 * 24 * time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	pemData := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	full, _ := env.CertFiles(domain)
	if err := os.MkdirAll(filepath.Dir(filepath.FromSlash(full)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.FromSlash(full), pemData, 0o644); err != nil {
		t.Fatal(err)
	}
	return env
}

func TestRenewDueWindow(t *testing.T) {
	now := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		notAfter  time.Time
		wantRenew bool
	}{
		// 20 天后到期：落在 21 天窗口内 → 续
		{"20 天到期续签", now.Add(20 * 24 * time.Hour), true},
		// 22 天后到期：窗口外 → 不续
		{"22 天到期不续", now.Add(22 * 24 * time.Hour), false},
		// 已过期 → 续
		{"已过期续签", now.Add(-24 * time.Hour), true},
		// 正好 21 天到期：判定为「已进入窗口」→ 续（边界包含）
		{"正好 21 天到期续签", now.Add(21 * 24 * time.Hour), true},
	}
	for _, c := range cases {
		dir := t.TempDir()
		env := writeLeaf(t, dir, "example.com", c.notAfter)
		st := env.CertStatusFor("example.com", now)
		if got := RenewDue(st, now, RenewBeforeDaysDefault); got != c.wantRenew {
			t.Errorf("%s: RenewDue = %v, want %v (status=%s notAfter=%s)",
				c.name, got, c.wantRenew, st.Status, st.ExpiresAt)
		}
	}
}

func TestRenewDueNoCert(t *testing.T) {
	env := Environment{Kind: KindStandard, CertDir: filepath.ToSlash(t.TempDir())}
	st := env.CertStatusFor("missing.example", time.Now())
	if !RenewDue(st, time.Now(), RenewBeforeDaysDefault) {
		t.Errorf("无证书应判定为需要签发")
	}
}

func TestRenewDueFailedCert(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bad.example.pem"), []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := Environment{Kind: KindStandard, CertDir: filepath.ToSlash(dir)}
	st := env.CertStatusFor("bad.example", time.Now())
	if !RenewDue(st, time.Now(), RenewBeforeDaysDefault) {
		t.Errorf("损坏证书应判定为需要重签")
	}
}
