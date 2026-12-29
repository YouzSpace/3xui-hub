package ss2022

import (
	"encoding/base64"
	"strings"
	"testing"
)

const (
	testMethod    = "2022-blake3-aes-256-gcm"
	testServerKey = "+/v7+/v7+/v7+/v7+/v7+/v7+/v7+/v7+/v7+/v7+/s="
	testClientKey = "+vr6+vr6+vr6+vr6+vr6+vr6+vr6+vr6+vr6+vr6+vo="
)

func TestUserInfoSIP022Unchanged(t *testing.T) {
	got := UserInfo(testMethod, testServerKey, testClientKey)
	want := escape(testMethod) + ":" + escape(testServerKey) + ":" + escape(testClientKey)
	if got != want {
		t.Fatalf("标准 SS-2022 userinfo = %q，期望 %q", got, want)
	}
	for _, escaped := range []string{"%2B", "%2F", "%3D"} {
		if !strings.Contains(got, escaped) {
			t.Errorf("标准 SS-2022 userinfo 应保留百分号编码 %s，实际 %q", escaped, got)
		}
	}
}

func TestUserInfoForShadowrocketBase64URL(t *testing.T) {
	cases := []struct {
		name      string
		method    string
		password  string
		clientPSK string
		wantPlain string
		legacy    bool
	}{
		{
			name:      "multi-user",
			method:    testMethod,
			password:  testServerKey,
			clientPSK: testClientKey,
			wantPlain: testMethod + ":" + testServerKey + ":" + testClientKey,
		},
		{
			name:      "single-credential-2022",
			method:    testMethod,
			password:  testServerKey,
			wantPlain: testMethod + ":" + testServerKey,
		},
		{
			name:      "legacy-aead-unchanged",
			method:    "aes-256-gcm",
			password:  "legacy+pass/word=",
			wantPlain: "aes-256-gcm:legacy+pass/word=",
			legacy:    true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := UserInfoForShadowrocket(c.method, c.password, c.clientPSK)
			if c.legacy {
				want := base64.StdEncoding.EncodeToString([]byte(c.wantPlain))
				if got != want {
					t.Fatalf("传统 AEAD userinfo = %q，期望 %q", got, want)
				}
				if got != UserInfo(c.method, c.password, c.clientPSK) {
					t.Fatalf("传统 AEAD 不应因 Shadowrocket 变体改变：%q vs %q", got, UserInfo(c.method, c.password, c.clientPSK))
				}
				return
			}

			want := base64.RawURLEncoding.EncodeToString([]byte(c.wantPlain))
			if got != want {
				t.Fatalf("Shadowrocket userinfo = %q，期望 %q", got, want)
			}
			if strings.ContainsAny(got, "%+/=") {
				t.Fatalf("Shadowrocket userinfo 不应含百分号编码或 base64 特殊字符：%q", got)
			}
			decoded, err := base64.RawURLEncoding.DecodeString(got)
			if err != nil {
				t.Fatalf("Shadowrocket userinfo 不是合法 RawURLEncoding：%v", err)
			}
			if string(decoded) != c.wantPlain {
				t.Fatalf("解码后 = %q，期望 %q", string(decoded), c.wantPlain)
			}
		})
	}
}
