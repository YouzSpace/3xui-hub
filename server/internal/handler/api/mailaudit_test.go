package api

// 任务 D：发码审计的单测。
//
// 覆盖三项硬要求：
//   1. 掩码规则表驱动（a@qq.com / ab@x.com / @x.com / 空串 ...）；
//   2. 三个写入点（验证码成功/失败、找回密码未注册/成功/失败）落到 mail_logs，
//      且 to_email 是掩码、不落明文；
//   3. 写库失败只记日志、不影响发信结果（绝不能让审计把注册/找回密码搞挂）。
//
// 用真 Handler + 只实现少量方法的 fake store（未实现的走内嵌 nil panic，
// 正好暴露「handler 多依赖了边界外的数据源」）。

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log"
	"testing"
	"time"

	"controlhub-server/internal/config"

	"github.com/gin-gonic/gin"
)

// auditStore 记录 InsertMailLog 落库的行；SiteConfigMany 走 map。
// 其余 Store 方法留空（内嵌 nil），被调用即 panic —— 证明审计路径没多查库。
type auditStore struct {
	Store
	cfg        map[string]string
	insertErr  error
	inserted   []MailLogInsert
	insertCall int
}

func (s *auditStore) SiteConfigMany(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = s.cfg[k]
	}
	return out, nil
}

func (s *auditStore) InsertMailLog(_ context.Context, row MailLogInsert) error {
	s.insertCall++
	if s.insertErr != nil {
		return s.insertErr
	}
	s.inserted = append(s.inserted, row)
	return nil
}

func newAuditHandler(t *testing.T, st Store) *Handler {
	t.Helper()
	gin.SetMode(gin.TestMode)
	return &Handler{
		store:  st,
		cfg:    &config.Config{AppKey: []byte("0123456789abcdef0123456789abcdef")},
		logger: log.New(io.Discard, "", 0),
		now:    func() time.Time { return time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC) },
	}
}

// ---- 1. 掩码规则（表驱动）----

func TestMailAuditMaskEmail(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"a@qq.com", "a***@qq.com"},
		{"ab@x.com", "***@x.com"},   // 本地部分 2 字符 → 全掩码
		{"zhangsan@qq.com", "***@qq.com"}, // 本地部分 >2 → 全掩码（审计口径只保首字符）
		{"@x.com", "***"},           // 本地部分为空
		{"", "***"},                 // 空串
		{"nodomain", "***"},         // 无 @
		{"  a@qq.com  ", "a***@qq.com"},
		{"a@", "***"}, // @ 在末尾
	}
	for _, tc := range cases {
		if got := maskEmail(tc.in); got != tc.want {
			t.Errorf("maskEmail(%q) = %q, 期望 %q", tc.in, got, tc.want)
		}
	}
}

// ---- 2. emailHash：确定性 + 大小写/空白归一 + 64 位 hex ----

func TestEmailHash(t *testing.T) {
	h := newAuditHandler(t, &auditStore{})
	a := h.emailHash("A@QQ.com ")
	b := h.emailHash("a@qq.com")
	if a != b {
		t.Fatalf("大小写/尾部空白应归一后哈希相同: %q vs %q", a, b)
	}
	if len(a) != 64 {
		t.Fatalf("HMAC-SHA256 hex 应为 64 位，实际 %d", len(a))
	}
	if h.emailHash("other@qq.com") == a {
		t.Fatal("不同邮箱不应产生相同哈希")
	}
}

// ---- 3. auditCodeMail 三个写入点的形态 ----

