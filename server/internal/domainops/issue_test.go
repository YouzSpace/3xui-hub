package domainops

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
)

// TestLoadOrCreateAccountKeyPersists 校验账户密钥只生成一次并持久化（0600），再次读取复用同一把。
func TestLoadOrCreateAccountKeyPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lego-account.key")

	key1, err := loadOrCreateAccountKey(path)
	if err != nil {
		t.Fatalf("首次生成: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("账户密钥未落盘: %v", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "EC PRIVATE KEY" {
		t.Fatalf("落盘内容不是 EC 私钥 PEM")
	}

	key2, err := loadOrCreateAccountKey(path)
	if err != nil {
		t.Fatalf("二次读取: %v", err)
	}
	k1, _ := key1.(*ecdsa.PrivateKey)
	k2, _ := key2.(*ecdsa.PrivateKey)
	if k1 == nil || k2 == nil || !k1.Equal(k2) {
		t.Errorf("二次读取应复用同一把账户密钥")
	}

	if os.PathSeparator != '\\' { // Windows 上权限位不适用
		st, _ := os.Stat(path)
		if perm := st.Mode().Perm(); perm != 0o600 {
			t.Errorf("账户密钥权限 = %o, want 600", perm)
		}
	}
}

func TestNewIssuerReadsEnv(t *testing.T) {
	t.Setenv("LEGO_ACCOUNT_KEY", "/tmp/account.key")
	t.Setenv("ACME_EMAIL", "ops@example.com")
	t.Setenv("PANEL_ACME_STAGING", "1")

	cfg := Config{Env: Environment{Kind: KindStandard}, WebRoot: "/var/www/acme", BackendPort: 8080}
	iss := NewIssuer(cfg)
	if iss.AccountKey != "/tmp/account.key" {
		t.Errorf("AccountKey = %q", iss.AccountKey)
	}
	if iss.Email != "ops@example.com" {
		t.Errorf("Email = %q", iss.Email)
	}
	if iss.CA != "staging" {
		t.Errorf("CA = %q, want staging", iss.CA)
	}
	if iss.WebRoot != "/var/www/acme" {
		t.Errorf("WebRoot = %q", iss.WebRoot)
	}
}

func TestNewIssuerDefaultsProduction(t *testing.T) {
	t.Setenv("LEGO_ACCOUNT_KEY", "")
	t.Setenv("ACME_EMAIL", "")
	t.Setenv("PANEL_ACME_STAGING", "")
	iss := NewIssuer(Config{Env: Environment{Kind: KindStandard}, WebRoot: "/var/www/acme"})
	if iss.CA != "" {
		t.Errorf("默认应为正式环境（CA 空），got %q", iss.CA)
	}
	if iss.AccountKey != DefaultAccountKeyPath {
		t.Errorf("AccountKey 默认 = %q, want %q", iss.AccountKey, DefaultAccountKeyPath)
	}
}

// TestLegoDirectoryMapping 确认 staging 才走测试环境。
func TestLegoDirectoryMapping(t *testing.T) {
	if legoDirectory("staging") == legoDirectory("") {
		t.Errorf("staging 与正式环境应指向不同 CA 目录")
	}
	if legoDirectory("STAGING ") != legoDirectory("staging") {
		t.Errorf("staging 判定应大小写/空白不敏感")
	}
}

// sanity：确保生成/解析账户密钥用到的曲线一致。
func TestAccountKeyCurve(t *testing.T) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x509.ParseECPrivateKey(der); err != nil {
		t.Errorf("P-256 私钥应可被 x509.ParseECPrivateKey 解析: %v", err)
	}
}
