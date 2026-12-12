package httpx

// ALTCHA v2（PBKDF2）挑战生成与校验。
//
// 为什么只留 PBKDF2：旧实现用 SHA-256 单次哈希，脚本每秒能算几十万个，
// 对自动化注册/撞库基本没有防护。PBKDF2 让每个 challenge 付出 cost 次迭代
// （串行、不可并行加速）：用户付一次，脚本付几千次。
//
// 协议：ALTCHA PoW v2（challenge = {parameters:{...}, signature}，
// payload = base64(JSON{challenge, solution})），与 altcha-lib-go/v2 对齐。
// SHA 系算法（SHA-1/256/512）已彻底移除，payload 里出现即判失败。
//
// 光验签不够，还必须堵住「算一次、重放一万次」：用过的 challenge signature
// 记进内存 TTL 表，同一个 payload 只能用一次。多副本部署时各副本内存表独立，
// 真要严格防重放应换成 Redis 或 DB 唯一约束。

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"time"

	altcha "github.com/altcha-org/altcha-lib-go/v2"
)

const (
	// ALTCHAAlgorithm 是唯一支持的算法（SHA 全家已移除）。
	ALTCHAAlgorithm = "PBKDF2/SHA-256"
	// ALTCHADefaultCost 是 PBKDF2 迭代次数（单次尝试的成本）。
	//
	// 默认 1000 而不是官方推荐 5000：难度主要由下面的 ALTCHAKeyPrefixBytes 承担，
	// 16 bit 已经是 65536 次尝试；cost 再拉到 5000 会让真人（尤其手机）等几十秒。
	ALTCHADefaultCost = 1000
	// ALTCHAMinCost / ALTCHAMaxCost 是允许配置的取值范围（防止 0 或天价拖死用户）。
	ALTCHAMinCost = 1000
	ALTCHAMaxCost = 100000
	// ALTCHAKeyLength 是派生密钥长度（字节），v2 默认 32。
	ALTCHAKeyLength = 32
	// ALTCHAKeyPrefixBytes 是 PoW 的难度位数（字节）：2 字节 = 4 个 hex 字符 = 16 bit，
	// 期望 65536 次尝试。
	//
	// 为什么必须显式传：altcha-lib-go/v2 在没给 KeyPrefix 时用常量 "00"（8 bit = 256 次），
	// 脚本 1 秒就能解 —— 调 cost 也救不了，因为决定「试多少次」的是前缀位数。
	ALTCHAKeyPrefixBytes = 2
	// altchaMaxAge 是 payload 的最长可用时间（重放表清理周期与之对齐）。
	altchaMaxAge = 10 * time.Minute
)

// 重放防护：challenge signature → 首次使用时间。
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

// NormalizeALTCHACost 把配置里的 cost 夹到合理区间；非法值回默认。
func NormalizeALTCHACost(cost int) int {
	if cost < ALTCHAMinCost || cost > ALTCHAMaxCost {
		return ALTCHADefaultCost
	}
	return cost
}

// NewALTCHAChallenge 生成一个 PBKDF2 挑战，返回可直接 JSON 输出的对象
// （ALTCHA widget 直接吃它，不要包 {code,data}）。
//
// ttl > 0 时挑战带过期时间，过期 payload 校验直接判失败。
func NewALTCHAChallenge(hmacKey string, cost int, ttl time.Duration) (map[string]any, error) {
	return newALTCHAChallengeWithPrefix(hmacKey, cost, ttl, ALTCHAKeyPrefixBytes)
}

// newALTCHAChallengeWithPrefix 是 NewALTCHAChallenge 的内部分支，prefixBytes 可指定。
//
// 只有测试会用非默认值：端到端测试要跑完整 PoW，若用生产的 16 bit，2 核机器上
// 单次求解实测 3~61 秒（运气差要试几万次），会让测试变成随机 flaky。
// 测试传 1 字节（8 bit = 256 次，毫秒级）验证「发挑战→求解→校验→防重放」这条链路，
// 生产难度由 altcha_prefix_test.go 的 TestALTCHAChallengePrefixIs16Bit 单独锁住。
func newALTCHAChallengeWithPrefix(hmacKey string, cost int, ttl time.Duration, prefixBytes int) (map[string]any, error) {
	// 每次随机前缀：固定前缀（如 "00"）能被攻击者离线预计算好一批答案，
	// 随机后必须针对每个新挑战现算，预计算失效。
	prefixRaw := make([]byte, prefixBytes)
	if _, err := rand.Read(prefixRaw); err != nil {
		return nil, err
	}
	opts := altcha.CreateChallengeOptions{
		Algorithm:           ALTCHAAlgorithm,
		Cost:                NormalizeALTCHACost(cost),
		DeriveKey:           altcha.DeriveKeyPBKDF2(),
		HMACSignatureSecret: hmacKey,
		KeyLength:           ALTCHAKeyLength,
		KeyPrefix:           hex.EncodeToString(prefixRaw),
	}
	if ttl > 0 {
		exp := time.Now().Add(ttl)
		opts.ExpiresAt = &exp
	}
	ch, err := altcha.CreateChallenge(opts)
	if err != nil {
		return nil, err
	}
	// 转成 map 直接输出：保留库的字段结构（parameters/signature），
	// 避免自己拼 JSON 时漏字段或写错名字。
	raw, err := json.Marshal(ch)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// VerifyALTCHA 校验 widget 提交的 payload（base64 JSON {challenge, solution}）。
//
// 返回值 verified 表示放行；reason 只用于日志。
// hmacKey 为空视为功能未启用（与旧实现一致：调用方本不该走到这里，兜底放行）。
func VerifyALTCHA(payload, hmacKey string) (verified bool, reason string) {
	return verifyALTCHAAt(payload, hmacKey, time.Now())
}

// verifyALTCHAAt 是带时间注入的版本，方便测试过期与重放。
func verifyALTCHAAt(payload, hmacKey string, now time.Time) (verified bool, reason string) {
	hmacKey = strings.TrimSpace(hmacKey)
	if hmacKey == "" {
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

	var p altcha.Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return false, "altcha-bad-json"
	}
	if len(p.Challenge.Parameters.Algorithm) == 0 || p.Challenge.Signature == "" {
		return false, "altcha-incomplete-payload"
	}
	// 只认 PBKDF2：payload 里带 SHA 算法说明是伪造/旧版，直接拒。
	if !strings.EqualFold(p.Challenge.Parameters.Algorithm, ALTCHAAlgorithm) {
		return false, "altcha-unsupported-algorithm"
	}

	res, err := altcha.VerifySolution(altcha.VerifySolutionOptions{
		Challenge:           p.Challenge,
		Solution:            p.Solution,
		DeriveKey:           altcha.DeriveKeyPBKDF2(),
		HMACSignatureSecret: hmacKey,
	})
	if err != nil {
		return false, "altcha-verify-error"
	}
	switch {
	case res.Expired:
		return false, "altcha-expired"
	case res.InvalidSignature != nil && *res.InvalidSignature:
		return false, "altcha-bad-signature"
	case res.InvalidSolution != nil && *res.InvalidSolution:
		return false, "altcha-bad-solution"
	}
	if !res.Verified {
		return false, "altcha-not-verified"
	}

	// 防重放：同一个 challenge signature 只能用一次。
	if !altchaClaimSignature(p.Challenge.Signature, now) {
		return false, "altcha-replayed"
	}

	return true, ""
}
