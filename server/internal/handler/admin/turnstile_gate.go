package admin

// 管理端登录的人机验证（Cloudflare Turnstile）。
//
// 设计取舍：
//   - 没配 secret 或没启用 → 直接放行（老部署不受影响，功能是加法）
//   - token 为空 → 拒绝（只要开了就必须过）
//   - CF 不可达 → 放行 + 打日志（登录是核心链路，CF 挂了不能把管理员关在门外）

import (
	"context"
	"log"
	"strings"

	"github.com/gin-gonic/gin"

	lcrypto "controlhub-server/internal/crypto"
	"controlhub-server/internal/httpx"
)

// turnstileGate 读取站点配置并校验 token。返回 true 表示可以继续。
func (h *AdminAuthRoutes) turnstileGate(c *gin.Context, token string) bool {
	if h.db == nil {
		return true
	}

	ctx := c.Request.Context()
	values := h.readTurnstileConfig(ctx)

	if strings.TrimSpace(values["captcha_provider"]) != "turnstile" {
		return true
	}
	// secret 是加密存的（和 smtp_password 同一套 Crypt），这里解出来
	secret := h.decryptCaptchaSecret(values["turnstile_secret"])
	if secret == "" {
		// 开了 provider 却没 secret：当作没启用，避免把所有人挡在外面
		return true
	}

	ok, reason := httpx.VerifyTurnstile(secret, token, c.ClientIP())
	if !ok {
		log.Printf("管理端登录未过人机验证: ip=%s reason=%s", c.ClientIP(), reason)
	}
	return ok
}

// readTurnstileConfig 一次取出三个键。查询失败按「没配置」处理（放行）。
func (h *AdminAuthRoutes) readTurnstileConfig(ctx context.Context) map[string]string {
	out := map[string]string{}
	if h.db == nil {
		return out
	}
	rows, err := h.db.QueryContext(ctx,
		"SELECT `key`, value FROM site_configs WHERE `key` IN ('captcha_provider','turnstile_site_key','turnstile_secret')")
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
// 只出开关和 site_key，secret 永不下发。
func (h *AdminAuthRoutes) LoginConfig(c *gin.Context) {
	values := h.readTurnstileConfig(c.Request.Context())
	enabled := false
	siteKey := ""
	// 三项齐全才算启用：只开开关没配 key，登录页会渲染一个永远过不了的 widget
	if strings.TrimSpace(values["captcha_provider"]) == "turnstile" &&
		strings.TrimSpace(values["turnstile_site_key"]) != "" &&
		strings.TrimSpace(values["turnstile_secret"]) != "" {
		enabled = true
		siteKey = values["turnstile_site_key"]
	}
	c.JSON(200, gin.H{
		"code": 0,
		"data": gin.H{
			"turnstile_enabled":  enabled,
			"turnstile_site_key": siteKey,
		},
	})
}
