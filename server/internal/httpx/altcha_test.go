package httpx

// ALTCHA v2（PBKDF2）端到端测试：按 widget 的真实行为走一遍
// 「服务端发 challenge → 前端口算 PoW → 提交 payload → 服务端校验」。

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	altcha "github.com/altcha-org/altcha-lib-go/v2"
)

// decodeChallenge 把 NewALTCHAChallenge 的 map 转回官方 Challenge 结构。
func decodeChallenge(t *testing.T, ch map[string]any) altcha.Challenge {
	t.Helper()
	raw, err := json.Marshal(ch)
	if err != nil {
		t.Fatalf("序列化 challenge 失败: %v", err)
	}
	var challenge altcha.Challenge
	if err := json.Unmarshal(raw, &challenge); err != nil {
		t.Fatalf("反序列化 challenge 失败: %v", err)
	}
	return challenge
}

// solvePayload 用官方求解器算出 widget 会提交的 base64(JSON{challenge, solution})。
//
// 超时 60 秒够用：端到端测试用 altchaTestPrefixBytes（1 字节 = 8 bit = 256 次尝试），
// 毫秒级就解完。生产难度是 16 bit，但那条链路不靠这个函数验证 ——
// 见 newALTCHAChallengeWithPrefix 的注释和 TestALTCHAChallengePrefixIs16Bit。
const (
	altchaTestPrefixBytes  = 1
	altchaTestSolveTimeout = 60 * time.Second
)

// newTestChallenge 用测试难度（1 字节前缀）生成挑战，避免端到端测试跑完整 16 bit PoW。
// 生产路径 NewALTCHAChallenge 的难度不变，由 TestALTCHAChallengePrefixIs16Bit 锁住。
func newTestChallenge(t *testing.T, key string, cost int, ttl time.Duration) map[string]any {
	t.Helper()
	ch, err := newALTCHAChallengeWithPrefix(key, cost, ttl, altchaTestPrefixBytes)
	if err != nil {
		t.Fatalf("生成测试挑战失败: %v", err)
	}
	return ch
}

func solvePayload(t *testing.T, ch map[string]any) string {
	t.Helper()
	challenge := decodeChallenge(t, ch)
	sol, err := altcha.SolveChallenge(altcha.SolveChallengeOptions{
		Challenge: challenge,
		DeriveKey: altcha.DeriveKeyPBKDF2(),
		Timeout:   altchaTestSolveTimeout,
	})
	if err != nil || sol == nil {
		t.Fatalf("求解失败: err=%v sol=%v", err, sol)
	}
	payload, err := json.Marshal(altcha.Payload{Challenge: challenge, Solution: *sol})
	if err != nil {
		t.Fatalf("序列化 payload 失败: %v", err)
	}
	return base64.StdEncoding.EncodeToString(payload)
}

// TestALTCHARoundTrip：生成 → 求解 → 校验通过；同一 payload 第二次用是重放。
func TestALTCHARoundTrip(t *testing.T) {
	const key = "test-hmac-key-please-change"
	ch := newTestChallenge(t, key, ALTCHADefaultCost, 10*time.Minute)
	// 结构必须是 v2 的嵌套形态（widget 直接吃它）
	if _, ok := ch["parameters"]; !ok {
		t.Fatalf("challenge 缺 parameters 字段: %v", ch)
	}
	if _, ok := ch["signature"]; !ok {
		t.Fatalf("challenge 缺 signature 字段: %v", ch)
	}

	payload := solvePayload(t, ch)

	ok, reason := VerifyALTCHA(payload, key)
	if !ok {
		t.Fatalf("首次校验应通过，实际 reason=%s", reason)
	}

	ok, reason = VerifyALTCHA(payload, key)
	if ok {
		t.Fatalf("重放应被拒，实际通过")
	}
	if reason != "altcha-replayed" {
		t.Fatalf("重放 reason 应为 altcha-replayed，实际 %s", reason)
	}
}

