package subscription

// 8080 入口的订阅门禁。
//
// 与 1919（只校验 X-Relay-Key）两套门禁：关掉 sub_panel_enabled 只影响公网直连
// （面板域名），前置机链路仍可用。见 docs/sub-relay-design.md 3.2。

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// PanelGuard 在 sub_panel_enabled == '0' 时拒绝 8080 的订阅请求。
//
// 缺键 / 空值按开启处理（老用户升级后 /api/sub/ 行为不变）；settings 为 nil 时放行
// （未接线不应把订阅整体打死）。
func PanelGuard(settings *RelaySettings) gin.HandlerFunc {
	return func(c *gin.Context) {
		if settings != nil && !settings.PanelEnabled(c.Request.Context()) {
			c.Header("Content-Type", "text/plain; charset=UTF-8")
			c.String(http.StatusForbidden, "[403] panel subscription disabled")
			c.Abort()
			return
		}
		c.Next()
	}
}
