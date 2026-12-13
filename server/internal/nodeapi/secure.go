package nodeapi

// 节点通道的传输安全闸门。
//
// 节点请求头里的 X-Node-Secret 是长期凭据，节点上报/下发的内容还包含用户 UUID、
// 订阅 token 等。默认只允许 HTTPS（含本机 nginx 反代声明的 X-Forwarded-Proto=https）：
//   - 面板默认 HTTP 引导时，节点会连不上（明确 403），迫使部署方先配 TLS；
//   - 内网/离线调试可显式设置 ALLOW_INSECURE_NODE_CHANNEL=1 放行。
//
// 信任边界：只有「直连对端是回环」且没有 X-Forwarded-Proto 时才按本机直连放行；
// 一旦带了 XFP，就以 XFP 为准（nginx 一定是本机反代，且会覆盖该头）。

import (
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
)

// AllowInsecureNodeChannel 是否允许节点通道走明文 HTTP/WS。
func AllowInsecureNodeChannel() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ALLOW_INSECURE_NODE_CHANNEL"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// RequestIsSecure 判断请求是否来自 HTTPS。
//
// 只有「直连对端是本机回环」时才采信 X-Forwarded-Proto（面板部署形态固定为
// 本机 nginx 反代）；公网客户端即使自带 XFP: https 也不会被放行。
// 没有 XFP 的回环直连视为本地开发/单测，放行。
func RequestIsSecure(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	if xfp := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); xfp != "" {
		return strings.EqualFold(xfp, "https")
	}
	return true
}

// RequireSecureTransport 是 /api/node-api/* 的中间件。
func RequireSecureTransport() gin.HandlerFunc {
	return func(c *gin.Context) {
		if AllowInsecureNodeChannel() || RequestIsSecure(c.Request) {
			c.Next()
			return
		}
		writePHPJSON(c, http.StatusForbidden, Object{
			{Key: "code", Value: 403},
			{Key: "msg", Value: "node channel requires HTTPS"},
		})
		c.Abort()
	}
}
