package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"controlhub-server/internal/httpx"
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

	var auditNote, auditActor string
	var auditAfterResponse bool
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST("/api/register", func(c *gin.Context) {
		f.h.handleRegister(c)
		if v, ok := c.Get(httpx.OpLogErrorKey); ok {
			auditNote, _ = v.(string)
		}
		if v, ok := c.Get("oplog.actor_name"); ok {
			auditActor, _ = v.(string)
		}
		if v, ok := c.Get(httpx.OpLogAfterResponseKey); ok {
			auditAfterResponse, _ = v.(bool)
		}
	})
	req := httptest.NewRequest(http.MethodPost, "/api/register",
		strings.NewReader(`{"email":"taken@qq.com","password":"pw123456","email_code":"123456"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.88:40000"
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析响应失败: %v, body=%s", err, rec.Body.String())
	}

	if rec.Code != http.StatusOK {
		t.Fatalf("已存在邮箱应返回 HTTP 200，实际 %d", rec.Code)
	}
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
	if auditNote != registerExistingEmailAuditNote {
		t.Fatalf("内部审计说明应为 %q，实际 %q", registerExistingEmailAuditNote, auditNote)
	}
	if auditActor != email {
		t.Fatalf("内部审计应记录提交邮箱 %q，实际 %q", email, auditActor)
	}
	if !auditAfterResponse {
		t.Fatal("handleRegister 应启用响应后异步审计")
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
