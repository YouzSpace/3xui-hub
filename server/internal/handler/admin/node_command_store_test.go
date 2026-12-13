package admin

// CommandByID 读取 cert_issue 回执时解密（与 nodeapi.sealResult 对应）。

import (
	"database/sql"
	"strings"
	"testing"

	"controlhub-server/internal/crypto"
	"controlhub-server/internal/nodeapi"
)

func TestCommandResultDecryptsCertIssue(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	s := &nodeSQLStore{appKey: key}
	plain := `{"ok":true,"key_pem":"---PRIVATE KEY---"}`
	enc, err := crypto.EncryptString(plain, key)
	if err != nil {
		t.Fatalf("加密失败: %v", err)
	}
	got := s.commandResult(sql.NullString{String: nodeapi.EncryptedResultPrefix + enc, Valid: true})
	if got == nil || *got != plain {
		t.Fatalf("解密结果 = %v, 期望 %q", got, plain)
	}
}

func TestCommandResultKeepsPlaintextAndNull(t *testing.T) {
	s := &nodeSQLStore{appKey: []byte("0123456789abcdef0123456789abcdef")}
	if got := s.commandResult(sql.NullString{}); got != nil {
		t.Fatalf("NULL 应返回 nil，实际 %q", *got)
	}
	if got := s.commandResult(sql.NullString{String: `{"ok":true}`, Valid: true}); got == nil || *got != `{"ok":true}` {
		t.Fatalf("明文回执应原样返回，实际 %v", got)
	}
	// 前缀对但密钥不对：按原文返回，调用方会得到可读的解析失败，而不是空内容。
	bad := s.commandResult(sql.NullString{String: nodeapi.EncryptedResultPrefix + "not-a-ciphertext", Valid: true})
	if bad == nil || !strings.HasPrefix(*bad, nodeapi.EncryptedResultPrefix) {
		t.Fatalf("解密失败应返回原文，实际 %v", bad)
	}
}
