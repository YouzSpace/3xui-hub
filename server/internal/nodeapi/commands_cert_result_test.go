package nodeapi

// cert_issue 回执里带节点证书私钥：落库前必须加密（M8）。
// 这个测试只覆盖加密/前缀/解密往返，不依赖 MySQL。

import (
	"strings"
	"testing"

	"controlhub-server/internal/crypto"
)

func TestSealCertIssueResultEncrypts(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	repo := &Repo{ResultKey: key}
	plain := `{"ok":true,"cert_pem":"---CERT---","key_pem":"---PRIVATE KEY---"}`

	sealed, err := repo.sealResult(ActionCertIssue, plain)
	if err != nil {
		t.Fatalf("加密失败: %v", err)
	}
	if !strings.HasPrefix(sealed, EncryptedResultPrefix) {
		t.Fatalf("密文缺前缀: %q", sealed)
	}
	if strings.Contains(sealed, "PRIVATE KEY") {
		t.Fatal("密文里不应出现私钥明文")
	}
	dec, err := crypto.DecryptString(strings.TrimPrefix(sealed, EncryptedResultPrefix), key)
	if err != nil {
		t.Fatalf("解密失败: %v", err)
	}
	if dec != plain {
		t.Fatalf("解密结果 = %q, 期望 %q", dec, plain)
	}
}

func TestSealCertIssueResultSkipsOtherActions(t *testing.T) {
	repo := &Repo{ResultKey: []byte("0123456789abcdef0123456789abcdef")}
	plain := `{"ok":true}`
	got, err := repo.sealResult(ActionClientList, plain)
	if err != nil || got != plain {
		t.Fatalf("非 cert_issue 回执不应变化: got=%q err=%v", got, err)
	}
}

func TestSealCertIssueResultWithoutKeyKeepsPlaintext(t *testing.T) {
	repo := &Repo{}
	got, err := repo.sealResult(ActionCertIssue, `{"ok":true}`)
	if err != nil || got != `{"ok":true}` {
		t.Fatalf("未注入 key 时保持明文: got=%q err=%v", got, err)
	}
}
