package openapi

// 对外 API 的认证中间件。
//
// 两套：
//   BearerAuth  通用 OpenAPI：Authorization: Bearer <api_key>
//   HMACAuth    独角兽协议：Dujiao-Next-Api-Key / -Timestamp / -Signature
//
// 共同的把关：对接方存在 → 启用中 → IP 白名单 → 每分钟限流。
// HMAC 那套额外做：时间戳窗口（±60s）+ 签名比对 + 防重放。

import (
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	lcrypto "controlhub-server/internal/crypto"
)

// ctxClientKey 认证通过后把对接方放进 gin.Context。
const ctxClientKey = "openapi.client"

// ctxServiceKey 让处理器能拿到 Service（日志用）。
const ctxServiceKey = "openapi.service"

// 独角兽协议的 header 名（与对方源码常量一致）。
const (
	headerDujiaoKey       = "Dujiao-Next-Api-Key"
	headerDujiaoTimestamp = "Dujiao-Next-Timestamp"
	headerDujiaoSignature = "Dujiao-Next-Signature"
	// dujiaoMaxSkew 时间戳允许的偏差（秒）
	dujiaoMaxSkew = 60
)

var (
	// ErrAuthMissing 没带凭证
	ErrAuthMissing = errors.New("missing credentials")
	// ErrAuthInvalid 凭证无效
	ErrAuthInvalid = errors.New("invalid credentials")
	// ErrAuthDisabled 对接方已停用
	ErrAuthDisabled = errors.New("client disabled")
	// ErrAuthIP IP 不在白名单
	ErrAuthIP = errors.New("ip not allowed")
	// ErrRateLimited 超出频率
	ErrRateLimited = errors.New("rate limited")
	// ErrSignature 签名不对 / 时间戳过期 / 重放
	ErrSignature = errors.New("bad signature")
)

// ServiceFrom 从 context 取 Service（处理器里打日志用）。
func ServiceFrom(c *gin.Context) *Service {
	if v, ok := c.Get(ctxServiceKey); ok {
		if svc, ok := v.(*Service); ok {
			return svc
		}
	}
	return nil
}

// ClientFrom 从 context 取认证通过的对接方。没有则返回 nil。
func ClientFrom(c *gin.Context) *Client {
	if v, ok := c.Get(ctxClientKey); ok {
		if cl, ok := v.(*Client); ok {
			return cl
		}
	}
	return nil
}

// decryptSecret 解出对接方的明文 secret。
func (s *Service) decryptSecret(client *Client) (string, error) {
	if client == nil || strings.TrimSpace(client.SecretEnc) == "" {
		return "", ErrAuthInvalid
	}
	if len(s.appKey) == 0 {
		return "", ErrAuthInvalid
	}
	plain, err := lcrypto.DecryptString(client.SecretEnc, s.appKey)
	if err != nil {
		return "", ErrAuthInvalid
	}
	return plain, nil
}

// loadClient 取对接方并做基础校验（存在 / 启用 / IP）。
func (s *Service) loadClient(ctx context.Context, key, ip, platform string) (*Client, error) {
	client, err := s.store.FindByKey(ctx, key)
	if err != nil {
		return nil, ErrAuthInvalid
	}
	if !client.Enabled() {
		return nil, ErrAuthDisabled
	}
	if !client.IPAllowed(ip) {
		return nil, ErrAuthIP
	}
	// 密钥分平台：通用 OpenAPI 的 key 不能拿去调独角兽接口（反之亦然）。
	// 这里故意和「密钥不存在」返回同一个错误，避免暴露「这个 key 属于哪个平台」。
	if platform != "" && client.Platform != platform {
		return nil, ErrAuthInvalid
	}
	return client, nil
}

// ---- 限流（进程内计数，按分钟滑窗） ----
//
// 多副本部署时各实例各算一份（实际配额会是 N 倍）。要精确就换 Redis，
// 这里先保证单实例部署够用，且不引入额外依赖。

type rateState struct {
	windowStart time.Time
	count       int
}

var (
	rateMu    sync.Mutex
	rateTable = map[uint64]*rateState{}
)

// allow 判断该对接方这一分钟还能不能调。
func (s *Service) allow(client *Client) bool {
	limit := client.RateLimit
	if limit <= 0 {
		limit = 60
	}
	now := s.now()

	rateMu.Lock()
	defer rateMu.Unlock()

	st, ok := rateTable[client.ID]
	if !ok || now.Sub(st.windowStart) >= time.Minute {
		rateTable[client.ID] = &rateState{windowStart: now, count: 1}
		return true
	}
	if st.count >= limit {
		return false
	}
	st.count++
	return true
}

// ---- 通用 OpenAPI：Bearer ----

// BearerAuth 通用 API 的认证中间件。
func (s *Service) BearerAuth(platform string) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw := strings.TrimSpace(c.GetHeader("Authorization"))
		token := ""
		if strings.HasPrefix(strings.ToLower(raw), "bearer ") {
			token = strings.TrimSpace(raw[7:])
		}
		if token == "" {
			abortJSON(c, http.StatusUnauthorized, "missing_credentials", "缺少 Authorization: Bearer <api_key>")
			return
		}

		client, err := s.loadClient(c.Request.Context(), token, c.ClientIP(), platform)
		if err != nil {
			s.abortAuth(c, err)
			return
		}
		if !s.allow(client) {
			abortJSON(c, http.StatusTooManyRequests, "rate_limited", "调用过于频繁")
			return
		}
		s.store.TouchLastCalled(c.Request.Context(), client.ID)
		c.Set(ctxServiceKey, s)
		c.Set(ctxClientKey, client)
		c.Next()
	}
}

// ---- 独角兽协议：HMAC ----