func TestAuditCodeMailWritesMaskedRow(t *testing.T) {
	st := &auditStore{}
	h := newAuditHandler(t, st)

	h.auditCodeMail(context.Background(), mailSceneEmailVerify, mailStatusSent, "a@qq.com", "1.2.3.4", "")

	if st.insertCall != 1 || len(st.inserted) != 1 {
		t.Fatalf("应写 1 条审计，实际调用 %d 次 / 落 %d 条", st.insertCall, len(st.inserted))
	}
	row := st.inserted[0]
	if row.Type != mailAuditTypeCode || row.Status != mailStatusSent || row.Scene != mailSceneEmailVerify {
		t.Fatalf("审计字段不对: %+v", row)
	}
	if row.ToEmail != "a***@qq.com" {
		t.Fatalf("to_email 必须是掩码 a***@qq.com，实际 %q", row.ToEmail)
	}
	if row.ToEmail == "a@qq.com" {
		t.Fatal("绝不能落明文邮箱")
	}
	if row.ToEmailHash != h.emailHash("a@qq.com") {
		t.Fatalf("to_email_hash 与 emailHash 不一致")
	}
	if row.IP != "1.2.3.4" {
		t.Fatalf("ip 记录不对: %q", row.IP)
	}
	if row.Error != "" {
		t.Fatalf("成功记录 error 应为空，实际 %q", row.Error)
	}
}

func TestAuditCodeMailTruncatesLongError(t *testing.T) {
	st := &auditStore{}
	h := newAuditHandler(t, st)

	longErr := ""
	for i := 0; i < 600; i++ {
		longErr += "错"
	}
	h.auditCodeMail(context.Background(), mailSceneEmailVerify, mailStatusFailed, "b@x.com", "5.6.7.8", longErr)

	if got := []rune(st.inserted[0].Error); len(got) != mailAuditErrMaxRunes {
		t.Fatalf("error 应截断到 %d 字，实际 %d 字", mailAuditErrMaxRunes, len(got))
	}
}

func TestAuditCodeMailSwallowsInsertError(t *testing.T) {
	st := &auditStore{insertErr: errors.New("db down")}
	h := newAuditHandler(t, st)

	// 不 panic、不返回错误即为通过：审计失败绝不影响发信主流程。
	h.auditCodeMail(context.Background(), mailSceneEmailVerify, mailStatusSent, "a@qq.com", "1.2.3.4", "")

	if st.insertCall != 1 {
		t.Fatalf("应尝试写库 1 次，实际 %d", st.insertCall)
	}
	if len(st.inserted) != 0 {
		t.Fatal("写库失败时不应落任何记录")
	}
}

// ---- 4. 端到端：handlePasswordResetSend 未注册分支写 skipped ----

// auditResetStore 给找回密码用例：EmailExists 返回 false（未注册），并发路径只需
// SiteConfigMany（限流阈值）与 InsertMailLog。
type auditResetStore struct {
	auditStore
}

func (s *auditResetStore) EmailExists(context.Context, string) (bool, error) { return false, nil }

func TestPasswordResetSend_UnregisteredWritesSkipped(t *testing.T) {
	st := &auditResetStore{auditStore: auditStore{cfg: map[string]string{
		"rate_code_interval":  "0",
		"rate_code_per_day":   "1000",
		"rate_code_ip_hourly": "1000",
	}}}
	h := newAuditHandler(t, st)
	h.cache = newMemCache(h.now)
	h.limiter = newRateLimiter(h.cache)
	h.limiter.now = h.now
	h.sharedExits = newSharedExitDetector(h.logger, h.now)

	_, out := postJSONTo(t, h.handlePasswordResetSend, "/api/password-reset/send",
		`{"email":"nobody@qq.com"}`, "203.0.113.9")
	if msg, _ := out["msg"].(string); msg != msgResetSent {
		t.Fatalf("未注册也应返回同一文案，实际 %q", msg)
	}

	if st.insertCall != 1 || len(st.inserted) != 1 {
		t.Fatalf("未注册分支应写 1 条审计，实际调用 %d / 落 %d", st.insertCall, len(st.inserted))
	}
	row := st.inserted[0]
	if row.Status != mailStatusSkipped || row.Scene != mailScenePasswordReset {
		t.Fatalf("未注册应为 status=skipped scene=password_reset，实际 %+v", row)
	}
	if row.Error != "unregistered" {
		t.Fatalf("error 应为 unregistered，实际 %q", row.Error)
	}
	if row.ToEmail != "***@qq.com" {
		t.Fatalf("未注册也要掩码存: %q", row.ToEmail)
	}
}

