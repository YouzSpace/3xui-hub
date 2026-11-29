package httpx

// ALTCHA 服务端校验（自建 PoW 验证码，不需要任何外部服务）。
//
// 协议（altcha-lib-go 的语义，逐字对齐）：
//   服务端生成 challenge：salt = randomHex + "&"，challenge = hash(salt + number)，
//                          signature = hmac(hashKey, challenge)
//   前端算 PoW 找到 number，把 {algorithm, challenge, number, salt, signature} base64 后提交
//   服务端重算 challenge 和 signature，两者都相等才算过
//
// 与 Turnstile 的根本差别：Turnstile 判断「像不像人」（行为分析 + 设备指纹），
// ALTCHA 只是提高单次请求的成本（算一次要几百毫秒到几秒）。它挡得住无脑脚本，
// 挡不住愿意付算力的分布式攻击 —— 这是设计取舍，不是实现缺陷。
//
// 光验签不够，还必须堵住「算一次、重放一万次」：
//   1. salt 里带了 expires，验签通过才检查过期（验签才能证明 salt 没被改过）
//   2. 用过的 signature 记进内存 TTL 表，同一个 payload 只能用一次
// 局限：多副本部署时各副本的内存表互相独立，攻击者打到不同副本可能各过一次。
// 真要严格防重放，把这张表换成 Redis 或 DB 唯一约束。
//
// 支持 SHA-1 / SHA-256 / SHA-512 三种算法（ALTCHA widget 默认 SHA-256）。

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"strconv"
	"strings"
	"sync"
	"time"
)

// altchaPayload 是前端提交的 base64 解码后的结构。
type altchaPayload struct {
	Algorithm string `json:"algorithm"`
	Challenge string `json:"challenge"`
	Number    int64  `json:"number"`
	Salt      string `json:"salt"`
	Signature string `json:"signature"`
}

// altchaMaxAge 是 payload 的最长可用时间，与下发 challenge 时的 expires 一致。
const altchaMaxAge = 10 * time.Minute

// 重放防护：signature → 首次使用时间。
var (
	altchaReplayMu   sync.Mutex
	altchaReplaySeen = map[string]time.Time{}
	altchaLastSweep  time.Time
)

// altchaClaimSignature 标记 signature 已使用。
// 返回 true 表示第一次用（放行），false 表示重放。
func altchaClaimSignature(sig string, now time.Time) bool {
	altchaReplayMu.Lock()
	defer altchaReplayMu.Unlock()

	// 顺手清理过期记录，最多每分钟扫一次，避免表无限增长
	if now.Sub(altchaLastSweep) > time.Minute {
		for k, at := range altchaReplaySeen {
			if now.Sub(at) > altchaMaxAge {
				delete(altchaReplaySeen, k)
			}
		}
		altchaLastSweep = now
	}

	if _, used := altchaReplaySeen[sig]; used {
		return false
	}
	altchaReplaySeen[sig] = now
	return true
}

// altchaExpired 从 salt 里读 expires 参数判断是否过期。
// salt 形如 "3f9a…?expires=1795992735&"。必须在验签通过后调用。
func altchaExpired(salt string, now time.Time) bool {
	i := strings.Index(salt, "expires=")
	if i < 0 {
		return false // 没带 expires 视为不过期（兼容手工构造的 challenge）
	}
	rest := salt[i+len("expires="):]
	if j := strings.IndexAny(rest, "&?"); j >= 0 {
		rest = rest[:j]
	}
	exp, err := strconv.ParseInt(rest, 10, 64)
	if err != nil {
		return false
	}
	return now.Unix() > exp
}

// altchaHasher 按算法返回 hash.Hash 构造函数。
func altchaHasher(algorithm string) (func() hash.Hash, error) {
	switch strings.ToUpper(strings.TrimSpace(algorithm)) {
	case "", "SHA-256":
		return sha256.New, nil
	case "SHA-1":
		return sha1.New, nil
	case "SHA-512":
		return sha512.New, nil
	}
	return nil, fmt.Errorf("altcha: 不支持的算法 %q", algorithm)
}

