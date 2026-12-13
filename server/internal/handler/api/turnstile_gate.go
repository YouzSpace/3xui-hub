package api

// 用户侧的人机验证。支持多服务商：Turnstile / ALTCHA / Cap。
//
// 只在「provider 配齐」时生效；没配就完全不影响老流程。
// 失败策略和 admin 侧一致：payload 空 → 拒；第三方不可达 → 放行 + 打日志。

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	lcrypto "controlhub-server/internal/crypto"
	"controlhub-server/internal/handler/admin"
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

// captchaGate 按 provider 校验 payload。该入口开关未开、或 provider 未配置时直接放行。
//
// scope 取 register / send_code / user_email_login / user_token_login /
// forgot_password（用户端没有 admin_login 入口）。开关值口径：
//   - 键为 '0' 或空 → 不校验（本次新增的登录口默认就是关的）
//   - 键为 '1' 且 provider 未配置 → 放行（配了开关但没配服务商）
//   - 键为 '1' 且有 provider → 校验
//
// 前置条件：管理员先在后台把 captcha_provider 配齐；开关只是「这个入口要不要拦」。
func (h *Handler) captchaGate(c *gin.Context, payload, scope string) bool {
	ctx := c.Request.Context()
	scopeKey, ok := admin.CaptchaScopeKey(scope)
	if !ok {
		// 未登记的入口：不拦（保持旧行为，避免拼错 scope 把人挡在门外）。
		return true
	}
	// 老站升级兼容（与管理端同款）：用户端不会访问 /admin-api/*，
	// 只靠管理端补写的话，升级后第一个请求是「注册 / 发码」的站点会按空开关放行（变弱），
	// 而管理端那边已经按补写的 '1' 在拦。在首次读取前补一次（幂等，失败只记日志）。
	// db 未接线（单测的窄 fake）时 EnsureCaptchaScopeDefaults(nil) 是 no-op。
	if err := admin.EnsureCaptchaScopeDefaults(ctx, h.db); err != nil {
		h.logger.Printf("人机验证入口开关补写失败: %v", err)
	}
	keys := append(append([]string{}, captchaGateKeys...), scopeKey)
	values, err := h.store.SiteConfigMany(ctx, keys)
	if err != nil {
		return true
	}
	if values[scopeKey] != "1" {
		return true
	}
	provider := strings.TrimSpace(values["captcha_provider"])
	if provider == "" {
		return true
	}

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
//
// 限流（安全改造 2026-12，契约 1.1/1.2）：按来源 IP 每分 rate_captcha_challenge_per_minute。
// 取挑战要跑一次 PBKDF2 签名，不限流等于把 CPU 交给扫描器。开关关闭时完全放行。
func (h *Handler) handleALTCHAChallenge(c *gin.Context) {
	ctx := c.Request.Context()
	limits := h.loadRateLimits(ctx)
	if blocked, err := h.captchaChallengeBlocked(ctx, clientIP(c), limits); err != nil {
		h.logger.Printf("altcha-challenge 限流查询失败: %v", err)
	} else if blocked {
		failStatus(c, rateTooOftenMsg, 429, http.StatusTooManyRequests)
		return
	}
	if err := h.recordCaptchaChallenge(ctx, clientIP(c), limits); err != nil {
		h.logger.Printf("altcha-challenge 记数失败: %v", err)
	}

	values, err := h.store.SiteConfigMany(ctx,
		[]string{"captcha_provider", "captcha_fallback", "altcha_hmac_key",
			"altcha_cost", "altcha_ttl_minutes"})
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

	// PBKDF2 cost 和有效期可配（后台「设置 → 人机验证」里调），库里的值非法时回默认。
	cost := 0 // NewALTCHAChallenge 内部按 ALTCHADefaultCost 处理 0/越界
	if n, err := strconv.Atoi(strings.TrimSpace(values["altcha_cost"])); err == nil {
		cost = n
	}
	ttlMinutes := int64(10)
	if n, err := strconv.ParseInt(strings.TrimSpace(values["altcha_ttl_minutes"]), 10, 64); err == nil && n >= 1 && n <= 60 {
		ttlMinutes = n
	}

	challenge, err := httpx.NewALTCHAChallenge(key, cost, time.Duration(ttlMinutes)*time.Minute)
	if err != nil {
		fail(c, "服务器错误", 500)
		return
	}
	// 这里故意不套 {code, data}：ALTCHA widget 直接吃这个 JSON，
	// 包一层它解析不出 parameters/signature，界面上只会显示
	// "Verification failed. Try again later."
	// 每次挑战都是一次性的，不能被中间缓存复用。
	c.Header("Cache-Control", "no-store")
	c.PureJSON(200, challenge) // PureJSON：salt 里的 & 别转成 &
}