// TestALTCHAExpired：过期挑战校验失败。
// 注意：官方库内部用 time.Now() 判过期（VerifySolutionOptions 没有时间字段），
// 所以这里直接构造一个 expiresAt 已经过去的挑战，而不是注入时间。
func TestALTCHAExpired(t *testing.T) {
	const key = "test-hmac-key-please-change"
	exp := time.Now().Add(-time.Minute)
	ch, err := altcha.CreateChallenge(altcha.CreateChallengeOptions{
		Algorithm:           ALTCHAAlgorithm,
		Cost:                ALTCHADefaultCost,
		DeriveKey:           altcha.DeriveKeyPBKDF2(),
		HMACSignatureSecret: key,
		KeyLength:           ALTCHAKeyLength,
		ExpiresAt:           &exp,
	})
	if err != nil {
		t.Fatalf("生成过期 challenge 失败: %v", err)
	}
	raw, err := json.Marshal(ch)
	if err != nil {
		t.Fatalf("序列化 challenge 失败: %v", err)
	}
	var chMap map[string]any
	if err := json.Unmarshal(raw, &chMap); err != nil {
		t.Fatalf("反序列化 challenge 失败: %v", err)
	}
	sol, err := altcha.SolveChallenge(altcha.SolveChallengeOptions{
		Challenge: ch,
		DeriveKey: altcha.DeriveKeyPBKDF2(),
		Timeout:   altchaTestSolveTimeout,
	})
	if err != nil || sol == nil {
		t.Fatalf("求解失败: %v", err)
	}
	payloadRaw, err := json.Marshal(altcha.Payload{Challenge: ch, Solution: *sol})
	if err != nil {
		t.Fatalf("序列化 payload 失败: %v", err)
	}
	payload := base64.StdEncoding.EncodeToString(payloadRaw)

	ok, reason := VerifyALTCHA(payload, key)
	if ok {
		t.Fatalf("过期挑战应被拒")
	}
	if reason != "altcha-expired" {
		t.Fatalf("过期 reason 应为 altcha-expired，实际 %s", reason)
	}
	_ = chMap
}

// TestALTCHARejectsSHA：payload 里带 SHA 算法（旧版/伪造）一律拒绝。
func TestALTCHARejectsSHA(t *testing.T) {
	const key = "test-hmac-key-please-change"
	legacy := map[string]any{
		"challenge": map[string]any{
			"parameters": map[string]any{
				"algorithm": "SHA-256",
				"nonce":     "abc",
				"salt":      "salt",
				"cost":      1,
				"keyLength": 32,
				"keyPrefix": "00",
			},
			"signature": "deadbeef",
		},
		"solution": map[string]any{"counter": 1, "derivedKey": "00"},
	}
	raw, _ := json.Marshal(legacy)
	payload := base64.StdEncoding.EncodeToString(raw)

	ok, reason := VerifyALTCHA(payload, key)
	if ok {
		t.Fatalf("SHA 算法 payload 应被拒")
	}
	if reason != "altcha-unsupported-algorithm" {
		t.Fatalf("reason 应为 altcha-unsupported-algorithm，实际 %s", reason)
	}
}

