package api

// 用户端「人机验证按入口开关」的单测（T3）。
//
// 与管理端 captcha_scope_test.go 同口径，覆盖验收要求的三条：
//   - 开关关 / 空 → 放行（即使 provider 配齐）
//   - 开关开且未配 provider → 放行
//   - 开关开且有 provider → 必须校验（空 payload 拒）
//
// 变异锚点：删掉 turnstile_gate.go 里的 `values[scopeKey] != "1"` 判定，
// TestUserCaptchaScopeOffPassesEvenWithProvider 与 TestUserCaptchaScopeMissingPasses 必须变红；
// 删掉 `provider == ""` 的判定，TestUserCaptchaScopeOnWithoutProviderPasses 必须变红。
//
// 三个入口各测一遍：Token 登录、邮箱密码登录、发验证码；
// 找回密码发码口单独测一次「开关关时正常走到防枚举分支」。

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"controlhub-server/internal/config"
	lcrypto "controlhub-server/internal/crypto"
	"controlhub-server/internal/handler/admin"
)

// 6 个开关键在 api 包里的别名（admin 包导出的是常量，这里只是让用例读起来短）。
const (
	adminCaptchaOnUserTokenLogin = admin.CaptchaOnUserTokenLogin
	adminCaptchaOnUserEmailLogin = admin.CaptchaOnUserEmailLogin
	adminCaptchaOnSendCode       = admin.CaptchaOnSendCode
	adminCaptchaOnForgotPassword = admin.CaptchaOnForgotPassword
	adminCaptchaOnRegister       = admin.CaptchaOnRegister
)

// apiTestAppKey 是 32 字节 AES-256 key（crypto.EncryptString 要求）。
var apiTestAppKey = []byte("api-captcha-unit-test-app-key-32")

// encAltchaKeyForAPITest 把 altcha 明文密钥加密成 site_configs 里的密文。
func encAltchaKeyForAPITest(t *testing.T) string {
	t.Helper()
	enc, err := lcrypto.EncryptString("unit-test-hmac-key", apiTestAppKey)
	if err != nil {
		t.Fatalf("加密 altcha key 失败: %v", err)
	}
	return enc
}

// userScopeStore 只实现 SiteConfigMany（可选写）：其余 Store 方法被调用即 panic，
// 这样「gate 放行后走到业务分支」的用例不会静默依赖未实现的方法。
type userScopeStore struct {
	Store
	cfg map[string]string
	// createUserCalls 记录「gate 放行后真的走到建号」的次数（注册口用例的判据）。
	createUserCalls int
}

func (s *userScopeStore) SiteConfigMany(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := s.cfg[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

// UserByToken 让 Token 登录在放行后走到「token 无效」。
func (s *userScopeStore) UserByToken(context.Context, string) (*User, error) { return nil, nil }

// UserByEmail 让邮箱登录在放行后走到「邮箱或密码错误」。
func (s *userScopeStore) UserByEmail(context.Context, string) (*User, error) { return nil, nil }

// EmailExists 让找回密码发码在放行后走到「未注册」的防枚举分支。
func (s *userScopeStore) EmailExists(context.Context, string) (bool, error) { return false, nil }

// CreateUser 让注册在通过人机验证后立刻以「服务器错误」收尾：
// 用例只关心 gate 有没有拦，不关心建号链路（那是 auth 包自己的用例）。
func (s *userScopeStore) CreateUser(context.Context, CreateUserInput) (*User, error) {
	s.createUserCalls++
	return nil, errTestStop
}

var errTestStop = &testStopError{}

type testStopError struct{}

func (*testStopError) Error() string { return "test: stop after captcha gate" }

// userScopeFixture 是带开关配置的最小 handler。
type userScopeFixture struct {
	h  *Handler
	st *userScopeStore
}

func newUserScopeFixture(t *testing.T, cfg map[string]string) *userScopeFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	clock := &fakeRateClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	st := &userScopeStore{cfg: cfg}
	h := &Handler{
		store:       st,
		cache:       newMemCache(clock.now),
		limiter:     newRateLimiter(newMemCache(clock.now)),
		sharedExits: newSharedExitDetector(log.New(io.Discard, "", 0), clock.now),
		logger:      log.New(io.Discard, "", 0),
		now:         clock.now,
		cfg:         &config.Config{AppKey: apiTestAppKey},
	}
	h.limiter.now = clock.now
	return &userScopeFixture{h: h, st: st}
}

// altchaGateConfig 是「provider 配齐」的最小配置。用户端密钥走 cfg.AppKey 解密，
// 这里把明文加密后的密文放进 site_configs，并给 Handler 配上同一把 key。
func altchaGateConfig(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"captcha_provider": "altcha",
		// 空签名 payload 会被 VerifyALTCHA 直接拒；密钥解不出来会走「配置不全放行」，
		// 那条由 TestUserCaptchaScopeOnWithoutProviderPasses 覆盖，这里要的是真拒绝。
		"altcha_hmac_key": encAltchaKeyForAPITest(t),
	}
}