func altchaHash(algorithm, data string) (string, error) {
	newHash, err := altchaHasher(algorithm)
	if err != nil {
		return "", err
	}
	h := newHash()
	_, _ = h.Write([]byte(data))
	return hex.EncodeToString(h.Sum(nil)), nil
}

func altchaHmac(algorithm, data, key string) (string, error) {
	newHash, err := altchaHasher(algorithm)
	if err != nil {
		return "", err
	}
	mac := hmac.New(newHash, []byte(key))
	_, _ = mac.Write([]byte(data))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// VerifyALTCHA 校验前端提交的 payload。
//
// payload 是 base64 编码的 JSON（ALTCHA widget 的默认输出）。
// hmacKey 是管理员在后台填的密钥，和前端生成 challenge 时用的必须是同一个。
//
// 返回值 verified 表示放行；reason 只用于日志。
func VerifyALTCHA(payload, hmacKey string) (verified bool, reason string) {
	return verifyALTCHAAt(payload, hmacKey, time.Now())
}

// verifyALTCHAAt 是带时间注入的版本，方便测试过期与重放。
func verifyALTCHAAt(payload, hmacKey string, now time.Time) (verified bool, reason string) {
	hmacKey = strings.TrimSpace(hmacKey)
	if hmacKey == "" {
		// 没配 key：功能未启用，调用方本不该走到这里，兜底放行
		return true, "altcha-not-configured"
	}

	payload = strings.TrimSpace(payload)
	if payload == "" {
		return false, "altcha-empty-payload"
	}

	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		// widget 用的是无填充 base64，两种都试一下
		raw, err = base64.RawStdEncoding.DecodeString(payload)
		if err != nil {
			return false, "altcha-bad-base64"
		}
	}

	var p altchaPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return false, "altcha-bad-json"
	}
	if p.Challenge == "" || p.Salt == "" || p.Signature == "" {
		return false, "altcha-incomplete-payload"
	}

	// 重算 challenge = hash(salt + number)
	expectedChallenge, err := altchaHash(p.Algorithm, p.Salt+fmt.Sprint(p.Number))
	if err != nil {
		return false, "altcha-hash-error"
	}
	if subtle.ConstantTimeCompare([]byte(expectedChallenge), []byte(p.Challenge)) != 1 {
		return false, "altcha-challenge-mismatch"
	}

	// 重算 signature = hmac(key, challenge)
	expectedSignature, err := altchaHmac(p.Algorithm, expectedChallenge, hmacKey)
	if err != nil {
		return false, "altcha-hmac-error"
	}
	if subtle.ConstantTimeCompare([]byte(expectedSignature), []byte(p.Signature)) != 1 {
		return false, "altcha-signature-mismatch"
	}

	// 验签到这一步已经证明 salt 没被改过，expires 现在可以信
	if altchaExpired(p.Salt, now) {
		return false, "altcha-expired"
	}

	// 防重放：同一个 payload 只能用一次
	if !altchaClaimSignature(p.Signature, now) {
		return false, "altcha-replayed"
	}

	return true, ""
}

// NewALTCHAChallenge 给需要服务端下发 challenge 的场景用（目前前端自生成，用不到）。
// 保留它是为了后面「服务端控制难度/过期」的扩展，不接也没关系。
func NewALTCHAChallenge(hmacKey, salt string, number int64, algorithm string) (map[string]any, error) {
	if algorithm == "" {
		algorithm = "SHA-256"
	}
	if !strings.HasSuffix(salt, "&") {
		salt += "&"
	}
	challenge, err := altchaHash(algorithm, salt+fmt.Sprint(number))
	if err != nil {
		return nil, err
	}
	signature, err := altchaHmac(algorithm, challenge, hmacKey)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"algorithm": algorithm,
		"challenge": challenge,
		// 官方 Go 库用 maxNumber，规范文档写 maxnumber，两个都发省得赌版本
		"maxNumber": 1000000,
		"maxnumber": 1000000,
		"salt":      salt,
		"signature": signature,
	}, nil
}
