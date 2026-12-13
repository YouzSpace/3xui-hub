package openapi

// 开通完成后通知下游。
//
// 对方下单时会传 callback_url，我们事后 POST 一个结果过去。它是尽力而为：
// 失败只记日志，下游照样可以轮询 GET /orders/{id} 拿到同样的内容。
//
// 关键细节：签名用的 path **固定**是 /api/v1/upstream/callback，
// 与你实际的 callback 地址无关（对方实现里写死的常量）。不按这个算，验签必挂。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"controlhub-server/internal/httpx"
)

// dujiaoCallbackPath 回调签名固定路径。
const dujiaoCallbackPath = "/api/v1/upstream/callback"

// validateCallbackURL 校验回调地址，防止 SSRF。
//
// 对接方可以自己填 callback_url，我们又是主动发起请求的一方——不拦的话
// 它能让我们去探测内网服务（MySQL/Redis）或云厂商 metadata。
// 只允许公网 http(s)，回环/私有/链路本地/未指定地址一律拒绝。
// 域名解析到内网的情况由 callbackClient 的 dial 期拦截兜底。
func validateCallbackURL(raw string) error {
	if raw == "" {
		return fmt.Errorf("回调地址为空")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("地址格式不合法: %w", err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("只允许 http/https，实际 %s", scheme)
	}
	host := parsed.Hostname()
	if host == "" {
		return fmt.Errorf("缺少主机名")
	}
	if httpx.IsBlockedHost(host) {
		return fmt.Errorf("不允许指向内网/保留地址 %s", host)
	}
	return nil
}

// callbackClient 回调专用：超时短，避免下游挂了把 goroutine 拖死。
// Transport 在 dial 期拦截内网；最多跟随 2 次重定向（via 达到 3 即拒绝），
// 且每跳都重新校验目标地址。
var callbackClient = newCallbackClient()

func newCallbackClient() *http.Client {
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: httpx.NewSafeTransport(),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// via 是已经发出的请求；达到 3 说明已经跳了 2 次，不再继续。
			if len(via) >= 3 {
				return fmt.Errorf("重定向次数过多")
			}
			if err := validateCallbackURL(req.URL.String()); err != nil {
				return fmt.Errorf("重定向地址不合法: %w", err)
			}
			return nil
		},
	}
}

// notifyDownstream 异步把开通结果推给下游。
func (s *Service) notifyDownstream(client *Client, callbackURL string, res *CreateOrderResult) {
	if client == nil || res == nil || res.Order == nil {
		return
	}
	url := strings.TrimSpace(callbackURL)
	if err := validateCallbackURL(url); err != nil {
		s.logger.Printf("openapi: 回调地址不合法，已跳过 client=%d url=%q err=%v", client.ID, url, err)
		return
	}

	secret, err := s.decryptSecret(client)
	if err != nil {
		s.logger.Printf("openapi: 回调签名失败（secret 解不出）client=%d", client.ID)
		return
	}

	payload := map[string]any{
		"ok": true,
		// 对方回调处理按 downstream_order_no 找采购单，缺这个字段整条回调会被静默丢弃。
		"downstream_order_no": res.Order.ApiOrderNo,
		"order_id":            res.Order.ID,
		"order_no":            res.Order.OrderNo,
		"status":              "delivered",
		"amount":              centsToDecimal(res.Order.Amount),
		"currency":            res.Order.Currency,
	}
	if d := res.Delivery; d != nil {
		// delivery 是给对方自定义展示用的；fulfillment 才是它落库/回填的正式字段。
		payload["delivery"] = map[string]any{
			"email":            d.Email,
			"password":         d.Password,
			"login_url":        d.LoginURL,
			"subscription_url": d.SubscriptionURL,
			"expired_at":       d.ExpiredAt,
			"is_new_user":      d.IsNewUser,
		}
		payload["fulfillment"] = map[string]any{
			"type":    "auto",
			"status":  "delivered",
			"payload": buildDeliveryPayload(d),
			"delivery_data": map[string]any{
				"email":            d.Email,
				"login_url":        d.LoginURL,
				"subscription_url": d.SubscriptionURL,
				"expired_at":       d.ExpiredAt,
				"is_new_user":      d.IsNewUser,
			},
		}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return
	}

	apiKey := client.APIKey
	orderNo := res.Order.OrderNo

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()

		ts := time.Now().Unix()
		sig := dujiaoSign(secret, http.MethodPost, dujiaoCallbackPath, ts, body)

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			s.logger.Printf("openapi: 构建回调请求失败 order=%s url=%s err=%v", orderNo, url, err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(headerDujiaoKey, apiKey)
		req.Header.Set(headerDujiaoTimestamp, strconv.FormatInt(ts, 10))
		req.Header.Set(headerDujiaoSignature, sig)

		resp, err := callbackClient.Do(req)
		if err != nil {
			s.logger.Printf("openapi: 回调发送失败 order=%s url=%s err=%v", orderNo, url, err)
			return
		}
		defer resp.Body.Close()
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		if resp.StatusCode >= 300 {
			s.logger.Printf("openapi: 回调返回非 2xx order=%s url=%s status=%d body=%s",
				orderNo, url, resp.StatusCode, string(respBody))
			return
		}
		// 对方处理失败也返回 HTTP 200，靠 body 里的 ok 区分，不能只看状态码。
		var cbResp struct {
			OK      bool   `json:"ok"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(respBody, &cbResp)
		if !cbResp.OK {
			s.logger.Printf("openapi: 回调被对方拒绝 order=%s url=%s body=%s",
				orderNo, url, string(respBody))
			return
		}
		s.logger.Printf("openapi: 回调成功 order=%s url=%s", orderNo, url)
	}()
}

// siteTitle 取站点名（ping 里回报给下游）。
func (s *Service) siteTitle(ctx context.Context) string {
	var v string
	if err := s.db.QueryRowContext(ctx,
		"SELECT value FROM site_configs WHERE `key` = 'site_title' LIMIT 1").Scan(&v); err != nil {
		return ""
	}
	return strings.TrimSpace(v)
}
