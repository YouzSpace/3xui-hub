package httpx

// Cloudflare Turnstile 人机验证。
//
// 流程：前端挂 widget 拿到 token → 随请求发到后端 → 后端拿 secret + token
// 去 CF 的 siteverify 接口换结果。token 一次性，5 分钟过期。
//
// 失败策略（默认 fail-closed）：
//   - token 为空 → 直接拒绝（没验证就是没验证）
//   - CF 接口超时 / 5xx / 网络错误 / 响应无法解析 → 拒绝
//     否则攻击者只要把验证码服务打挂，就能让所有人绕过人机验证。
//   - CF 明确返回 success=false → 拒绝（token 伪造/过期/复用）
//
// 如果部署方宁可「CF 挂了也要能登录」，显式设置 CAPTCHA_FAIL_OPEN=1 恢复旧的放行行为。

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// TurnstileVerifyURL 是 CF 的校验端点。测试里可以替换成 httptest 的地址。
var TurnstileVerifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"

// turnstileClient 单独一个 client：超时要短，不能让登录请求卡在一个慢接口上。
var turnstileClient = &http.Client{Timeout: 5 * time.Second}

type turnstileResponse struct {
	Success    bool     `json:"success"`
	ErrorCodes []string `json:"error-codes"`
}

// VerifyTurnstile 校验前端拿到的 token。
//
// 返回值 verified 表示「可以放行」，reason 只用于日志排查。
// 没配 secret（功能未启用）时调用方就不该调这个函数，这里再兜一层：返回 true。
func VerifyTurnstile(secret, token, remoteIP string) (verified bool, reason string) {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return true, "not-configured"
	}

	token = strings.TrimSpace(token)
	if token == "" {
		return false, "empty-token"
	}

	form := url.Values{}
	form.Set("secret", secret)
	form.Set("response", token)
	if remoteIP != "" {
		form.Set("remoteip", remoteIP)
	}

	resp, err := turnstileClient.PostForm(TurnstileVerifyURL, form)
	if err != nil {
		// CF 不可达默认拒绝，理由见文件头。
		return captchaFailOpen(), "siteverify-unreachable: " + err.Error()
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 500 {
		return captchaFailOpen(), "siteverify-5xx"
	}

	var out turnstileResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return captchaFailOpen(), "siteverify-bad-json"
	}

	if out.Success {
		return true, ""
	}
	if len(out.ErrorCodes) > 0 {
		return false, strings.Join(out.ErrorCodes, ",")
	}
	return false, "rejected"
}

// ConfigBool 把 site_configs 里的开关值归一化。
// 后台表单可能存成 '1' / 'true' / 'on' / 'yes'，历史数据三种都有。
func ConfigBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

// captchaFailOpen 决定验证码服务自身故障（不可达 / 5xx / 响应解析失败）时是否放行。
//
// 默认 false（fail-closed）：验证码配置了就必须验证成功才放行，不能靠打挂验证码服务绕过。
// 外部服务偶发不可用是事实，但把「可用性」建立在一段可以被任何人压垮的网络调用上，
// 等于给人机验证留了一个开关。极端部署（内网 Cap 服务不稳定）可显式设置
// CAPTCHA_FAIL_OPEN=1 恢复旧行为，风险与取舍由运维承担。
func captchaFailOpen() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CAPTCHA_FAIL_OPEN"))) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}