// fetchBody 发一次 POST JSON，返回 HTTP 状态码与响应信封的 msg。
//
// 信封是 phpEncode 出来的（中文按 \uXXXX 转义），直接对原始字符串做包含判断
// 会永远匹配不上 —— 这里解一层 JSON 再返回。
func fetchBody(t *testing.T, h gin.HandlerFunc, path, ip, body string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	engine := gin.New()
	engine.POST(path, h)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = ip + ":40000"
	engine.ServeHTTP(rec, req)
	var out struct {
		Msg string `json:"msg"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是合法 JSON: %v\n%s", err, rec.Body.String())
	}
	return rec.Code, out.Msg
}

// ---- Token 登录口 ----

func TestUserCaptchaScopeOffPassesEvenWithProvider(t *testing.T) {
	cfg := altchaGateConfig(t)
	cfg[adminCaptchaOnUserTokenLogin] = "0"
	f := newUserScopeFixture(t, cfg)
	_, body := fetchBody(t, f.h.handleLogin, "/api/login", "198.51.100.7", `{"token":"nope"}`)
	if strings.Contains(body, "请先完成人机验证") {
		t.Fatalf("开关关时不应校验人机验证，实际 %s", body)
	}
	if !strings.Contains(body, "token 无效") && !strings.Contains(body, "用户不存在") {
		t.Fatalf("应走到 token 校验分支，实际 %s", body)
	}
}

// 开关键缺省（空）同样按关闭处理：库里已有别的入口开关，说明不是升级前的旧库。
func TestUserCaptchaScopeMissingPasses(t *testing.T) {
	cfg := altchaGateConfig(t)
	cfg[adminCaptchaOnRegister] = "1"
	f := newUserScopeFixture(t, cfg)
	_, body := fetchBody(t, f.h.handleLogin, "/api/login", "198.51.100.7", `{"token":"nope"}`)
	if strings.Contains(body, "请先完成人机验证") {
		t.Fatalf("开关缺省时应放行，实际 %s", body)
	}
}

func TestUserCaptchaScopeOnWithProviderMustVerify(t *testing.T) {
	cfg := altchaGateConfig(t)
	cfg[adminCaptchaOnUserTokenLogin] = "1"
	f := newUserScopeFixture(t, cfg)
	_, body := fetchBody(t, f.h.handleLogin, "/api/login", "198.51.100.7", `{"token":"nope"}`)
	if !strings.Contains(body, "请先完成人机验证") {
		t.Fatalf("开关开且有 provider 应要求人机验证，实际 %s", body)
	}
}

func TestUserCaptchaScopeOnWithoutProviderPasses(t *testing.T) {
	f := newUserScopeFixture(t, map[string]string{
		"captcha_provider":            "",
		adminCaptchaOnUserTokenLogin: "1",
	})
	_, body := fetchBody(t, f.h.handleLogin, "/api/login", "198.51.100.7", `{"token":"nope"}`)
	if strings.Contains(body, "请先完成人机验证") {
		t.Fatalf("开关开但未配 provider 应放行，实际 %s", body)
	}
}

// ---- 注册口（图形码模式：没传 turnstile_token 时必须按开关校验）----

func TestUserCaptchaScopeAppliesToRegister(t *testing.T) {
	cases := []struct {
		name      string
		scopeVal  string
		wantGuard bool
	}{
		{"开关关：放行", "0", false},
		{"开关开且有 provider：拦截", "1", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := altchaGateConfig(t)
			cfg[adminCaptchaOnRegister] = tc.scopeVal
			f := newUserScopeFixture(t, cfg)
			// 图形码缺省 → 若 gate 放行，会停在「图形码校验」之前/之后；
			// 判据用「是否建号」而不是某条文案：放行就一定走到 CreateUser。
			_, body := fetchBody(t, f.h.handleRegister, "/api/register",
				"198.51.100.11", `{"email":"a@example.com","password":"secret123"}`)
			got := strings.Contains(body, "请先完成人机验证")
			if got != tc.wantGuard {
				t.Fatalf("wantGuard=%v 实际 %s", tc.wantGuard, body)
			}
			reachedCreate := f.st.createUserCalls == 1
			if reachedCreate == tc.wantGuard {
				t.Fatalf("wantGuard=%v 但 createUserCalls=%d（放行应=1，拦截应=0）",
					tc.wantGuard, f.st.createUserCalls)
			}
		})
	}
}

// 注册口传了 turnstile_token（邮箱验证模式常见）时，即使邮箱模式也要按开关校验 ——
// 不能「只收不用」。开关关则不校验。
func TestUserCaptchaScopeRegisterWithTokenPayload(t *testing.T) {
	cfg := altchaGateConfig(t)
	cfg[adminCaptchaOnRegister] = "1"
	cfg["register_email_verify"] = "1"
	f := newUserScopeFixture(t, cfg)
	_, body := fetchBody(t, f.h.handleRegister, "/api/register",
		"198.51.100.12", `{"email":"a@example.com","password":"secret123","email_code":"123456","turnstile_token":"bad"}`)
	if !strings.Contains(body, "请先完成人机验证") {
		t.Fatalf("传了 payload 就必须校验，实际 %s", body)
	}
}

// ---- 邮箱密码登录口 ----

func TestUserCaptchaScopeAppliesToEmailLogin(t *testing.T) {
	cases := []struct {
		name      string
		scopeVal  string
		wantGuard bool
	}{
		{"开关关：放行", "0", false},
		{"开关开且有 provider：拦截", "1", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := altchaGateConfig(t)
			cfg[adminCaptchaOnUserEmailLogin] = tc.scopeVal
			f := newUserScopeFixture(t, cfg)
			_, body := fetchBody(t, f.h.handleLoginEmail, "/api/login-email",
				"198.51.100.8", `{"email":"a@example.com","password":"x"}`)
			got := strings.Contains(body, "请先完成人机验证")
			if got != tc.wantGuard {
				t.Fatalf("wantGuard=%v 实际 %s", tc.wantGuard, body)
			}
			if !tc.wantGuard && !strings.Contains(body, "邮箱或密码错误") {
				t.Fatalf("放行后应走到密码校验（统一文案），实际 %s", body)
			}
		})
	}
}

// ---- 发送邮箱验证码口 ----

func TestUserCaptchaScopeAppliesToSendCode(t *testing.T) {
	cases := []struct {
		name      string
		scopeVal  string
		wantGuard bool
	}{
		{"开关关：放行", "0", false},
		{"开关开且有 provider：拦截", "1", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := altchaGateConfig(t)
			cfg[adminCaptchaOnSendCode] = tc.scopeVal
			f := newUserScopeFixture(t, cfg)
			_, body := fetchBody(t, f.h.handleEmailVerifySend, "/api/email-verify/send",
				"198.51.100.9", `{"email":"a@example.com"}`)
			got := strings.Contains(body, "请先完成人机验证")
			if got != tc.wantGuard {
				t.Fatalf("wantGuard=%v 实际 %s", tc.wantGuard, body)
			}
			if !tc.wantGuard && !strings.Contains(body, "未启用邮箱验证") {
				t.Fatalf("放行后应走到「未启用邮箱验证」分支，实际 %s", body)
			}
		})
	}
}

// ---- 找回密码发码口 ----

// 开关关：不拦，走到「未注册也返回已发送」的防枚举分支。
func TestUserCaptchaScopeOnForgotPasswordGuardsSend(t *testing.T) {
	cfg := altchaGateConfig(t)
	cfg[adminCaptchaOnForgotPassword] = "1"
	f := newUserScopeFixture(t, cfg)
	_, body := fetchBody(t, f.h.handlePasswordResetSend, "/api/password-reset/send",
		"198.51.100.10", `{"email":"a@example.com"}`)
	if !strings.Contains(body, "请先完成人机验证") {
		t.Fatalf("找回密码开关开且有 provider 应拦截，实际 %s", body)
	}
}

func TestUserCaptchaScopeOffForgotPasswordReachesResetBranch(t *testing.T) {
	cfg := altchaGateConfig(t)
	cfg[adminCaptchaOnForgotPassword] = "0"
	f := newUserScopeFixture(t, cfg)
	_, body := fetchBody(t, f.h.handlePasswordResetSend, "/api/password-reset/send",
		"198.51.100.10", `{"email":"a@example.com"}`)
	if strings.Contains(body, "请先完成人机验证") {
		t.Fatalf("开关关不应校验人机验证，实际 %s", body)
	}
	if !strings.Contains(body, "验证码已发送") {
		t.Fatalf("应走到防枚举后的统一响应，实际 %s", body)
	}
}
