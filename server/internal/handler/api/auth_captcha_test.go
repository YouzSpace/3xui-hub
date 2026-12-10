package api

// 登录两端点的人机验证门（Issue #187 不足 7，最轻档）。
//
// 覆盖验收 11 / 12：
//  1. 未配置 provider：POST /api/login、/api/login-email 行为与升级前完全一致；
//  2. 配置了 altcha：不带 payload → 400「请先完成人机验证」；
//  3. 带有效 altcha payload → 门放行，走原有登录判定。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	altcha "github.com/altcha-org/altcha-lib-go/v2"

	lcrypto "controlhub-server/internal/crypto"
	"controlhub-server/internal/config"
	"controlhub-server/internal/httpx"
)

// captchaStore 在 rlStore 上补 UserByEmail（邮箱登录要查用户）。
type captchaStore struct {
	rlStore
}

func (s *captchaStore) UserByEmail(context.Context, string) (*User, error) { return nil, nil }

// newCaptchaFixture 构造 handler（统一包 captchaStore：邮箱登录要 UserByEmail）。
// provider 为空 = 未配置（门放行）；"altcha" = 配置了可用 provider（secret 加密落 site_configs）。
func newCaptchaFixture(t *testing.T, provider string) *rlFixture {
	t.Helper()
	f := newRLFixture(t, nil)
	store := &captchaStore{rlStore{cfg: map[string]string{}}}
	if provider != "" {
		appKey := []byte("0123456789abcdef0123456789abcdef")
		enc, err := lcrypto.EncryptString("test-altcha-hmac-key", appKey)
		if err != nil {
			t.Fatalf("加密 altcha key 失败: %v", err)
		}
		f.h.cfg = &config.Config{AppKey: appKey}
		store.cfg = map[string]string{
			"captcha_provider": provider,
			"altcha_hmac_key":  enc,
		}
	}
	f.h.store = store
	return f
}

// solveALTCHA 直接用 altcha 库解一个最小难度的挑战（8bit 前缀、cost=1，测试专用），
// 生成可过 VerifyALTCHA 的 payload。
func solveALTCHA(t *testing.T, hmacKey string) string {
	t.Helper()
	ch, err := altcha.CreateChallenge(altcha.CreateChallengeOptions{
		Algorithm:           httpx.ALTCHAAlgorithm,
		Cost:                1,
		DeriveKey:           altcha.DeriveKeyPBKDF2(),
		HMACSignatureSecret: hmacKey,
		KeyLength:           32,
		KeyPrefix:           "00",
	})
	if err != nil {
		t.Fatalf("生成挑战失败: %v", err)
	}
	sol, err := altcha.SolveChallenge(altcha.SolveChallengeOptions{
		Challenge: ch, DeriveKey: altcha.DeriveKeyPBKDF2(), Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("解挑战失败: %v", err)
	}
	raw, err := json.Marshal(altcha.Payload{Challenge: ch, Solution: *sol})
	if err != nil {
		t.Fatalf("序列化 payload 失败: %v", err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

// bodyCode 取响应信封里的业务 code。
func bodyCode(t *testing.T, rec *httptest.ResponseRecorder) float64 {
	t.Helper()
	var parsed map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("响应不是 JSON: %s", rec.Body.String())
	}
	c, _ := parsed["code"].(float64)
	return c
}

// 验收 11：未配置 provider 时，两个登录端点行为与升级前完全一致。
func TestLoginCaptchaGateNotConfigured(t *testing.T) {
	f := newCaptchaFixture(t, "")

	if rec := doPOST(f.h.handleLogin, "/api/login", "198.51.100.7", `{"token":"nope"}`); bodyCode(t, rec) != 401 {
		t.Fatalf("未配置 provider 时 token 登录应照常返回 token 无效(401)，得到 %s", rec.Body.String())
	}
	if rec := doPOST(f.h.handleLoginEmail, "/api/login-email", "198.51.100.7", `{"email":"a@b.co","password":"wrong"}`); bodyCode(t, rec) != 401 {
		t.Fatalf("未配置 provider 时邮箱登录应照常返回 401，得到 %s", rec.Body.String())
	}
}

// 验收 12 上半：配置了 provider 后不带 payload → 拒绝（400「请先完成人机验证」）。
func TestLoginCaptchaGateRejectsEmptyPayload(t *testing.T) {
	f := newCaptchaFixture(t, "altcha")

	if rec := doPOST(f.h.handleLogin, "/api/login", "198.51.100.7", `{"token":"nope"}`); bodyCode(t, rec) != 400 {
		t.Fatalf("token 登录不带 payload 应被门拒（400），得到 %s", rec.Body.String())
	}
	if rec := doPOST(f.h.handleLoginEmail, "/api/login-email", "198.51.100.7", `{"email":"a@b.co","password":"wrong"}`); bodyCode(t, rec) != 400 {
		t.Fatalf("邮箱登录不带 payload 应被门拒（400），得到 %s", rec.Body.String())
	}
}

// 验收 12 下半：带有效 payload → 门放行，走原有登录判定。
func TestLoginCaptchaGateValidPayload(t *testing.T) {
	f := newCaptchaFixture(t, "altcha")
	payload := solveALTCHA(t, "test-altcha-hmac-key")

	body := `{"token":"nope","turnstile_token":"` + payload + `"}`
	if rec := doPOST(f.h.handleLogin, "/api/login", "198.51.100.7", body); bodyCode(t, rec) != 401 {
		t.Fatalf("带有效 payload 应过门走到 token 无效(401)，得到 %s", rec.Body.String())
	}
	// payload 一次性（防重放）：两个端点各解一个独立挑战。
	body = `{"email":"a@b.co","password":"wrong","turnstile_token":"` + solveALTCHA(t, "test-altcha-hmac-key") + `"}`
	if rec := doPOST(f.h.handleLoginEmail, "/api/login-email", "198.51.100.7", body); bodyCode(t, rec) != 401 {
		t.Fatalf("带有效 payload 应过门走到邮箱或密码错误(401)，得到 %s", rec.Body.String())
	}
}

// 必填校验仍排在人机验证之前：缺 token 的 400 文案不变。
func TestLoginCaptchaGateOrder(t *testing.T) {
	f := newCaptchaFixture(t, "altcha")
	if rec := doPOST(f.h.handleLogin, "/api/login", "198.51.100.7", `{}`); bodyCode(t, rec) != 400 {
		t.Fatalf("缺 token 应先回 token 必填(400)，得到 %s", rec.Body.String())
	}
}