// TestALTCHARejectsTampering：签名 / counter / salt / key 被改都必须拒。
func TestALTCHARejectsTampering(t *testing.T) {
	const key = "test-hmac-key-please-change"
	ch := newTestChallenge(t, key, ALTCHADefaultCost, 10*time.Minute)
	challenge := decodeChallenge(t, ch)
	sol, err := altcha.SolveChallenge(altcha.SolveChallengeOptions{
		Challenge: challenge,
		DeriveKey: altcha.DeriveKeyPBKDF2(),
		Timeout:   altchaTestSolveTimeout,
	})
	if err != nil || sol == nil {
		t.Fatalf("求解失败: %v", err)
	}

	encode := func(p altcha.Payload) string {
		raw, _ := json.Marshal(p)
		return base64.StdEncoding.EncodeToString(raw)
	}

	cases := []struct {
		name string
		pay  altcha.Payload
		key  string
	}{
		{"签名被改", altcha.Payload{Challenge: altcha.Challenge{
			Parameters: challenge.Parameters, Signature: "deadbeef"}, Solution: *sol}, key},
		{"counter 被改", altcha.Payload{Challenge: challenge, Solution: altcha.Solution{
			Counter: sol.Counter + 1, DerivedKey: sol.DerivedKey}}, key},
		{"salt 被改", altcha.Payload{Challenge: func() altcha.Challenge {
			c := challenge
			c.Parameters.Salt = "evil-salt"
			return c
		}(), Solution: *sol}, key},
		{"换了别的 key", altcha.Payload{Challenge: challenge, Solution: *sol}, "another-key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if ok, _ := VerifyALTCHA(encode(tc.pay), tc.key); ok {
				t.Fatal("篡改后的 payload 不该通过")
			}
		})
	}
}

// TestALTCHAHandlesJunk：空 payload / 坏 base64 / 坏 JSON / 未配 key。
func TestALTCHAHandlesJunk(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		reason string
	}{
		{"空 payload", "", "altcha-empty-payload"},
		{"坏 base64", "!!!not-base64!!!", "altcha-bad-base64"},
		{"坏 JSON", base64.StdEncoding.EncodeToString([]byte("hello")), "altcha-bad-json"},
		{"缺字段", base64.StdEncoding.EncodeToString([]byte(`{"challenge":{"parameters":{},"signature":""},"solution":{}}`)), "altcha-incomplete-payload"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, reason := VerifyALTCHA(tc.body, "k")
			if ok {
				t.Fatalf("%s 不该通过", tc.name)
			}
			if reason != tc.reason {
				t.Fatalf("%s reason 应为 %s，实际 %s", tc.name, tc.reason, reason)
			}
		})
	}

	// 没配 key = 功能未启用，调用方本不该走到这里，兜底放行
	if ok, _ := VerifyALTCHA("whatever", ""); !ok {
		t.Fatal("没配 key 时应兜底放行")
	}
}

// TestALTCHAChallengeUsesPBKDF2：生成的 challenge 算法必须是 PBKDF2/SHA-256、cost 正确。
func TestALTCHAChallengeUsesPBKDF2(t *testing.T) {
	ch, err := NewALTCHAChallenge("key", 5000, 5*time.Minute)
	if err != nil {
		t.Fatalf("生成 challenge 失败: %v", err)
	}
	params, ok := ch["parameters"].(map[string]any)
	if !ok {
		t.Fatalf("parameters 不是对象: %v", ch["parameters"])
	}
	algo, _ := params["algorithm"].(string)
	if !strings.EqualFold(algo, ALTCHAAlgorithm) {
		t.Fatalf("算法应为 %s，实际 %s", ALTCHAAlgorithm, algo)
	}
	cost, _ := params["cost"].(float64)
	if int(cost) != 5000 {
		t.Fatalf("cost 应为 5000，实际 %v", params["cost"])
	}
}

// TestNormalizeALTCHACost：越界/非法值回默认。
func TestNormalizeALTCHACost(t *testing.T) {
	cases := []struct {
		in, want int
	}{
		{0, ALTCHADefaultCost},
		{-1, ALTCHADefaultCost},
		{100, ALTCHADefaultCost},
		{999999, ALTCHADefaultCost},
		{5000, 5000},
		{10000, 10000},
		{ALTCHAMinCost, ALTCHAMinCost},
		{ALTCHAMaxCost, ALTCHAMaxCost},
	}
	for _, tc := range cases {
		if got := NormalizeALTCHACost(tc.in); got != tc.want {
			t.Fatalf("NormalizeALTCHACost(%d) = %d，期望 %d", tc.in, got, tc.want)
		}
	}
}
