package api

// 用户侧的人机验证。支持多服务商：Turnstile / ALTCHA / Cap。
//
// 只在「provider 配齐」时生效；没配就完全不影响老流程。
// 失败策略和 admin 侧一致：payload 空 → 拒；第三方不可达 → 放行 + 打日志。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	lcrypto "controlhub-server/internal/crypto"
	"controlhub-server/internal/httpx"
)

// captchaGateKeys 是校验时要读的键（公开值不在其中）。
var captchaGateKeys = []string{
	"captcha_provider",
	"captcha_fallback",
	"turnstile_secret",
	"altcha_hmac_key",
	"cap_endpoint",
}

// captchaGate 按 provider 校验 payload。未启用直接放行。
func (h *Handler) captchaGate(c *gin.Context, payload string) bool {
	ctx := c.Request.Context()
	values, err := h.store.SiteConfigMany(ctx, captchaGateKeys)
	if err != nil {
		return true
	}
	provider := strings.TrimSpace(values["captcha_provider"])

	ok, reason := h.verifyCaptchaPayload(provider, payload, values)
	if ok {
		return true
	}

	// 主服务商没通过，试备用
	fallback := strings.TrimSpace(values["captcha_fallback"])
	if fallback != "" && fallback != provider {
		if fbOk, _ := h.verifyCaptchaPayload(fallback, payload, values); fbOk {
			return true
		}
	}

	h.logger.Printf("人机验证未通过: path=%s provider=%s ip=%s reason=%s",
		c.FullPath(), provider, clientIP(c), reason)
	return false
}

// verifyCaptchaPayload 按 provider 分发。未启用或配置不全时放行。
func (h *Handler) verifyCaptchaPayload(provider, payload string, values map[string]string) (bool, string) {
	switch provider {
	case "turnstile":
		secret := h.decryptCaptchaSecret(values["turnstile_secret"])
		if secret == "" {
			return true, "turnstile-secret-missing"
		}
		return httpx.VerifyTurnstile(secret, payload, "")
	case "altcha":
		key := h.decryptCaptchaSecret(values["altcha_hmac_key"])
		if key == "" {
			return true, "altcha-key-missing"
		}
		return httpx.VerifyALTCHA(payload, key)
	case "cap":
		endpoint := strings.TrimSpace(values["cap_endpoint"])
		if endpoint == "" {
			return true, "cap-endpoint-missing"
		}
		return httpx.VerifyCap(endpoint, payload)
	}
	return true, "not-enabled"
}

// captchaEnabled 判断当前是否真的启用了人机验证（provider 配齐）。
func (h *Handler) captchaEnabled(ctx context.Context) bool {
	values, err := h.store.SiteConfigMany(ctx, captchaGateKeys)
	if err != nil {
		return false
	}
	switch strings.TrimSpace(values["captcha_provider"]) {
	case "turnstile":
		return h.decryptCaptchaSecret(values["turnstile_secret"]) != ""
	case "altcha":
		return h.decryptCaptchaSecret(values["altcha_hmac_key"]) != ""
	case "cap":
		return strings.TrimSpace(values["cap_endpoint"]) != ""
	}
	return false
}

func (h *Handler) decryptCaptchaSecret(encrypted string) string {
	encrypted = strings.TrimSpace(encrypted)
	if encrypted == "" || h.cfg == nil || len(h.cfg.AppKey) == 0 {
		return ""
	}
	plain, err := lcrypto.DecryptString(encrypted, h.cfg.AppKey)
	if err != nil {
		return ""
	}
	return plain
}

// ALTCHA 需要服务端下发 challenge（signature 要用 key 签，前端签不了）。
//
// GET /api/captcha/altcha-challenge
// 返回 {algorithm, challenge, maxNumber, salt, signature}，前端塞进 <altcha-widget>。
// provider 不是 altcha 时返回 404：前端据此判断要不要渲染这个 widget。
func (h *Handler) handleALTCHAChallenge(c *gin.Context) {
	values, err := h.store.SiteConfigMany(c.Request.Context(),
		[]string{"captcha_provider", "captcha_fallback", "altcha_hmac_key",
			"altcha_max_number", "altcha_ttl_minutes"})
	if err != nil {
		fail(c, "服务器错误", 500)
		return
	}
	// 主用或被用作备用都要能拉到 challenge：主服务商在浏览器里加载失败时，
	// 前端会切到备用，这时备用照样需要签名后的 challenge，只认主用会让备用直接 404。
	provider := strings.TrimSpace(values["captcha_provider"])
	fallback := strings.TrimSpace(values["captcha_fallback"])
	if provider != "altcha" && fallback != "altcha" {
		fail(c, "未启用人机验证", 404)
		return
	}
	key := h.decryptCaptchaSecret(values["altcha_hmac_key"])
	if key == "" {
		fail(c, "服务器错误", 500)
		return
	}

	// 难度和有效期都可配（后台「设置 → 人机验证」里调），库里的值非法时回默认
	maxNumber := int64(1000000)
	if n, err := strconv.ParseInt(strings.TrimSpace(values["altcha_max_number"]), 10, 64); err == nil && n >= 10000 && n <= 10000000 {
		maxNumber = n
	}
	ttlMinutes := int64(10)
	if n, err := strconv.ParseInt(strings.TrimSpace(values["altcha_ttl_minutes"]), 10, 64); err == nil && n >= 1 && n <= 60 {
		ttlMinutes = n
	}

	// salt 每次随机，加 expires 参数让它有有效期（ALTCHA 会把 params 拼进 salt）
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		fail(c, "服务器错误", 500)
		return
	}
	salt := hex.EncodeToString(buf) + "?expires=" +
		strconv.FormatInt(time.Now().Add(time.Duration(ttlMinutes)*time.Minute).Unix(), 10)

	// number 决定难度：随机取一个 0..maxNumber 的值，前端从 0 开始找，平均试一半
	numBuf := make([]byte, 8)
	_, _ = rand.Read(numBuf)
	number := int64(0)
	for _, b := range numBuf {
		number = number<<8 | int64(b)
	}
	number %= maxNumber

	challenge, err := httpx.NewALTCHAChallenge(key, salt, number, "SHA-256")
	if err != nil {
		fail(c, "服务器错误", 500)
		return
	}
	challenge["maxNumber"] = maxNumber
	challenge["maxnumber"] = maxNumber
	// 这里故意不套 {code, data}：ALTCHA widget 直接吃这个 JSON，
	// 包一层它解析不出 algorithm/challenge，界面上只会显示
	// "Verification failed. Try again later."
	c.PureJSON(200, challenge) // PureJSON：salt 里的 & 别转成 &
}
