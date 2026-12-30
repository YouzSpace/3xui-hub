package api

// 用户端发码审计（任务 D）：验证码邮件 / 找回密码邮件记一条 mail_logs，
// 管理员在「设置 → 操作审计」里按类型「验证码邮件」查看。
//
// to_email 落完整收件邮箱（管理员在「邮件日志」里需要按完整地址查/看记录）。
// to_email_hash 仍保留 HMAC-SHA256(小写 trim 后, APP_KEY)，同一收件人的记录可以对齐。
//
// 审计失败绝不影响发信结果：写库出错只打日志，主流程照常返回。

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// 发码审计的场景与状态（前端按固定文案展示）。
const (
	mailSceneEmailVerify   = "email_verify"
	mailScenePasswordReset = "password_reset"

	mailStatusSent    = "sent"
	mailStatusFailed  = "failed"
	mailStatusSkipped = "skipped"

	// mailAuditTypeCode 是新表行的 type（前端「验证码邮件」筛的就是它）。
	mailAuditTypeCode = "code"

	// mailAuditErrMaxRunes 是 error 列的截断长度（任务 D：失败原因截断 500 字）。
	mailAuditErrMaxRunes = 500
)

// MailLogInsert 是一条发码审计记录（由 auditCodeMail 组装后交给存储层）。
type MailLogInsert struct {
	Type        string
	Status      string
	ToEmail     string // 掩码
	ToEmailHash string // HMAC-SHA256 hex（64 位）
	Subject     string
	Scene       string
	Error       string // 空串 = NULL
	IP          string
	CreatedAt   time.Time
}

// mailLogInserter 是写 mail_logs 的接缝（真实实现 = *sqlStore）。
//
// 用可选接口而不是加进 Store：Handler 在单测里常以「只实现用到的方法」的 fake 构造，
// 审计属于旁路，fakes 没实现时应当静默跳过而不是 panic。
type mailLogInserter interface {
	InsertMailLog(ctx context.Context, row MailLogInsert) error
}

// maskEmail 给收件人邮箱打码：单字符本地部分保留首字符，其余一律 *** + @domain。
//
// 只用于日志行（如注册撞邮箱的告警）等不能落明文的地方；mail_logs 不再用它。
//
//	a@qq.com    → a***@qq.com
//	ab@x.com    → ***@x.com
//	@x.com      → ***（本地部分为空）
//	"" / 无 @   → ***
//
// 只用于展示与落库；不改变任何校验 / 发信逻辑。
func maskEmail(email string) string {
	email = strings.TrimSpace(email)
	at := strings.LastIndexByte(email, '@')
	if at <= 0 || at == len(email)-1 {
		return "***"
	}
	local := email[:at]
	domain := email[at:]
	if utf8.RuneCountInString(local) == 1 {
		return local + "***" + domain
	}
	return "***" + domain
}

// emailHash = HMAC-SHA256(小写 trim 后的 email, APP_KEY) → hex(64)。
//
// APP_KEY 与其它加密处同源（Handler.cfg.AppKey）；配置缺失时用空键仍产出稳定摘要
// （测试环境 / 精简部署不因此 panic）。
func (h *Handler) emailHash(email string) string {
	var key []byte
	if h.cfg != nil {
		key = h.cfg.AppKey
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(strings.ToLower(strings.TrimSpace(email))))
	return hex.EncodeToString(mac.Sum(nil))
}

// auditCodeMail 写一条 type=code 的发信审计；任何失败只记日志，不阻断主流程。
//
// 不写「人机验证失败 / 被限流 429」的请求：那些请求根本没进发信流程，写进来只会
// 让审计表被刷。调用点都排在 captchaGate 与限流之后。
func (h *Handler) auditCodeMail(ctx context.Context, scene, status, email, ip, errMsg string) {
	inserter, ok := h.store.(mailLogInserter)
	if !ok {
		return // 测试桩 / 精简接线：没有审计存储就不写，不影响发信
	}
	subject := "注册验证码"
	if scene == mailScenePasswordReset {
		subject = resetMailSubject
	}
	row := MailLogInsert{
		Type:        mailAuditTypeCode,
		Status:      status,
		ToEmail:     strings.TrimSpace(email),
		ToEmailHash: h.emailHash(email),
		Subject:     subject,
		Scene:       scene,
		Error:       truncateRunes(errMsg, mailAuditErrMaxRunes),
		IP:          ip,
		CreatedAt:   h.now().UTC().Truncate(time.Second),
	}
	if err := inserter.InsertMailLog(ctx, row); err != nil {
		h.logger.Printf("写发信审计失败 scene=%s status=%s: %v", scene, status, err)
	}
}

// truncateRunes 按字符（非字节）截断，避免把多字节的中文错误信息切出半个字。
func truncateRunes(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	runes := []rune(s)
	return string(runes[:n])
}

// InsertMailLog 实现 mailLogInserter（*sqlStore 是 Store 的真实实现）。
//
// 列与 admin 邮件域共用同一张 mail_logs；这里只写发码审计用到的列，
// to_user_id / batch_id 留 NULL。
func (s *sqlStore) InsertMailLog(ctx context.Context, row MailLogInsert) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO mail_logs (type, status, to_email, to_email_hash, subject, scene, error, ip, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		row.Type, row.Status, row.ToEmail, row.ToEmailHash, row.Subject, row.Scene,
		nullStringValue(row.Error), row.IP, row.CreatedAt, row.CreatedAt)
	if err != nil {
		return fmt.Errorf("写 mail_logs: %w", err)
	}
	return nil
}

// nullStringValue 空串按 NULL 入库（error 列对 sent 记录没有意义）。
func nullStringValue(s string) any {
	if s == "" {
		return nil
	}
	return s
}
