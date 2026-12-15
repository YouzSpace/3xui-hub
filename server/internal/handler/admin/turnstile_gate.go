package admin

// 管理端登录的人机验证。支持多服务商：Turnstile / ALTCHA / Cap。
//
// 设计取舍：
//   - provider 为空或必填项不全 → 直接放行（老部署不受影响，功能是加法）
//   - payload 为空 → 拒绝（只要开了就必须过）
//   - 第三方服务不可达 → 放行 + 打日志（登录是核心链路，不能把管理员关在门外）

import (
	"context"
	"log"
	"strings"

	"github.com/gin-gonic/gin"

	lcrypto "controlhub-server/internal/crypto"
	"controlhub-server/internal/httpx"
)

// captchaGate 读取站点配置并按 provider 校验 payload。返回 true 表示可以继续。
//
// scope 决定「这个入口有没有开人机验证」：开关为 '1' 且 provider 配齐才校验；
// 开关为 '0'/空、或 provider 未配置时直接放行（老部署与「只挡某个入口」的部署都不受影响）。
func (h *AdminAuthRoutes) captchaGate(c *gin.Context, payload, scope string) bool {
	if h.db == nil {
		return true
	}

	ctx := c.Request.Context()
	// 老站升级兼容：首次校验时若 6 个入口开关都不存在，按升级前行为补写一次。
	// 失败只记日志 —— 人机验证是加法，不能因为补写失败把管理员关在门外。
	if err := EnsureCaptchaScopeDefaults(ctx, h.db); err != nil {
		log.Printf("人机验证入口开关补写失败: %v", err)
	}
	keys := append(append([]string{}, captchaGateKeys...), captchaScopeKeyList...)
	values := h.readCaptchaConfig(ctx, keys)

	// 入口开关：空值视为关闭（本次新增的入口默认就不拦）。
	if key, ok := CaptchaScopeKey(scope); !ok || values[key] != "1" {
		return true
	}
	provider := strings.TrimSpace(values["captcha_provider"])
	if provider == "" {
		return true
	}

	ok, reason := h.verifyCaptchaPayload(provider, payload, values, c.ClientIP())
	if ok {
		return true
	}

	// 主服务商没通过，试备用（前端 widget 挂了会切到备用，payload 格式一致）
	fallback := strings.TrimSpace(values["captcha_fallback"])
	if fallback != "" && fallback != provider {
		if fbOk, fbReason := h.verifyCaptchaPayload(fallback, payload, values, c.ClientIP()); fbOk {
			return true
		} else {
			reason += " / 备用 " + fallback + ": " + fbReason
		}
	}

	log.Printf("管理端登录未过人机验证: provider=%s ip=%s reason=%s", provider, c.ClientIP(), reason)
	return false
}

// captchaGateKeys 是登录链路要读的键（公开值不在其中）。
var captchaGateKeys = []string{
	"captcha_provider",
	"captcha_fallback",
	"turnstile_secret",
	"altcha_hmac_key",
	"cap_endpoint",
}

