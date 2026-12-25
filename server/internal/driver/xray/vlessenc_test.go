package xray

import (
	"crypto/mlkem"
	"encoding/base64"
	"strings"
	"testing"

	"golang.org/x/crypto/curve25519"
)

var vlessEncTestIDs = []string{
	"x25519",
	"x25519_xorpub",
	"x25519_random",
	"mlkem768",
	"mlkem768_xorpub",
	"mlkem768_random",
}

// TestGenerateVlessEncAuthsFormat 锁定与 `xray vlessenc` 一致的六组 auth 形态：
// X25519 / ML-KEM-768 × native / xorpub / random，TTL 为服务端 600s、客户端 0rtt。
func TestGenerateVlessEncAuthsFormat(t *testing.T) {
	auths, err := GenerateVlessEncAuths()
	if err != nil {
		t.Fatalf("GenerateVlessEncAuths 出错: %v", err)
	}
	if len(auths) != len(vlessEncTestIDs) {
		t.Fatalf("应生成 %d 组 auth，实际 %d", len(vlessEncTestIDs), len(auths))
	}

	for i, wantID := range vlessEncTestIDs {
		auth := auths[i]
		if auth.ID != wantID {
			t.Fatalf("第 %d 组 id = %q，期望 %q", i, auth.ID, wantID)
		}
		if auth.Label == "" {
			t.Errorf("%s 缺少 label", wantID)
		}
		wantMode := "native"
		if strings.HasSuffix(wantID, "_xorpub") {
			wantMode = "xorpub"
		} else if strings.HasSuffix(wantID, "_random") {
			wantMode = "random"
		}

		decParts := strings.Split(auth.Decryption, ".")
		encParts := strings.Split(auth.Encryption, ".")
		if len(decParts) != 4 || len(encParts) != 4 {
			t.Fatalf("%s 密钥不是四段格式:\ndec=%s\nenc=%s", wantID, auth.Decryption, auth.Encryption)
		}
		if decParts[0] != vlessEncPrefix || encParts[0] != vlessEncPrefix {
			t.Fatalf("%s 前缀不符: dec=%q enc=%q", wantID, decParts[0], encParts[0])
		}
		if decParts[1] != wantMode || encParts[1] != wantMode {
			t.Fatalf("%s mode 不符: dec=%q enc=%q want=%q", wantID, decParts[1], encParts[1], wantMode)
		}
		if decParts[2] != "600s" || encParts[2] != "0rtt" {
			t.Fatalf("%s TTL 不符: dec=%q enc=%q", wantID, decParts[2], encParts[2])
		}

		decKey, err := base64.RawURLEncoding.DecodeString(decParts[3])
		if err != nil {
			t.Fatalf("%s decryption 不是 base64url: %v", wantID, err)
		}
		encKey, err := base64.RawURLEncoding.DecodeString(encParts[3])
		if err != nil {
			t.Fatalf("%s encryption 不是 base64url: %v", wantID, err)
		}
		if strings.HasPrefix(wantID, "x25519") {
			testX25519KeyPair(t, wantID, decKey, encKey)
		} else {
			testMLKEM768KeyPair(t, wantID, decKey, encKey)
		}
	}
}

func testX25519KeyPair(t *testing.T, id string, dec, enc []byte) {
	t.Helper()
	if len(dec) != 32 {
		t.Fatalf("%s X25519 私钥应为 32 字节，实际 %d", id, len(dec))
	}
	if len(enc) != 32 {
		t.Fatalf("%s X25519 公钥应为 32 字节，实际 %d", id, len(enc))
	}
	derived, err := curve25519.X25519(dec, curve25519.Basepoint)
	if err != nil {
		t.Fatalf("%s 推导公钥出错: %v", id, err)
	}
	if string(derived) != string(enc) {
		t.Fatalf("%s encryption 公钥与 decryption 私钥不匹配", id)
	}
}

func testMLKEM768KeyPair(t *testing.T, id string, seed, encKey []byte) {
	t.Helper()
	if len(seed) != mlkem.SeedSize {
		t.Fatalf("%s ML-KEM-768 种子应为 %d 字节，实际 %d", id, mlkem.SeedSize, len(seed))
	}
	if len(encKey) != 1184 {
		t.Fatalf("%s ML-KEM-768 公钥应为 1184 字节，实际 %d", id, len(encKey))
	}
	dk, err := mlkem.NewDecapsulationKey768(seed)
	if err != nil {
		t.Fatalf("%s 由种子构造解封装密钥出错: %v", id, err)
	}
	if string(dk.EncapsulationKey().Bytes()) != string(encKey) {
		t.Fatalf("%s encryption 公钥与 decryption 种子不匹配", id)
	}
}

// TestGenerateVlessEncAuthsModesShareKey 同族三种模式只改前缀，密钥材料相同。
func TestGenerateVlessEncAuthsModesShareKey(t *testing.T) {
	auths, err := GenerateVlessEncAuths()
	if err != nil {
		t.Fatalf("GenerateVlessEncAuths 出错: %v", err)
	}
	for _, base := range []int{0, 3} {
		decKey := strings.Split(auths[base].Decryption, ".")[3]
		encKey := strings.Split(auths[base].Encryption, ".")[3]
		for offset := 1; offset < 3; offset++ {
			auth := auths[base+offset]
			if got := strings.Split(auth.Decryption, ".")[3]; got != decKey {
				t.Errorf("%s decryption 密钥材料应与其他模式一致", auth.ID)
			}
			if got := strings.Split(auth.Encryption, ".")[3]; got != encKey {
				t.Errorf("%s encryption 密钥材料应与其他模式一致", auth.ID)
			}
		}
	}
}

// TestGenerateVlessEncAuthsRandom 两次生成应得到不同密钥。
func TestGenerateVlessEncAuthsRandom(t *testing.T) {
	a, err := GenerateVlessEncAuths()
	if err != nil {
		t.Fatalf("第一次生成出错: %v", err)
	}
	b, err := GenerateVlessEncAuths()
	if err != nil {
		t.Fatalf("第二次生成出错: %v", err)
	}
	if a[0].Decryption == b[0].Decryption || a[3].Decryption == b[3].Decryption {
		t.Fatal("两次生成的密钥不应相同")
	}
}
