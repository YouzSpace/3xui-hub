package httpx

// ALTCHA 校验的端到端测试：按 widget 的真实行为走一遍
// 「服务端发 challenge → 前端口算 PoW → 提交 payload → 服务端验签」。

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// solveALTCHA 模拟 widget：拿到 challenge 后从 0 开始试，找出能对上 challenge 的 number。
func solveALTCHA(t *testing.T, ch map[string]any) altchaPayload {
	t.Helper()
	algorithm, _ := ch["algorithm"].(string)
	salt, _ := ch["salt"].(string)
	signature, _ := ch["signature"].(string)
	want, _ := ch["challenge"].(string)
	maxNumber := int64(0)
	switch v := ch["maxNumber"].(type) {
	case int:
		maxNumber = int64(v)
	case int64:
		maxNumber = v
	}

	for n := int64(0); n <= maxNumber; n++ {
		got, err := altchaHash(algorithm, salt+fmt.Sprint(n))
		if err != nil {
			t.Fatalf("算 hash 失败: %v", err)
		}
		if got == want {
			return altchaPayload{
				Algorithm: algorithm,
				Challenge: want,
				Number:    n,
				Salt:      salt,
				Signature: signature,
			}
		}
	}
	t.Fatalf("在 %d 次内没解出 challenge", maxNumber)
	return altchaPayload{}
}

func encodePayload(t *testing.T, p altchaPayload) string {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func TestALTCHAChallengeSolveAndVerify(t *testing.T) {
	const key = "test-hmac-key-please-change"

	ch, err := NewALTCHAChallenge(key, "abc123?expires=9999999999", 4242, "SHA-256")
	if err != nil {
		t.Fatalf("生成 challenge 失败: %v", err)
	}

	// 服务端下发的 salt 必须已带 & 后缀（widget 直接拼 number）
	if salt := ch["salt"].(string); salt != "abc123?expires=9999999999&" {
		t.Fatalf("salt 格式不对: %q", salt)
	}

	payload := solveALTCHA(t, ch)
	verified, reason := VerifyALTCHA(encodePayload(t, payload), key)
	if !verified {
		t.Fatalf("正确的 payload 应该通过，实际被拒: %s", reason)
	}
}

func TestALTCHARejectsTampering(t *testing.T) {
	const key = "test-hmac-key-please-change"

	ch, err := NewALTCHAChallenge(key, "salt123", 777, "SHA-256")
	if err != nil {
		t.Fatalf("生成 challenge 失败: %v", err)
	}
	good := solveALTCHA(t, ch)

	cases := []struct {
		name string
		key  string
		pay  func() altchaPayload
	}{
		{"签名被改", key, func() altchaPayload { p := good; p.Signature = "deadbeef"; return p }},
		{"number 被改", key, func() altchaPayload { p := good; p.Number++; return p }},
		{"salt 被改", key, func() altchaPayload { p := good; p.Salt = "evil&"; return p }},
		{"换了别的 key", "another-key", func() altchaPayload { return good }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if ok, _ := VerifyALTCHA(encodePayload(t, tc.pay()), tc.key); ok {
				t.Fatal("篡改后的 payload 不该通过")
			}
		})
	}
}

func TestALTCHAHandlesJunk(t *testing.T) {
	cases := map[string]string{
		"空 payload":   "",
		"不是 base64":  "!!!not-base64!!!",
		"base64 非 JSON": base64.StdEncoding.EncodeToString([]byte("hello")),
		"缺字段":         base64.StdEncoding.EncodeToString([]byte(`{"algorithm":"SHA-256"}`)),
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			if ok, _ := VerifyALTCHA(payload, "k"); ok {
				t.Fatal("垃圾输入不该通过")
			}
		})
	}

	// 没配 key = 功能未启用，调用方本不该走到这里，兜底放行
	if ok, _ := VerifyALTCHA("whatever", ""); !ok {
		t.Fatal("没配 key 时应兜底放行")
	}
}

func TestALTCHAUnsupportedAlgorithm(t *testing.T) {
	payload := base64.StdEncoding.EncodeToString([]byte(
		`{"algorithm":"MD5","challenge":"a","number":1,"salt":"b&","signature":"c"}`))
	if ok, _ := VerifyALTCHA(payload, "k"); ok {
		t.Fatal("不支持的算法不该通过")
	}
}

func TestALTCHARejectsReplay(t *testing.T) {
	const key = "replay-test-key"
	now := time.Unix(1790000000, 0)

	ch, err := NewALTCHAChallenge(key, "replaysalt?expires=1790000600", 321, "SHA-256")
	if err != nil {
		t.Fatalf("生成 challenge 失败: %v", err)
	}
	payload := encodePayload(t, solveALTCHA(t, ch))

	// 第一次：通过
	if ok, reason := verifyALTCHAAt(payload, key, now); !ok {
		t.Fatalf("首次提交应该通过，实际被拒: %s", reason)
	}
	// 第二次：同一个 payload 必须被拒（否则算一次就能刷一万个注册）
	ok, reason := verifyALTCHAAt(payload, key, now)
	if ok {
		t.Fatal("重放同一个 payload 不该通过")
	}
	if reason != "altcha-replayed" {
		t.Fatalf("拒绝原因应该是 altcha-replayed，实际 %q", reason)
	}
}

func TestALTCHARejectsExpired(t *testing.T) {
	const key = "expire-test-key"
	issued := time.Unix(1790000000, 0)

	ch, err := NewALTCHAChallenge(key, "expsalt?expires=1790000600", 99, "SHA-256")
	if err != nil {
		t.Fatalf("生成 challenge 失败: %v", err)
	}
	payload := encodePayload(t, solveALTCHA(t, ch))

	// 到期前：通过
	if ok, reason := verifyALTCHAAt(payload, key, issued); !ok {
		t.Fatalf("未过期时应该通过，实际被拒: %s", reason)
	}
	// 到期后：拒绝
	ok, reason := verifyALTCHAAt(payload, key, time.Unix(1790000601, 0))
	if ok {
		t.Fatal("过期 payload 不该通过")
	}
	if reason != "altcha-expired" {
		t.Fatalf("拒绝原因应该是 altcha-expired，实际 %q", reason)
	}
}
