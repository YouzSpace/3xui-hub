package nodeapi

// 节点鉴权失败节流（M12）。
//
// 背景：/api/node-api/* 与 /node-ws 被全局限流显式豁免（心跳/长轮询不能被限流），
// 但未认证请求带任意非空 X-Node-Secret 时，Repo.Authenticate 会查全部 enabled 的
// xray 节点并逐个 AES 解密（O(N)），可被用来放大 CPU/DB 开销。
//
// 这里只对“鉴权失败”按来源 IP 计数：合法节点用正确 secret 永远不会被计数；
// 封禁期间在查库/解密之前直接返回 invalid。参数走环境变量，直接构造限流器，
// 不受 RATE_LIMIT_DISABLED / site_configs 的全局限流开关影响（运维关掉全局限流
// 不应该顺手关掉节点鉴权防护）。

import (
	"context"
	"os"
	"strconv"
	"strings"

	"controlhub-server/internal/httpx"
)

const (
	envNodeAuthFailPerMinute = "NODE_AUTH_FAIL_PER_MINUTE"
	envNodeAuthBanMinutes    = "NODE_AUTH_BAN_MINUTES"
	envNodeAuthMaxIPs        = "NODE_AUTH_MAX_IPS"

	defaultNodeAuthFailPerMinute = 60
	defaultNodeAuthBanMinutes    = 5
	defaultNodeAuthMaxIPs        = 20000
)

type clientIPKey struct{}

// WithClientIP 把来源 IP 写进 context（HTTP 中间件与 WS 握手入口共用）。
func WithClientIP(ctx context.Context, ip string) context.Context {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return ctx
	}
	return context.WithValue(ctx, clientIPKey{}, ip)
}

func clientIPFromContext(ctx context.Context) string {
	ip, _ := ctx.Value(clientIPKey{}).(string)
	return strings.TrimSpace(ip)
}

// newAuthFailureLimiterFromEnv 构造节点鉴权失败限流器。
//
// 可调参数（改完重启生效）：
//
//	NODE_AUTH_FAIL_PER_MINUTE  每 IP 每分钟允许的鉴权失败次数，默认 60
//	NODE_AUTH_BAN_MINUTES      连续失败触发封禁的时长（分钟），默认 5
//	NODE_AUTH_MAX_IPS          IP 表上限，默认 20000
func newAuthFailureLimiterFromEnv() *httpx.GlobalRateLimiter {
	return httpx.NewGlobalRateLimiter(httpx.GlobalRateOptions{
		PerMinute:  envPositiveIntOr(envNodeAuthFailPerMinute, defaultNodeAuthFailPerMinute),
		BanMinutes: envPositiveIntOr(envNodeAuthBanMinutes, defaultNodeAuthBanMinutes),
		MaxIPs:     envPositiveIntOr(envNodeAuthMaxIPs, defaultNodeAuthMaxIPs),
	})
}

func envPositiveIntOr(key string, def int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

// authBlocked 是查库/解密前的只读封禁预检。
func (r *Repo) authBlocked(ip string) bool {
	if r == nil || r.authLimiter == nil || ip == "" {
		return false
	}
	_, banned := r.authLimiter.Banned(ip)
	return banned
}

// noteAuthFailure 记一次鉴权失败（只在失败路径调用）。
func (r *Repo) noteAuthFailure(ip string) {
	if r == nil || r.authLimiter == nil || ip == "" {
		return
	}
	r.authLimiter.Check(ip, "node-auth", "POST")
}
