package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// registerExistsStore 在 rateStore 基础上让 EmailExists 返回「已存在」。
type registerExistsStore struct {
	rateStore
}

func (s *registerExistsStore) EmailExists(context.Context, string) (bool, error) {
	return true, nil
}

func TestRegister_ExistingEmailReturnsGenericSuccess(t *testing.T) {
	oldDelay := registerExistingEmailDelay
	registerExistingEmailDelay = time.Millisecond
	defer func() { registerExistingEmailDelay = oldDelay }()

	cfg := map[string]string{
		"register_email_verify":   "1",
		"rate_code_interval":      "0",
		"rate_code_per_day":       "1000",
		"rate_code_ip_hourly":     "1000",
		"rate_register_ip_hourly": "1000",
	}
	f := newRateFixtureWith(t, cfg)
	f.h.store = &registerExistsStore{rateStore: rateStore{cfg: cfg}}
	email := "taken@qq.com"
	if err := f.h.cache.Put(context.Background(), emailVerifyKey(email), "123456", 5*time.Minute); err != nil {
		t.Fatalf("写验证码缓存失败: %v", err)
	}

	_, out := postJSONTo(t, f.h.handleRegister, "/api/register",
		`{"email":"taken@qq.com","password":"pw123456","email_code":"123456"}`,
		"198.51.100.88")

	if code, _ := out["code"].(float64); code != 0 {
		t.Fatalf("已存在邮箱应返回通用成功响应 code=0，实际 %v", out)
	}
	if msg, _ := out["msg"].(string); msg != msgRegisterGeneric {
		t.Fatalf("已存在邮箱应返回通用文案 %q，实际 %q", msgRegisterGeneric, msg)
	}
	if strings.Contains(out["msg"].(string), "已注册") {
		t.Fatalf("不得泄露邮箱已注册：%v", out)
	}
	if out["data"] != nil {
		t.Fatalf("通用响应 data 应为 null，实际 %v", out["data"])
	}
}

func TestEmailVerifySend_HidesSMTPErrorFromCaller(t *testing.T) {
	st := &auditStore{cfg: map[string]string{
		"register_email_verify": "1",
		"smtp_host":             "smtp.internal.example.com:2525",
		"rate_code_interval":    "0",
		"rate_code_per_day":     "1000",
		"rate_code_ip_hourly":   "1000",
	}}
	h := newAuditHandler(t, st)
	h.cache = newMemCache(h.now)
	h.limiter = newRateLimiter(h.cache)
	h.limiter.now = h.now
	h.sharedExits = newSharedExitDetector(h.logger, h.now)
	h.mailer = &auditMailer{err: errors.New("dial tcp smtp.internal.example.com:2525: auth failed")}

	_, out := postJSONTo(t, h.handleEmailVerifySend, "/api/email-verify/send",
		`{"email":"fail@qq.com"}`, "203.0.113.12")

	msg, _ := out["msg"].(string)
	if msg != "发送失败，请稍后重试" {
		t.Fatalf("对外应回通用失败文案，实际 %q", msg)
	}
	if strings.Contains(msg, "smtp.internal") || strings.Contains(msg, "auth failed") {
		t.Fatalf("响应泄露了 SMTP 原始错误: %q", msg)
	}
}
