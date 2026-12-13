package admin

// 节点密钥/中转凭据的生成口径：长度、字符集、不可重复（crypto/rand），
// 以及 UUID v4 的版本位/变体位。

import (
	"regexp"
	"strings"
	"testing"
)

const credentialAlphabet = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"

// 节点密钥（randomAlnum(32)）与 trojan 中转密码（同样是 randomAlnum(32)）共用口径。
func TestRandomAlnumCredential(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 64; i++ {
		s, err := randomAlnum(32)
		if err != nil {
			t.Fatalf("randomAlnum(32) 失败: %v", err)
		}
		if len(s) != 32 {
			t.Fatalf("长度 = %d，期望 32", len(s))
		}
		if strings.Trim(s, credentialAlphabet) != "" {
			t.Fatalf("出现字符集外字符: %q", s)
		}
		if seen[s] {
			t.Fatalf("32 位随机串重复: %q", s)
		}
		seen[s] = true
	}
}

func TestRandomUUIDV4Format(t *testing.T) {
	v4 := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	seen := map[string]bool{}
	for i := 0; i < 64; i++ {
		u, err := randomUUID()
		if err != nil {
			t.Fatalf("randomUUID() 失败: %v", err)
		}
		if len(u) != 36 {
			t.Fatalf("UUID 长度 = %d，期望 36: %q", len(u), u)
		}
		// 同时校验 version=4 与 variant=10xx 两个位域。
		if !v4.MatchString(u) {
			t.Fatalf("不是合法的 v4 UUID: %q", u)
		}
		if seen[u] {
			t.Fatalf("UUID 重复: %q", u)
		}
		seen[u] = true
	}
}

// 订阅令牌（sub_ 后缀）同样必须是 32 位字母数字且不重复。
func TestRandomTokenCredential(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 64; i++ {
		s, err := randomToken(32)
		if err != nil {
			t.Fatalf("randomToken(32) 失败: %v", err)
		}
		if len(s) != 32 {
			t.Fatalf("长度 = %d，期望 32", len(s))
		}
		if strings.Trim(s, credentialAlphabet) != "" {
			t.Fatalf("出现字符集外字符: %q", s)
		}
		if seen[s] {
			t.Fatalf("32 位随机串重复: %q", s)
		}
		seen[s] = true
	}
}
