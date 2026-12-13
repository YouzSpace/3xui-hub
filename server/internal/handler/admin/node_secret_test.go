package admin

// 节点密钥/中转凭据的生成口径：长度、字符集、不可重复（crypto/rand），
// 以及 UUID v4 的版本位/变体位。

import (
	"regexp"
	"strings"
	"testing"
)

func TestRandomAlnumCredential(t *testing.T) {
	const alphabet = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	seen := map[string]bool{}
	for i := 0; i < 64; i++ {
		s := randomAlnum(32)
		if len(s) != 32 {
			t.Fatalf("长度 = %d，期望 32", len(s))
		}
		if strings.Trim(s, alphabet) != "" {
			t.Fatalf("出现字符集外字符: %q", s)
		}
		if seen[s] {
			t.Fatalf("32 位随机串重复: %q", s)
		}
		seen[s] = true
	}
}

func TestRandomUUIDV4Format(t *testing.T) {
	u := randomUUID()
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(u) {
		t.Fatalf("不是合法的 v4 UUID: %q", u)
	}
}
