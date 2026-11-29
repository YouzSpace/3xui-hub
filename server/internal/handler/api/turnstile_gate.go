package api

// 用户侧的人机验证（Cloudflare Turnstile）。
//
// 只在「开启 + 配了 secret」时生效；没配就完全不影响老流程。
// 失败策略和 admin 侧一致：token 空 → 拒；CF 不可达 → 放行 + 打日志。

import (
	"context"
	"strings"

	"github.com/gin-gonic/gin"

	lcrypto "controlhub-server/internal/crypto"
	"controlhub-server/internal/httpx"
)

// turnstileEnabled 返回「当前是否启用人机验证」以及 secret。
// 配置键和 admin 侧一致：captcha_provider + turnstile_secret（加密存）。
func (h *Handler) turnstileEnabled(ctx context.Context) (bool, string) {
	values, err := h.store.SiteConfigMany(ctx, []string{"captcha_provider", "turnstile_secret"})
	if err != nil {
		return false, ""
	}
	if strings.TrimSpace(values["captcha_provider"]) != "turnstile" {
		return false, ""
	}
	enc := strings.TrimSpace(values["turnstile_secret"])
	if enc == "" || h.cfg == nil || len(h.cfg.AppKey) == 0 {
		return false, ""
	}
	plain, err := lcrypto.DecryptString(enc, h.cfg.AppKey)
	if err != nil {
		return false, ""
	}
	return true, plain
}

// turnstileGate 校验 token。未启用直接放行。
func (h *Handler) turnstileGate(c *gin.Context, token string) bool {
	enabled, secret := h.turnstileEnabled(c.Request.Context())
	if !enabled {
		return true
	}
	ok, reason := httpx.VerifyTurnstile(secret, token, clientIP(c))
	if !ok {
		h.logger.Printf("人机验证未通过: path=%s ip=%s reason=%s", c.FullPath(), clientIP(c), reason)
	}
	return ok
}