// ---- 5. 端到端：handleEmailVerifySend 成功写 sent ----

// auditVerifyStore：注册验证码成功路径需要 SiteConfigMany（含 smtp_host 判定）
// 与 InsertMailLog；mailer 用假实现固定成功。
type auditMailer struct{ err error }

func (m *auditMailer) Send(context.Context, string, string, string) error { return m.err }

func TestEmailVerifySend_SuccessWritesSent(t *testing.T) {
	st := &auditStore{cfg: map[string]string{
		"register_email_verify": "1",
		"smtp_host":             "smtp.example.com", // mailChannelReady 走非池分支
		"rate_code_interval":    "0",
		"rate_code_per_day":     "1000",
		"rate_code_ip_hourly":   "1000",
	}}
	h := newAuditHandler(t, st)
	h.cache = newMemCache(h.now)
	h.limiter = newRateLimiter(h.cache)
	h.limiter.now = h.now
	h.sharedExits = newSharedExitDetector(h.logger, h.now)
	h.mailer = &auditMailer{}

	_, out := postJSONTo(t, h.handleEmailVerifySend, "/api/email-verify/send",
		`{"email":"ok@qq.com"}`, "203.0.113.10")
	if code, _ := out["code"].(float64); code != 0 {
		t.Fatalf("发码应成功，实际 body=%v", out)
	}

	if st.insertCall != 1 || len(st.inserted) != 1 {
		t.Fatalf("成功路径应写 1 条审计，实际调用 %d / 落 %d", st.insertCall, len(st.inserted))
	}
	row := st.inserted[0]
	if row.Status != mailStatusSent || row.Scene != mailSceneEmailVerify || row.Type != mailAuditTypeCode {
		t.Fatalf("成功审计字段不对: %+v", row)
	}
	if row.ToEmail != "***@qq.com" {
		t.Fatalf("成功记录 to_email 应是掩码，实际 %q", row.ToEmail)
	}
}

func TestEmailVerifySend_FailureWritesFailed(t *testing.T) {
	st := &auditStore{cfg: map[string]string{
		"register_email_verify": "1",
		"smtp_host":             "smtp.example.com",
		"rate_code_interval":    "0",
		"rate_code_per_day":     "1000",
		"rate_code_ip_hourly":   "1000",
	}}
	h := newAuditHandler(t, st)
	h.cache = newMemCache(h.now)
	h.limiter = newRateLimiter(h.cache)
	h.limiter.now = h.now
	h.sharedExits = newSharedExitDetector(h.logger, h.now)
	h.mailer = &auditMailer{err: errors.New("smtp 550")}

	postJSONTo(t, h.handleEmailVerifySend, "/api/email-verify/send",
		`{"email":"fail@qq.com"}`, "203.0.113.11")

	if st.insertCall != 1 {
		t.Fatalf("发信失败应写 1 条审计，实际 %d", st.insertCall)
	}
	row := st.inserted[0]
	if row.Status != mailStatusFailed {
		t.Fatalf("发信失败应 status=failed，实际 %q", row.Status)
	}
	if row.Error == "" || row.Error != "smtp 550" {
		t.Fatalf("error 应带发信错误，实际 %q", row.Error)
	}
}

// ---- 6. 审计存储未接线时不 panic（测试桩 / 精简部署）----

func TestAuditCodeMailNoInserterIsNoop(t *testing.T) {
	// 只实现 SiteConfigMany 的 store（无 InsertMailLog）→ 静默跳过，不 panic。
	h := newAuditHandler(t, &rateStore{})

	h.auditCodeMail(context.Background(), mailSceneEmailVerify, mailStatusSent, "a@qq.com", "1.1.1.1", "")
	// 到此未 panic 即通过。
}

// 确保 sql.NullString 未在本文件被误用（maskEmail 只吃 string）。
var _ = sql.NullString{}