// verifyCaptchaPayload 按 provider 分发。未启用或配置不全时放行。
func (h *AdminAuthRoutes) verifyCaptchaPayload(provider, payload string, values map[string]string, ip string) (bool, string) {
	switch provider {
	case "turnstile":
		secret := h.decryptCaptchaSecret(values["turnstile_secret"])
		if secret == "" {
			return true, "turnstile-secret-missing"
		}
		return httpx.VerifyTurnstile(secret, payload, ip)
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

// readCaptchaConfig 一次取出指定键。查询失败按「没配置」处理（放行）。
func (h *AdminAuthRoutes) readCaptchaConfig(ctx context.Context, keys []string) map[string]string {
	out := map[string]string{}
	if h.db == nil || len(keys) == 0 {
		return out
	}
	quoted := make([]string, 0, len(keys))
	for _, k := range keys {
		quoted = append(quoted, "'"+k+"'")
	}
	rows, err := h.db.QueryContext(ctx,
		"SELECT `key`, value FROM site_configs WHERE `key` IN ("+strings.Join(quoted, ",")+")")
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var v *string
		if err := rows.Scan(&k, &v); err != nil {
			continue
		}
		if v != nil {
			out[k] = *v
		}
	}
	return out
}

// decryptCaptchaSecret 解 site_configs 里加密存的 secret。
func (h *AdminAuthRoutes) decryptCaptchaSecret(encrypted string) string {
	if encrypted == "" || h.appKey == nil {
		return ""
	}
	plain, err := lcrypto.DecryptString(encrypted, h.appKey)
	if err != nil {
		return ""
	}
	return plain
}

// LoginConfig 是 GET /admin-api/login-config 的响应（登录页在未登录时读）。
//
// 只出「启用哪个 provider」和它的公开值（site_key / endpoint），任何 secret 都不出现。
func (h *AdminAuthRoutes) LoginConfig(c *gin.Context) {
	// 与 captchaGate 同一套升级兼容：登录页必须在「网关要不要拦」之前看到补写后的值，
	// 否则旧库第一次登录时页面不渲染 widget、后端却按补写的 '1' 拦截，管理员被锁在门外。
	if err := EnsureCaptchaScopeDefaults(c.Request.Context(), h.db); err != nil {
		log.Printf("人机验证入口开关补写失败: %v", err)
	}
	values := h.readCaptchaConfig(c.Request.Context(), []string{
		"captcha_provider",
		"captcha_fallback",
		"turnstile_site_key", "turnstile_secret",
		"altcha_hmac_key",
		"cap_endpoint", "cap_site_key",
		CaptchaOnAdminLogin,
	})
	provider := strings.TrimSpace(values["captcha_provider"])
	// 入口开关没开就不下发 provider：登录页据此不渲染 widget，与后端校验口径一致。
	// 空值同样按关闭处理（升级前的旧库由 EnsureCaptchaScopeDefaults 补成 '1'）。
	if values[CaptchaOnAdminLogin] != "1" {
		provider = ""
	}

	// 必填项不全时降级成「不启用」，避免登录页渲染一个永远过不了的 widget
	switch provider {
	case "turnstile":
		if strings.TrimSpace(values["turnstile_site_key"]) == "" || strings.TrimSpace(values["turnstile_secret"]) == "" {
			provider = ""
		}
	case "altcha":
		if strings.TrimSpace(values["altcha_hmac_key"]) == "" {
			provider = ""
		}
	case "cap":
		if strings.TrimSpace(values["cap_endpoint"]) == "" {
			provider = ""
		}
	default:
		provider = ""
	}

	c.JSON(200, gin.H{
		"code": 0,
		"data": LoginConfigData(
			provider,
			values["captcha_fallback"],
			values["turnstile_site_key"],
			values["cap_endpoint"],
			values["cap_site_key"],
			h.otpRequired(c.Request.Context()),
		),
	})
}

// LoginConfigData 构造 /<prefix>-api/login-config 的 data 体。
//
// 真实响应（本文件 LoginConfig）与路由层反枚举用的假响应（cmd/server 的 NoRoute）
// 都调这一个函数，保证两边字段结构天然一致。反枚举依赖「真假响应同形状」：只要
// 有一边多一个键，攻击者拿字典刷就能用「响应里有没有这个键」定位真实后台前缀
// （渗透测试报告 V2）。以后新增字段只改这里，不要再在两处各写一份 gin.H。
func LoginConfigData(provider, fallback, turnstileSiteKey, capEndpoint, capSiteKey string, otpRequired bool) gin.H {
	return gin.H{
		"provider":           provider,
		"fallback":           fallback,
		"turnstile_site_key": turnstileSiteKey,
		"cap_endpoint":       capEndpoint,
		"cap_site_key":       capSiteKey,
		// 兼容老前端：旧版登录页读的是这两个字段
		"turnstile_enabled": provider == "turnstile",
		// 站点是否启用了谷歌 2FA：让登录页首屏就把验证码框展示出来，
		// 避免「先提交被拒、框才出现、再提交」的二次人机验证。
		"otp_required": otpRequired,
	}
}

// otpRequired 判断站点是否启用了谷歌 2FA（任一管理员开启即视为启用）。
//
// 只暴露「本站开没开 2FA」这个布尔，不暴露是哪个账号、也不碰密钥；登录名不需要
// 用户先知道，所以站点级判断足够，不引入按用户名探测的接口（那会变成账号枚举）。
// 读库失败或未接线（单测 h.db==nil）时回落 false —— 登录页不展示验证码框，
// 与原行为一致，不会因为探测失败就把没开 2FA 的站挡在门外。
// OtpRequired 是 otpRequired 的导出版本：供路由层 NoRoute 的反枚举假响应
// 复用同一判定，保证真假 login-config 的 otp_required 一致、不可区分。
func (h *AdminAuthRoutes) OtpRequired(ctx context.Context) bool {
	return h.otpRequired(ctx)
}

func (h *AdminAuthRoutes) otpRequired(ctx context.Context) bool {
	if h.db == nil {
		return false
	}
	var one int
	err := h.db.QueryRowContext(ctx,
		"SELECT 1 FROM admins WHERE google2fa_enabled = 1 LIMIT 1").Scan(&one)
	return err == nil
}