// HMACAuth 独角兽上游协议的认证中间件。
//
// 签名串："{method}\n{path}\n{timestamp}\n{md5(body)}"
// 其中 path 只取 URL 的路径部分，**不含 query**（对方实现就是这么截的）。
func (s *Service) HMACAuth(platform string) gin.HandlerFunc {
	return func(c *gin.Context) {
		key := strings.TrimSpace(c.GetHeader(headerDujiaoKey))
		tsRaw := strings.TrimSpace(c.GetHeader(headerDujiaoTimestamp))
		sig := strings.TrimSpace(c.GetHeader(headerDujiaoSignature))
		if key == "" || tsRaw == "" || sig == "" {
			abortJSON(c, http.StatusUnauthorized, "missing_credentials",
				"缺少 Dujiao-Next-Api-Key / -Timestamp / -Signature")
			return
		}

		ts, err := strconv.ParseInt(tsRaw, 10, 64)
		if err != nil {
			abortJSON(c, http.StatusUnauthorized, "bad_timestamp", "时间戳格式不正确")
			return
		}
		now := s.now().Unix()
		if now-ts > dujiaoMaxSkew || ts-now > dujiaoMaxSkew {
			abortJSON(c, http.StatusUnauthorized, "timestamp_expired", "时间戳超出允许范围，请校准服务器时间")
			return
		}

		client, err := s.loadClient(c.Request.Context(), key, c.ClientIP(), platform)
		if err != nil {
			s.abortAuth(c, err)
			return
		}
		if !s.allow(client) {
			abortJSON(c, http.StatusTooManyRequests, "rate_limited", "调用过于频繁")
			return
		}

		secret, err := s.decryptSecret(client)
		if err != nil {
			abortJSON(c, http.StatusUnauthorized, "invalid_credentials", "凭证无效")
			return
		}

		body, err := io.ReadAll(io.LimitReader(c.Request.Body, 4<<20))
		if err != nil {
			abortJSON(c, http.StatusBadRequest, "bad_body", "读取请求体失败")
			return
		}
		// 读完要把 body 放回去，后面的处理器还要用
		c.Request.Body = io.NopCloser(strings.NewReader(string(body)))

		expected := dujiaoSign(secret, c.Request.Method, c.Request.URL.Path, ts, body)
		if subtle.ConstantTimeCompare([]byte(expected), []byte(sig)) != 1 {
			abortJSON(c, http.StatusUnauthorized, "bad_signature", "签名校验失败")
			return
		}
		// 同一个签名短时间内重复 = 客户端并发，claimSignature 内部放行；
		// 隔一段时间再出现才按重放拒绝。
		if !claimSignature(sig, s.now()) {
			abortJSON(c, http.StatusUnauthorized, "replayed", "该请求已处理过")
			return
		}

		s.store.TouchLastCalled(c.Request.Context(), client.ID)
		c.Set(ctxServiceKey, s)
		c.Set(ctxClientKey, client)
		c.Next()
	}
}

// dujiaoSign 生成签名，与对方 signer.go 逐字一致。
func dujiaoSign(secret, method, path string, timestamp int64, body []byte) string {
	sum := md5.Sum(body)
	bodyMD5 := hex.EncodeToString(sum[:])
	signString := method + "\n" + path + "\n" + strconv.FormatInt(timestamp, 10) + "\n" + bodyMD5
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(signString))
	return hex.EncodeToString(mac.Sum(nil))
}

// 防重放：签名 → 首次出现时间。
var (
	sigMu     sync.Mutex
	sigTable  = map[string]time.Time{}
	lastSweep time.Time
)

func claimSignature(sig string, now time.Time) bool {
	sigMu.Lock()
	defer sigMu.Unlock()

	if now.Sub(lastSweep) > time.Minute {
		for k, at := range sigTable {
			if now.Sub(at) > 2*dujiaoMaxSkew*time.Second {
				delete(sigTable, k)
			}
		}
		lastSweep = now
	}
	if at, used := sigTable[sig]; used {
		// 同一秒内的重复签名是客户端的并发请求（对方刷新列表时会对同一个
		// 接口并发发起两次，时间戳精度到秒 → 签名完全相同），不能当成重放拒掉。
		// 真正的重放由 timestamp 窗口 + 下单幂等键（api_order_no）兜底。
		if now.Sub(at) < 2*time.Second {
			return true
		}
		return false
	}
	sigTable[sig] = now
	return true
}

// abortAuth 把认证错误翻译成 HTTP 响应。
func (s *Service) abortAuth(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrAuthDisabled):
		abortJSON(c, http.StatusForbidden, "client_disabled", "该对接方已停用")
	case errors.Is(err, ErrAuthIP):
		abortJSON(c, http.StatusForbidden, "ip_not_allowed", "来源 IP 不在白名单")
	default:
		abortJSON(c, http.StatusUnauthorized, "invalid_credentials", "凭证无效")
	}
}

// abortJSON 通用错误响应（裸 JSON，两个协议层共用）。
func abortJSON(c *gin.Context, status int, code, msg string) {
	c.AbortWithStatusJSON(status, gin.H{
		"ok":            false,
		"error_code":    code,
		"error_message": msg,
	})
}

// writeJSON 成功响应（裸 JSON）。
func writeJSON(c *gin.Context, v any) {
	c.JSON(http.StatusOK, v)
}

// decodeBody 解析请求体到 v，失败时直接回 400。
func decodeBody(c *gin.Context, v any) bool {
	if err := json.NewDecoder(c.Request.Body).Decode(v); err != nil {
		abortJSON(c, http.StatusBadRequest, "bad_body", "请求体不是合法 JSON")
		return false
	}
	return true
}
