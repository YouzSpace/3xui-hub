package admin

import (
	"strings"
	"testing"

	"controlhub-server/internal/driver/xray"
)

// 回显取值：有值保留，缺省 / 空白 / none 一律按内核默认 none 返回。
func TestVlessEncryptionPresent(t *testing.T) {
	dec := "mlkem768x25519plus.native.600s.dec"
	enc := "mlkem768x25519plus.native.0rtt.enc"
	gotDec, gotEnc := vlessEncryptionPresent(jo("decryption", dec, "encryption", enc))
	if gotDec != dec || gotEnc != enc {
		t.Fatalf("回显值不符: dec=%q enc=%q", gotDec, gotEnc)
	}
	gotDec, gotEnc = vlessEncryptionPresent(jo())
	if gotDec != "none" || gotEnc != "none" {
		t.Fatalf("缺省应返回 none/none: dec=%q enc=%q", gotDec, gotEnc)
	}
	gotDec, gotEnc = vlessEncryptionPresent(jo("decryption", "  ", "encryption", "none"))
	if gotDec != "none" || gotEnc != "none" {
		t.Fatalf("空白与 none 应归一成 none: dec=%q enc=%q", gotDec, gotEnc)
	}
}

func TestVlessEncAuthsPayloadEncodesAllFields(t *testing.T) {
	auths, err := xray.GenerateVlessEncAuths()
	if err != nil {
		t.Fatalf("生成密钥失败: %v", err)
	}

	body := string(phpEncode(vlessEncAuthsPayload(auths)))
	if strings.Contains(body, `"auths":null`) {
		t.Fatalf("auths 不应被编码为 null: %s", body)
	}
	if got := strings.Count(body, `"decryption":`); got != 6 {
		t.Fatalf("decryption 数量=%d, want 6 body=%s", got, body)
	}
	if got := strings.Count(body, `"encryption":`); got != 6 {
		t.Fatalf("encryption 数量=%d, want 6 body=%s", got, body)
	}
	for _, want := range []string{
		`"id":"x25519"`,
		`"id":"x25519_xorpub"`,
		`"id":"x25519_random"`,
		`"id":"mlkem768"`,
		`"id":"mlkem768_xorpub"`,
		`"id":"mlkem768_random"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("响应缺少 %s: %s", want, body)
		}
	}
}
