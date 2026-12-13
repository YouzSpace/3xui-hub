package httpx

// Cap 服务端校验（自建 CAPTCHA，Proof-of-Work）。
//
// Cap 官方只有 JS 服务端库（@cap.js/server），没有 Go 版，也没有标准的
// HTTP 校验端点 —— 因为它把 challenge 存储和 token 校验都放在同一个进程里。
//
// 所以这里的约定是：你在自己的 Cap 服务上加一个 POST /siteverify 路由，
// 收 {"token":"..."} 回 {"success":true|false}。参考实现（Node）：
//
//	app.post('/siteverify', async (req, res) => {
//	  const { success } = await cap.validateToken(req.body.token)
//	  res.json({ success })
//	})
//
// 这条链路的价值是：Cap 服务可以部署在内网/本机，面板只通过 endpoint 调它，
// 对方的 challenge 存储和 PoW 难度都由那台服务自己管。

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// capClient 单独一个 client：Cap 一般部署在同一台机器或内网，超时给短一点。
var capClient = &http.Client{Timeout: 5 * time.Second}

type capVerifyResponse struct {
	Success bool `json:"success"`
}

// VerifyCap 调 Cap 服务的 /siteverify 校验 token。
//
// endpoint 形如 http://127.0.0.1:3000/cap（和 widget 的 data-cap-api-endpoint 同一个值）。
// 失败策略和 Turnstile 一致：token 空 → 拒；服务不可达/5xx → 默认拒绝（fail-closed），
// 只有显式设置 CAPTCHA_FAIL_OPEN=1 才放行（见 captchaFailOpen）。
func VerifyCap(endpoint, token string) (verified bool, reason string) {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return true, "cap-not-configured"
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return false, "cap-empty-token"
	}

	url := strings.TrimRight(endpoint, "/") + "/siteverify"
	body, err := json.Marshal(map[string]string{"token": token})
	if err != nil {
		return false, "cap-build-request-failed"
	}

	resp, err := capClient.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		// 服务不可达默认拒绝：否则打挂验证码服务就等于绕过人机验证。
		return captchaFailOpen(), "cap-unreachable: " + err.Error()
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 500 {
		return captchaFailOpen(), "cap-5xx"
	}

	var out capVerifyResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return captchaFailOpen(), "cap-bad-json"
	}
	if out.Success {
		return true, ""
	}
	return false, "cap-rejected"
}
