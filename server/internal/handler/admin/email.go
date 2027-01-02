package admin

// 管理端邮件（/admin-api/email…）：SMTP 配置 + 自动通知 + 批量发信 + 定时发信 + 日志。
//
// 逐条对齐 backend/app/Http/Controllers/Admin/EmailController.php。
//
// ⚠️ Laravel mail 配置改后须刷新 mailer 缓存（PHP `forgetMailers()`）。
// Go 侧等价处理：MailTransport.Send 每次都接收**当场解密**的 SMTPSettings，
// 不在域内缓存传输层 —— 改 mail 配置后必须重建/重取配置再发，旧 mailer 不会被复用。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	lcrypto "controlhub-server/internal/crypto"
	"controlhub-server/internal/httpx"

	"github.com/gin-gonic/gin"
)

// scheduleTimeRe 对齐 MailScheduleService 的时间格式（Laravel regex 规则同款）。
var scheduleTimeRe = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// defaultEmailTemplate 是未配置 email_template 时的测试信正文（PHP 里的字面量）。
const defaultEmailTemplate = `<div style="padding:20px;font-family:sans-serif"><h2>注册验证码</h2><p style="font-size:24px;color:#2563eb;font-weight:bold">{{code}}</p><p style="color:#666">5分钟内有效，请勿泄露。</p></div>`

// Register 把邮件域路由挂到给定分组。
//
// 顺序逐条对齐 backend/routes/web.php（静态段先于参数段；本域无参数段）。
func (d *MailDomain) Register(r gin.IRouter) {
	r.GET("/email", d.mailShow)
	r.PUT("/email", d.mailSave)
	r.POST("/email/test", d.mailTest)
	r.GET("/email/notify", d.mailNotifyConfig)
	r.PUT("/email/notify", d.mailSaveNotifyConfig)
	r.POST("/email/batch-send", d.mailBatchSend)
	// 最近的发信任务（持久化进度，刷新 / 重启后仍然看得到）
	r.GET("/email/batches", d.mailBatchList)
	r.GET("/email/schedule-mail", d.mailScheduleConfig)
	r.PUT("/email/schedule-mail", d.mailSaveScheduleConfig)
	r.GET("/email/logs", d.mailLogs)
	// 发码审计（任务 D）：用户端验证码 / 找回密码邮件记录，供「操作审计」页按类型查看。
	r.GET("/mail-logs", d.mailCodeLogs)
	// 批量发信进度（goroutine 队列不落库，进度由队列水位+mail_logs 聚合得出）
	r.GET("/email/batch-progress", d.mailBatchProgress)
	// 多 SMTP 账号池（列表/新增/修改/删除/状态切换）
	d.registerSMTPAccountRoutes(r)
}

// ---- 响应封装 ----

func (d *MailDomain) success(c *gin.Context, data any, msg ...string) {
	m := "ok"
	if len(msg) > 0 && msg[0] != "" {
		m = msg[0]
	}
	writeJSON(c, phpEncode(jo("code", 0, "msg", m, "data", data)))
}

func (d *MailDomain) fail(c *gin.Context, msg string, code int) {
	writeJSONStatus(c, phpEncode(jo("code", code, "msg", msg, "data", nil)), code)
}

func (d *MailDomain) failValidation(c *gin.Context, summary string) { d.fail(c, summary, 500) }

func (d *MailDomain) failServer(c *gin.Context, what string, err error) {
	d.logger.Printf("admin %s 失败: %v", what, err)
	c.Set(httpx.OpLogErrorKey, what+": "+err.Error())
	d.fail(c, "服务器错误", 500)
}

// ---- 配置读写 ----

// decryptSmtpPassword 对齐 EmailController 里的 Crypt::decryptString + 失败置空。
func (d *MailDomain) decryptSmtpPassword(encrypted string) string {
	if encrypted == "" {
		return ""
	}
	plain, err := lcrypto.DecryptString(encrypted, d.appKey)
	if err != nil {
		return ""
	}
	return plain
}

// buildSMTPSettings 从站点配置拼一次发信用的 SMTP 参数（密码当场解密）。
func (d *MailDomain) buildSMTPSettings(cfg map[string]string) SMTPSettings {
	port := 587
	if n, err := strconv.Atoi(cfg["smtp_port"]); err == nil && n > 0 {
		port = n
	}
	return SMTPSettings{
		Host:       cfg["smtp_host"],
		Port:       port,
		Username:   cfg["smtp_username"],
		Password:   d.decryptSmtpPassword(cfg["smtp_password"]),
		Encryption: cfg["smtp_encryption"],
		FromName:   cfg["smtp_from_name"],
	}
}

// ---- handlers ----

// mailShow 对齐 GET /admin-api/email（smtp_password 解密回显）。
func (d *MailDomain) mailShow(c *gin.Context) {
	cfg, err := d.store.MailConfigMany(ctxOf(c), emailConfigKeys)
	if err != nil {
		d.failServer(c, "读取邮件配置", err)
		return
	}
	out := &jsObj{}
	for _, k := range emailConfigKeys {
		v := cfg[k]
		if k == "smtp_password" && v != "" {
			v = d.decryptSmtpPassword(v)
		}
		out.put(k, v)
	}
	d.success(c, out)
}

// mailSave 对齐 PUT /admin-api/email。
func (d *MailDomain) mailSave(c *gin.Context) {
	data := jsonInput(c)
	v := newValidator(ctxOf(c), data)
	v.field("smtp_host", "nullable", "string", "max:255")
	v.field("smtp_port", "nullable", "integer", "min:1", "max:65535")
	v.field("smtp_username", "nullable", "string", "max:255")
	v.field("smtp_password", "nullable", "string", "max:255")
	v.field("smtp_encryption", "nullable", "in:tls,ssl,none")
	v.field("smtp_from_name", "nullable", "string", "max:100")
	v.field("email_template", "nullable", "string", "max:65535")
	v.field("register_email_verify", "nullable", "boolean")
	v.field("register_email_allowed_domains", "nullable", "string", "max:4000")
	v.field("register_email_blocked_domains", "nullable", "string", "max:4000")
	// 验证码发信账号：pool（默认，走池轮换）或池账号 id（指定某个号发）
	v.field("verify_mail_sender", "nullable", "string", "max:32")
	v.field("mail_rate_limit_enabled", "nullable", "boolean")
	v.field("mail_rate_per_minute", "nullable", "integer", "min:1", "max:600")
	v.field("mail_send_interval_ms", "nullable", "integer", "min:0")
	v.field("rate_code_interval", "nullable", "integer", "min:0")
	v.field("rate_code_per_day", "nullable", "integer", "min:0")
	v.field("rate_code_ip_hourly", "nullable", "integer", "min:0")
	v.field("rate_verify_max_attempts", "nullable", "integer", "min:0")
	v.field("rate_verify_lock_seconds", "nullable", "integer", "min:0")
	v.field("rate_login_max_attempts", "nullable", "integer", "min:0")
	v.field("rate_login_lock_seconds", "nullable", "integer", "min:0")
	v.field("rate_register_ip_hourly", "nullable", "integer", "min:0")
	if !v.passes() {
		if err := v.storeFailure(); err != nil {
			d.failServer(c, "校验邮件配置", err)
			return
		}
		d.failValidation(c, v.summary())
		return
	}

	updates := map[string]string{}
	for _, k := range emailConfigKeys {
		val, ok := data[k]
		if !ok {
			continue // 未提交的键不写（对应 Laravel validated() 只含出现过的字段）
		}
		s := mailConfigStoreValue(k, val)
		if k == "smtp_password" && s != "" {
			enc, err := lcrypto.EncryptString(s, d.appKey)
			if err != nil {
				d.failServer(c, "加密 SMTP 密码", err)
				return
			}
			s = enc
		}
		updates[k] = s
	}

	// 空值保护：SMTP 三件套一旦被空串写进去，面板就再也发不出邮件。
	// 语义：只提交非空值即视为「保持原样」；要真正清空某项请在数据库侧操作。
	protected := []string{"smtp_host", "smtp_username", "smtp_password"}
	if len(protected) > 0 {
		var need []string
		for _, k := range protected {
			if _, ok := updates[k]; ok {
				need = append(need, k)
			}
		}
		if len(need) > 0 {
			current, err := d.store.MailConfigMany(ctxOf(c), need)
			if err != nil {
				d.failServer(c, "读取邮件配置", err)
				return
			}
			for _, k := range need {
				if updates[k] == "" && current[k] != "" {
					delete(updates, k)
				}
			}
		}
	}

	if err := d.store.MailConfigSetMany(ctxOf(c), updates); err != nil {
		d.failServer(c, "保存邮件配置", err)
		return
	}
	d.success(c, nil, "保存成功")
}

// mailConfigStoreValue 对齐 `$updates[$key] = $value ?? ''`（布尔按 PDO prepareBindings 落 1/0）。
func mailConfigStoreValue(key string, val any) string {
	if val == nil {
		return ""
	}
	switch t := val.(type) {
	case bool:
		if t {
			return "1"
		}
		return "0"
	case string:
		return t
	default:
		if s, ok := inputString(val); ok {
			return s
		}
		return fmt.Sprint(val)
	}
}

// mailTest 对齐 POST /admin-api/email/test。
//
// account 可选：传了就用该池号发（验证池里配的号到底通不通），
// 不传 = 站点默认账号，与上线前行为完全一致。
func (d *MailDomain) mailTest(c *gin.Context) {
	data := jsonInput(c)
	v := newValidator(ctxOf(c), data)
	v.field("to", "required")
	v.field("account", "nullable", "integer", "min:1")
	if !v.passes() {
		if err := v.storeFailure(); err != nil {
			d.failServer(c, "校验测试邮件", err)
			return
		}
		d.failValidation(c, v.summary())
		return
	}
	to, ok := inputString(data["to"])
	to = strings.TrimSpace(to)
	if !ok || !emailValid(to) {
		d.failValidation(c, "The to field must be a valid email address.")
		return
	}

	// 先挑发信参数：指定了池号就用池号，否则用站点默认账号。
	var (
		settings SMTPSettings
		fromName string
	)
	if val, has := data["account"]; has && val != nil {
		id := uint64(inputInt(val))
		acc, err := d.store.SMTPAccountByID(ctxOf(c), id)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				d.fail(c, "SMTP 账号不存在", 404)
				return
			}
			d.failServer(c, "查询 SMTP 账号", err)
			return
		}
		settings = acc.Settings()
		// 号上没填发件名 → 下面回落到站点 smtp_from_name（与默认账号同口径）
		fromName = derefString(acc.FromName)
		if settings.Host == "" {
			d.fail(c, "该 SMTP 账号未配置服务器地址", 400)
			return
		}
	} else {
		cfg, err := d.store.MailConfigMany(ctxOf(c), emailConfigKeys)
		if err != nil {
			d.failServer(c, "读取邮件配置", err)
			return
		}
		if cfg["smtp_host"] == "" {
			d.fail(c, "请先配置 SMTP 服务器地址", 400)
			return
		}
		settings = d.buildSMTPSettings(cfg)
		fromName = cfg["smtp_from_name"]
	}

	// 模板主体与站点发件名仍取站点配置（测试信正文与走哪个号无关）。
	cfg, err := d.store.MailConfigMany(ctxOf(c), []string{"email_template", "smtp_from_name"})
	if err != nil {
		d.failServer(c, "读取邮件配置", err)
		return
	}
	if fromName == "" {
		fromName = cfg["smtp_from_name"]
	}

	template := cfg["email_template"]
	if template == "" {
		template = defaultEmailTemplate
	}
	body := strings.ReplaceAll(template, "{{code}}", "TEST1234")
	subject := "ControlHub"
	if fromName != "" {
		subject = fromName
	}

	sendErr := d.transport.Send(settings, to, subject, body)
	logRow := MailLogRow{
		Type:     mailLogTypeTest,
		ToEmail:  &to,
		Subject:  &subject,
		CreatedAt: timePtr(d.now().UTC()),
	}
	if sendErr != nil {
		d.logger.Printf("admin Email test failed: %v", sendErr)
		failed := mailLogStatusFailed
		logRow.Status = failed
		em := sendErr.Error()
		logRow.Error = &em
		if err := d.store.CreateMailLog(ctxOf(c), logRow); err != nil {
			d.logger.Printf("admin 写测试邮件日志失败: %v", err)
		}
		d.fail(c, "发送失败："+sendErr.Error(), 500)
		return
	}
	sent := mailLogStatusSent
	logRow.Status = sent
	if err := d.store.CreateMailLog(ctxOf(c), logRow); err != nil {
		d.logger.Printf("admin 写测试邮件日志失败: %v", err)
	}
	d.success(c, nil, "测试邮件已发送")
}

// ---- 自动通知 ----

// notifyAllConfig 对齐 MailNotifyService::allConfig()（扁平键，enabled 存 '1'/''）。
func (d *MailDomain) notifyAllConfig(ctx context.Context) (*jsObj, error) {
	keys := []string{"notify_traffic_almost_threshold", "notify_expiring_days", "notify_admin_email"}
	for _, scene := range mailNotifyScenes {
		keys = append(keys,
			"notify_"+scene+"_enabled",
			"notify_"+scene+"_title",
			"notify_"+scene+"_body",
			"notify_"+scene+"_to",
		)
	}
	cfg, err := d.store.MailConfigMany(ctx, keys)
	if err != nil {
		return nil, err
	}

	out := &jsObj{}
	for _, scene := range mailNotifyScenes {
		def := mailNotifySceneDefaults[scene]
		enabled := cfg["notify_"+scene+"_enabled"] == "1"
		title := cfg["notify_"+scene+"_title"]
		if title == "" {
			title = def.Title
		}
		body := cfg["notify_"+scene+"_body"]
		if body == "" {
			body = def.Body
		}
		to := cfg["notify_"+scene+"_to"]
		if to == "" {
			to = def.To
		}
		out.put("notify_"+scene+"_enabled", boolAsFlag(enabled))
		out.put("notify_"+scene+"_title", title)
		out.put("notify_"+scene+"_body", body)
		out.put("notify_"+scene+"_to", to)
	}

	threshold := 90
	if s := cfg["notify_traffic_almost_threshold"]; s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			threshold = n
		}
	}
	days := 3
	if s := cfg["notify_expiring_days"]; s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			days = n
		}
	}
	out.put("notify_traffic_almost_threshold", threshold)
	out.put("notify_expiring_days", days)
	out.put("notify_admin_email", cfg["notify_admin_email"])
	return out, nil
}

// boolAsFlag 对齐 `$cfg['enabled'] ? '1' : ''`（前端用 === '1' 严格判断）。
func boolAsFlag(v bool) string {
	if v {
		return "1"
	}
	return ""
}

func (d *MailDomain) mailNotifyConfig(c *gin.Context) {
	out, err := d.notifyAllConfig(ctxOf(c))
	if err != nil {
		d.failServer(c, "读取通知配置", err)
		return
	}
	d.success(c, out)
}

// mailSaveNotifyConfig 对齐 PUT /admin-api/email/notify。
func (d *MailDomain) mailSaveNotifyConfig(c *gin.Context) {
	data := jsonInput(c)
	v := newValidator(ctxOf(c), data)
	for _, scene := range mailNotifyScenes {
		v.field("notify_"+scene+"_enabled", "nullable", "boolean")
		v.field("notify_"+scene+"_title", "nullable", "string", "max:255")
		v.field("notify_"+scene+"_body", "nullable", "string", "max:65535")
		v.field("notify_"+scene+"_to", "nullable", "in:user,admin")
	}
	v.field("notify_traffic_almost_threshold", "nullable", "integer", "min:1", "max:100")
	v.field("notify_expiring_days", "nullable", "integer", "min:0", "max:365")
	v.field("notify_admin_email", "nullable")
	if !v.passes() {
		if err := v.storeFailure(); err != nil {
			d.failServer(c, "校验通知配置", err)
			return
		}
		d.failValidation(c, v.summary())
		return
	}
	// email 规则单独校验（共享校验器没有 email 规则）
	if val, ok := data["notify_admin_email"]; ok && val != nil {
		if s, ok2 := inputString(val); ok2 && s != "" && !emailValid(s) {
			d.failValidation(c, "The notify admin email field must be a valid email address.")
			return
		}
	}

	updates := map[string]string{}
	for k, val := range data {
		if !containsString(emailNotifySaveKeys(), k) {
			continue
		}
		if k == "notify_admin_email" {
			if val == nil {
				updates[k] = ""
			} else {
				s, _ := inputString(val)
				updates[k] = s
			}
			continue
		}
		if strings.HasSuffix(k, "_enabled") {
			// checkbox 传的是 0/1，存成 '1' / ''（未配置 = 关闭）
			updates[k] = boolAsFlag(inputBool(val))
			continue
		}
		if val == nil {
			updates[k] = ""
		} else {
			s, _ := inputString(val)
			updates[k] = s
		}
	}

	if err := d.store.MailConfigSetMany(ctxOf(c), updates); err != nil {
		d.failServer(c, "保存通知配置", err)
		return
	}
	out, err := d.notifyAllConfig(ctxOf(c))
	if err != nil {
		d.failServer(c, "读取通知配置", err)
		return
	}
	d.success(c, out, "通知配置已保存")
}

// emailNotifySaveKeys 是 saveNotifyConfig 会写入的键（校验白名单）。
func emailNotifySaveKeys() []string {
	keys := []string{"notify_traffic_almost_threshold", "notify_expiring_days", "notify_admin_email"}
	for _, scene := range mailNotifyScenes {
		keys = append(keys,
			"notify_"+scene+"_enabled",
			"notify_"+scene+"_title",
			"notify_"+scene+"_body",
			"notify_"+scene+"_to",
		)
	}
	return keys
}

func containsString(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

// ---- 批量发信 ----

// mailBatchSend 对齐 POST /admin-api/email/batch-send。
func (d *MailDomain) mailBatchSend(c *gin.Context) {
	data := jsonInput(c)
	v := newValidator(ctxOf(c), data)
	v.field("subject", "required", "string", "max:255")
	v.field("body", "required", "string", "max:65535")
	v.field("mode", "required", "in:all,filter,single")
	v.field("plan_id", "nullable", "integer")
	v.field("plan_ids", "nullable", "array")
	v.field("plan_ids.*", "nullable", "integer")
	v.field("include_no_plan", "nullable", "boolean")
	v.field("user_status", "nullable", "in:all,normal,depleted")
	// 手动发信可一次填多个收件人（换行/逗号分隔，支持未注册邮箱）→ 别再用 255 卡长度
	v.field("single_query", "nullable", "string", "max:8000")
	if !v.passes() {
		if err := v.storeFailure(); err != nil {
			d.failServer(c, "校验批量发信", err)
			return
		}
		d.failValidation(c, v.summary())
		return
	}

	cfg, err := d.store.MailConfigMany(ctxOf(c), []string{"smtp_host"})
	if err != nil {
		d.failServer(c, "读取邮件配置", err)
		return
	}
	if cfg["smtp_host"] == "" {
		d.fail(c, "请先配置 SMTP 服务器地址", 400)
		return
	}

	mode, _ := inputString(data["mode"])
	subject, _ := inputString(data["subject"])
	bodyText, _ := inputString(data["body"])

	recipients, resolveErr := d.resolveRecipients(ctxOf(c), data, mode)
	if resolveErr != nil {
		if mode == "single" {
			q := ""
			if s, ok := inputString(data["single_query"]); ok {
				q = strings.TrimSpace(s)
			}
			if q == "" {
				d.fail(c, "请填写要发给谁（邮箱或用户 ID）", 400)
			} else {
				d.fail(c, resolveErr.Error(), 400)
			}
			return
		}
		d.fail(c, "没有符合条件的用户", 400)
		return
	}

	now := d.now().UTC()
	// 批次号用微秒时间戳：旧版「YYYYMMDDHHmmss」同一秒连发会撞号；mail_batches
	// 的 batch_id 有唯一约束，微秒值也仍在 JS 安全整数范围内（< 2^53）。
	batchID := now.UnixMicro()
	if batchID <= 0 {
		batchID = time.Now().UTC().UnixMicro()
	}
	batchIDInt := batchID

	// 任务先落库（总量/标题/方式），刷新或重启后进度还能画出来。
	if bs, ok := d.store.(mailBatchStore); ok {
		if err := bs.CreateMailBatch(ctxOf(c), MailBatch{
			BatchID:   batchIDInt,
			Kind:      "manual",
			Mode:      mode,
			Subject:   subject,
			Total:     int64(len(recipients)),
			CreatedAt: &now,
		}); err != nil {
			d.failServer(c, "创建发信任务", err)
			return
		}
	}

	rateEnabled, ratePerMinute := d.rateLimitConfig(ctxOf(c))
	total := 0
	for i, user := range recipients {
		delay := 0
		if rateEnabled {
			delay = (i / ratePerMinute) * 60
		}
		// 未注册邮箱（手动发信）没有 user_id：留 NULL，别记成 0 这条不存在的用户
		var uidPtr *uint64
		if user.ID != 0 {
			uid := user.ID
			uidPtr = &uid
		}
		job := MailJob{
			ToEmail:      user.Email,
			Subject:      subject,
			HTMLBody:     d.renderForUser(ctxOf(c), bodyText, user, now),
			Type:         mailLogTypeBatch,
			UserID:       uidPtr,
			BatchID:      &batchIDInt,
			DelaySeconds: delay,
		}
		if err := d.queue.Enqueue(job); err != nil {
			d.failServer(c, "批量发信入队", err)
			return
		}
		total++
	}

	rateLimited := any(nil)
	if rateEnabled {
		rateLimited = ratePerMinute
	}
	// 预计总时长：两套旋钮同时生效，实际速率由更慢的那个决定。
	//   每分钟 N 封 → 每封等效 60/N 秒；mail_send_interval_ms → 两封之间的固定等待。
	// 只按其中一个算会给出比实际快得多的预计值（100 封、rate=100、interval=5s：
	// 实际约 8 分钟，只按 rate 算则报 60 秒）。
	intervalMs := int64(d.mailSendInterval() / time.Millisecond)
	perMailSeconds := 0.0
	if rateEnabled && ratePerMinute > 0 {
		perMailSeconds = 60.0 / float64(ratePerMinute)
	}
	if i := float64(intervalMs) / 1000.0; i > perMailSeconds {
		perMailSeconds = i
	}
	estimateSeconds := int64(math.Ceil(perMailSeconds * float64(total)))
	d.success(c, jo(
		"batch_id", batchIDInt,
		"total", total,
		"rate_limited", rateLimited,
		"send_interval_ms", intervalMs,
		"estimate_seconds", estimateSeconds,
	), fmt.Sprintf("已加入发送队列，共 %d 封", total))
}

// mailBatchProgress 对齐 GET /admin-api/email/batch-progress?batch_id=xxx。
//
// 队列是内存 goroutine：queued/sending 只能读内存水位。总量优先读 mail_batches
// （持久化的任务总量），已发/失败按 mail_logs 聚合 —— 所以刷新页面、重启服务后
// 「已发 / 总数」仍然在。老批次没有任务行时退回原来「水位当分母」的口径。
func (d *MailDomain) mailBatchProgress(c *gin.Context) {
	raw := ""
	if s := queryString(c, "batch_id"); s != nil {
		raw = strings.TrimSpace(*s)
	}
	batchID, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || batchID <= 0 {
		d.failValidation(c, "batch_id 无效")
		return
	}

	var task *MailBatch
	if bs, ok := d.store.(mailBatchStore); ok {
		b, berr := bs.MailBatchByID(ctxOf(c), batchID)
		if berr != nil {
			d.failServer(c, "查询发信任务", berr)
			return
		}
		task = b
	}

	p, err := d.store.MailBatchProgress(ctxOf(c), batchID)
	if err != nil {
		d.failServer(c, "查询批次进度", err)
		return
	}

	// queued/sending 只取**本批**的水位：mail:notify-scan 的定时通知邮件、另一个并发
	// 批次都排在同一条队列里，用全局 Stats().Pending 会让 total 虚高、done 迟迟不到位。
	var queued, sending, qfailed int64
	if stater, ok := d.queue.(MailQueueBatchStater); ok {
		st := stater.BatchState(batchID)
		queued, sending = st.Queued, st.Sending
		// queue_failed 是进程级累计失败数（全局口径，仅供排查），不影响本批 done。
		if gs, ok := d.queue.(MailQueueStater); ok {
			qfailed = gs.Stats().Failed
		}
	}

	total := p.Sent + p.Failed + queued + sending
	remaining := queued + sending
	done := queued == 0 && sending == 0
	status := "done"
	if !done {
		status = "running"
	}
	if task != nil && task.Total > 0 {
		total = task.Total
		remaining = total - p.Sent - p.Failed
		if remaining < 0 {
			remaining = 0
		}
		done = remaining == 0
		switch {
		case done:
			status = "done"
		case queued+sending > 0:
			status = "running"
		default:
			// 任务还没发完但队列已经空了（例如中途重启进程，内存队列丢失）。
			status = "interrupted"
		}
	}
	d.success(c, jo(
		"batch_id", p.BatchID,
		"total", total,
		"sent", p.Sent,
		"failed", p.Failed,
		"remaining", remaining,
		"queued", queued,
		"sending", sending,
		"queue_failed", qfailed,
		"done", done,
		"status", status,
		"first_at", nullableEloq(p.FirstAt),
		"last_at", nullableEloq(p.LastAt),
	))
}

// mailBatchList 返回最近的发信任务（GET /admin-api/email/batches?limit=20）。
//
// 每条任务：总量（mail_batches.total）+ 已发/失败（mail_logs 聚合）+ 队列实时水位。
// 「刷新后还能看到进度」靠这张表；没有任务行的老批次不会出现在列表里。
func (d *MailDomain) mailBatchList(c *gin.Context) {
	limit := int64(20)
	if s := queryString(c, "limit"); s != nil {
		if n, err := strconv.Atoi(strings.TrimSpace(*s)); err == nil && n > 0 {
			limit = int64(n)
		}
	}
	if limit > 50 {
		limit = 50
	}

	bs, ok := d.store.(mailBatchStore)
	if !ok {
		d.success(c, jo("items", jsArr{}))
		return
	}
	rows, err := bs.MailBatchList(ctxOf(c), limit)
	if err != nil {
		d.failServer(c, "查询发信任务", err)
		return
	}
	items := make(jsArr, 0, len(rows))
	for i := range rows {
		b := rows[i]
		p, perr := d.store.MailBatchProgress(ctxOf(c), b.BatchID)
		if perr != nil {
			d.failServer(c, "查询发信任务进度", perr)
			return
		}
		var queued, sending int64
		if stater, ok := d.queue.(MailQueueBatchStater); ok {
			st := stater.BatchState(b.BatchID)
			queued, sending = st.Queued, st.Sending
		}
		remaining := b.Total - p.Sent - p.Failed
		if remaining < 0 {
			remaining = 0
		}
		done := remaining == 0
		status := "done"
		if !done {
			if queued+sending > 0 {
				status = "running"
			} else {
				status = "interrupted"
			}
		}
		items = append(items, jo(
			"batch_id", b.BatchID,
			"kind", b.Kind,
			"mode", b.Mode,
			"subject", b.Subject,
			"total", b.Total,
			"sent", p.Sent,
			"failed", p.Failed,
			"remaining", remaining,
			"queued", queued,
			"sending", sending,
			"done", done,
			"status", status,
			"created_at", nullableISO(b.CreatedAt),
			"first_at", nullableEloq(p.FirstAt),
			"last_at", nullableEloq(p.LastAt),
		))
	}
	d.success(c, jo("items", items))
}

// resolveRecipients 对齐 MailBatchService::resolveRecipients（找不到人返回 error）。
func (d *MailDomain) resolveRecipients(ctx context.Context, data map[string]any, mode string) ([]MailUser, error) {
	if mode == "single" {
		q := ""
		if s, ok := inputString(data["single_query"]); ok {
			q = strings.TrimSpace(s)
		}
		if q == "" {
			return nil, errNoMailRecipient
		}
		return d.resolveManualRecipients(ctx, q)
	}

	filter := MailRecipientFilter{UserStatus: "normal"}
	if mode == "all" {
		// 全量：所有【已启用且有邮箱】用户，不看套餐 / 状态（封禁用户由 store 层恒定排除）。
		// 这里的 plan_ids / include_no_plan 一律忽略 —— 「全量」就是全量，避免两个入口语义打架。
		filter.UserStatus = "all"
	} else {
		if s, ok := inputString(data["user_status"]); ok && s != "" {
			filter.UserStatus = s
		}
		// 限定套餐支持多选：plan_ids 数组优先，兼容旧的单值 plan_id。
		filter.PlanIDs = parsePlanIDs(data)
		// 「未购买过套餐」= plan_id IS NULL，可与套餐多选并存（并集）。
		filter.NoPlan = inputBool(data["include_no_plan"])
	}
	users, err := d.store.MailRecipients(ctx, filter, d.now().UTC())
	if err != nil {
		return nil, err
	}
	if len(users) == 0 {
		return nil, errNoMailRecipient
	}
	return users, nil
}

// errNoMailRecipient 对齐 MailBatchService::ERR_NO_RECIPIENT。
var errNoMailRecipient = fmt.Errorf("no_recipient")

// parsePlanIDs 解析「限定套餐」：优先 plan_ids（数组，多选），兼容旧单值 plan_id。
// 空数组 / 空值 → nil（不限套餐）。
func parsePlanIDs(data map[string]any) []int64 {
	if raw, ok := data["plan_ids"]; ok && raw != nil {
		if arr, ok := raw.([]any); ok {
			out := make([]int64, 0, len(arr))
			for _, v := range arr {
				if v == nil {
					continue
				}
				out = append(out, inputInt(v))
			}
			if len(out) > 0 {
				return out
			}
		}
	}
	if val, ok := data["plan_id"]; ok && val != nil {
		return []int64{inputInt(val)}
	}
	return nil
}

// rateLimitConfig 对齐 MailBatchService::rateLimitConfig（「限制」页全局配置）。
func (d *MailDomain) rateLimitConfig(ctx context.Context) (bool, int) {
	cfg, err := d.store.MailConfigMany(ctx, []string{"mail_rate_limit_enabled", "mail_rate_per_minute"})
	if err != nil {
		return false, 30
	}
	perMinute := 30
	if s := cfg["mail_rate_per_minute"]; s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 1 {
			perMinute = n
		}
	}
	return cfg["mail_rate_limit_enabled"] == "1", perMinute
}

// mailConfigReadTimeout 是 worker 读发信间隔配置的超时：库抖动时不能永久卡住发信 worker。
const mailConfigReadTimeout = 3 * time.Second

// mailSendInterval 读 mail_send_interval_ms（毫秒）——串行 worker 两封之间的间隔。
//
// 缺失键/坏值/负数一律按 0（不等），保持既有行为；配置在每封发完后重读，
// 改配置后下一封立即生效。
func (d *MailDomain) mailSendInterval() time.Duration {
	ctx, cancel := context.WithTimeout(context.TODO(), mailConfigReadTimeout)
	defer cancel()
	cfg, err := d.store.MailConfigMany(ctx, []string{"mail_send_interval_ms"})
	if err != nil {
		d.logger.Printf("admin 读发信间隔配置失败: %v", err)
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(cfg["mail_send_interval_ms"]))
	if err != nil || n <= 0 {
		return 0
	}
	return time.Duration(n) * time.Millisecond
}

// renderForUser 对齐 MailBatchService::renderForUser。
func (d *MailDomain) renderForUser(ctx context.Context, body string, user MailUser, now time.Time) string {
	limit := user.TrafficLimit
	used := user.TrafficUsed
	percent := "0"
	if limit > 0 {
		percent = formatPHPPercent(used, limit)
	}
	expireDate := "—"
	daysLeft := "0"
	if user.ExpiredAt != nil {
		expireDate = user.ExpiredAt.UTC().Format("2006-01-02")
		daysLeft = strconv.Itoa(daysLeftFrom(now, *user.ExpiredAt))
	}
	planName := "无"
	if user.PlanName != nil && *user.PlanName != "" {
		planName = *user.PlanName
	}
	subURL := ""
	if user.Token != "" {
		// 站点配了对外公开地址（sub_public_url）就用它；没配/读失败走主域名。
		// pub 为空时才查 domains —— 没配时走的还是改造前那条路，输出逐字节一致。
		pub := d.publicSubBase(ctx)
		domain := ""
		if pub == "" {
			domain = d.primaryDomain(ctx)
		}
		subURL = absoluteSubURLFrom(pub, domain, user.Token)
	}
	siteTitle := d.siteTitle(ctx)
	vars := map[string]string{
		"{{email}}":         user.Email,
		"{{user_id}}":       strconv.FormatUint(user.ID, 10),
		"{{site_title}}":    siteTitle,
		"{{used}}":          formatBytesPHP(used),
		"{{limit}}":         formatBytesPHP(limit),
		"{{percent}}":       percent,
		"{{plan_name}}":     planName,
		"{{expire_date}}":   expireDate,
		"{{days_left}}":     daysLeft,
		"{{subscribe_url}}": subURL,
	}
	out := body
	for k, val := range vars {
		out = strings.ReplaceAll(out, k, val)
	}
	return out
}

// absoluteSubURL 把订阅链接拼成绝对地址（https://<主域>/api/sub/<token>）。
//
// 邮件在第三方客户端/手机里打开，相对路径没有 origin，点开只会是空白页。
// 主域名查不到时退回相对路径（不报错）：不能让「还没配域名」把整批发信变成失败。
func absoluteSubURL(primaryDomain, token string) string {
	rel := "/api/sub/" + token
	domain := strings.TrimSpace(primaryDomain)
	if domain == "" {
		return rel
	}
	return "https://" + domain + rel
}

// absoluteSubURLFrom 拼订阅绝对地址：优先站点对外公开地址，没配则走主域名（旧行为）。
//
// publicURL 为空（没配/读失败/归一化后不可用）时输出必须与改造前逐字节一致。
func absoluteSubURLFrom(publicURL, primaryDomain, token string) string {
	if base := subPublicBase(publicURL); base != "" {
		return base + "/api/sub/" + token
	}
	return absoluteSubURL(primaryDomain, token)
}

// subPublicBase 归一化站点对外公开地址（site_configs.sub_public_url）。
//
// 规则（admin / task / openapi 三处是同一份实现，必须逐字符一致）：
//   - 去首尾空白；
//   - 不含 "://" 视为裸域名，先补 "https://"；
//   - 末尾的 '/' 全部去掉；
//   - 归一化后只剩 scheme（误配 "https://"、"/"）→ 返回空串当没配。
//
// 返回空串表示没配：调用方必须保持改造前的行为（主域名 / 相对路径），
// 不能因为配了个坏值把订阅链接拼成 https:///api/sub/...
func subPublicBase(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	s = strings.TrimRight(s, "/")
	if s == "https:" || s == "http:" {
		return ""
	}
	return s
}

// publicSubBase 读 site_configs.sub_public_url 并归一化。
//
// 读配置失败只记日志、返回空串：发信不能被一次配置查询失败拖垮，
// 链接退回主域名/相对路径即可（改造前就是这么拼的）。
func (d *MailDomain) publicSubBase(ctx context.Context) string {
	cfg, err := d.store.MailConfigMany(ctx, []string{"sub_public_url"})
	if err != nil {
		d.logger.Printf("admin 读订阅公开地址失败，订阅链接按主域名处理: %v", err)
		return ""
	}
	return subPublicBase(cfg["sub_public_url"])
}

// primaryDomain 取主域名（domains 表 is_primary=1 且 enabled=1 的第一行）。
//
// store 未实现 PrimaryDomain（局部单测的窄 fake）或查询失败时返回空串：
// 调用方退回相对链接，发信本身不受影响。
func (d *MailDomain) primaryDomain(ctx context.Context) string {
	src, ok := d.store.(PrimaryDomainStore)
	if !ok {
		return ""
	}
	domain, err := src.PrimaryDomain(ctx)
	if err != nil {
		d.logger.Printf("读取主域名失败，订阅链接退回相对路径: %v", err)
		return ""
	}
	return domain
}

// PrimaryDomainStore 是可选能力：邮件域发信时要拼绝对订阅链接。
// 故意不并进 MailStore —— 窄 fake 与既有实现不用跟着改。
type PrimaryDomainStore interface {
	PrimaryDomain(ctx context.Context) (string, error)
}

func (d *MailDomain) siteTitle(ctx context.Context) string {
	cfg, err := d.store.MailConfigMany(ctx, []string{"site_title"})
	if err != nil {
		return "ControlHub"
	}
	if cfg["site_title"] == "" {
		return "ControlHub"
	}
	return cfg["site_title"]
}

// formatPHPPercent 对齐 `round($used / $limit * 100, 1)` 的字符串形态。
func formatPHPPercent(used, limit int64) string {
	p := math.Round(float64(used)/float64(limit)*100*10) / 10
	return strconv.FormatFloat(p, 'f', -1, 64)
}

// daysLeftFrom 对齐 `(int) ceil(now()->diffInDays($user->expired_at, false))`。
func daysLeftFrom(now, expired time.Time) int {
	days := expired.Sub(now).Hours() / 24
	return int(math.Ceil(days))
}

// formatBytesPHP 对齐 MailBatchService::formatBytes。
func formatBytesPHP(bytes int64) string {
	if bytes <= 0 {
		return "0 B"
	}
	units := []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	n := float64(bytes)
	for n >= 1024 && i < len(units)-1 {
		n /= 1024
		i++
	}
	r := math.Round(n*100) / 100
	return strconv.FormatFloat(r, 'f', -1, 64) + " " + units[i]
}

// ---- 按月定时发信 ----

var scheduleMailKeys = []string{"schedule_mail_enabled", "schedule_mail_day", "schedule_mail_time", "schedule_mail_config"}

// mailScheduleConfig 对齐 GET /admin-api/email/schedule-mail（MailScheduleService::config）。
func (d *MailDomain) mailScheduleConfig(c *gin.Context) {
	cfg, err := d.store.MailConfigMany(ctxOf(c), scheduleMailKeys)
	if err != nil {
		d.failServer(c, "读取定时发信配置", err)
		return
	}
	d.success(c, d.scheduleConfigView(cfg))
}

func (d *MailDomain) scheduleConfigView(cfg map[string]string) *jsObj {
	day := 1
	if s := cfg["schedule_mail_day"]; s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			day = n
		}
	}
	t := cfg["schedule_mail_time"]
	if t == "" {
		t = "09:00"
	}
	out := &jsObj{}
	out.put("enabled", cfg["schedule_mail_enabled"] == "1")
	out.put("day", day)
	out.put("time", t)
	out.put("config", decodeScheduleConfig(cfg["schedule_mail_config"]))
	return out
}

// decodeScheduleConfig 对齐 `json_decode($raw, true) ?: []`（坏 JSON / 空串 → 空对象）。
func decodeScheduleConfig(raw string) *jsObj {
	out := &jsObj{}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return out
	}
	dec := newJSONDecoder(raw)
	var generic map[string]any
	if err := dec.Decode(&generic); err != nil {
		return out
	}
	// 保序：PHP json_decode 保键序，这里按字典序稳定输出（前端按字段名取值）
	for _, k := range sortedKeys(generic) {
		out.put(k, normalizeJSONValue(generic[k]))
	}
	return out
}

func normalizeJSONValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := &jsObj{}
		for _, k := range sortedKeys(t) {
			out.put(k, normalizeJSONValue(t[k]))
		}
		return out
	case []any:
		out := make(jsArr, 0, len(t))
		for _, item := range t {
			out = append(out, normalizeJSONValue(item))
		}
		return out
	default:
		return v
	}
}

// mailSaveScheduleConfig 对齐 PUT /admin-api/email/schedule-mail（MailScheduleService::save）。
func (d *MailDomain) mailSaveScheduleConfig(c *gin.Context) {
	data := jsonInput(c)
	v := newValidator(ctxOf(c), data)
	v.field("enabled", "nullable", "boolean")
	v.field("day", "nullable", "integer", "min:1")
	v.field("time", "nullable", "string", "regex:/^([01]\\d|2[0-3]):[0-5]\\d$/")
	v.field("config", "nullable", "array")
	if !v.passes() {
		if err := v.storeFailure(); err != nil {
			d.failServer(c, "校验定时发信配置", err)
			return
		}
		d.failValidation(c, v.summary())
		return
	}

	// config.* 子字段：共享校验器按字面键查值，这里手工展开校验（与 Laravel 点号规则同语义）
	var subErrs []string
	sub, _ := data["config"].(map[string]any)
	checkSub := func(name, rule string, allow func(any) (bool, string)) {
		val, ok := sub[name]
		if !ok || val == nil {
			return
		}
		ok2, msg := allow(val)
		if !ok2 {
			subErrs = append(subErrs, msg)
		}
	}
	checkSub("subject", "", func(val any) (bool, string) {
		s, ok := inputString(val)
		if !ok {
			return false, "The config.subject field must be a string."
		}
		if len([]rune(s)) > 255 {
			return false, "The config.subject field must not be greater than 255 characters."
		}
		return true, ""
	})
	checkSub("body", "", func(val any) (bool, string) {
		s, ok := inputString(val)
		if !ok {
			return false, "The config.body field must be a string."
		}
		if len([]rune(s)) > 65535 {
			return false, "The config.body field must not be greater than 65535 characters."
		}
		return true, ""
	})
	checkSub("mode", "", func(val any) (bool, string) {
		s, ok := inputString(val)
		if !ok || !containsString([]string{"all", "filter", "single"}, s) {
			return false, "The selected config.mode is invalid."
		}
		return true, ""
	})
	checkSub("plan_id", "", func(val any) (bool, string) {
		if !phpIntegerPasses(val) {
			return false, "The config.plan_id field must be an integer."
		}
		return true, ""
	})
	checkSub("plan_ids", "", func(val any) (bool, string) {
		arr, ok := val.([]any)
		if !ok {
			return false, "The config.plan_ids field must be an array."
		}
		// 元素逐个校验（checkSub 按字面键查值，`plan_ids.*` 这种通配在这里查不到，
		// 所以放在数组分支里做，语义等价于 Laravel 的 plan_ids.* 规则）。
		for _, item := range arr {
			if item == nil {
				continue
			}
			if !phpIntegerPasses(item) {
				return false, "The config.plan_ids.* field must be an integer."
			}
		}
		return true, ""
	})
	checkSub("include_no_plan", "", func(val any) (bool, string) {
		if _, ok := val.(bool); !ok {
			return false, "The config.include_no_plan field must be true or false."
		}
		return true, ""
	})
	checkSub("user_status", "", func(val any) (bool, string) {
		s, ok := inputString(val)
		if !ok || !containsString([]string{"all", "normal", "depleted"}, s) {
			return false, "The selected config.user_status is invalid."
		}
		return true, ""
	})
	checkSub("single_query", "", func(val any) (bool, string) {
		s, ok := inputString(val)
		if !ok {
			return false, "The config.single_query field must be a string."
		}
		if len([]rune(s)) > 255 {
			return false, "The config.single_query field must not be greater than 255 characters."
		}
		return true, ""
	})
	if len(subErrs) > 0 {
		d.failValidation(c, validateSummary(subErrs))
		return
	}

	var wasEnabled bool
	{
		cur, err := d.store.MailConfigMany(ctxOf(c), []string{"schedule_mail_enabled"})
		if err != nil {
			d.failServer(c, "读取定时发信配置", err)
			return
		}
		wasEnabled = cur["schedule_mail_enabled"] == "1"
	}

	updates := map[string]string{}
	enabledVal := false
	if val, ok := data["enabled"]; ok {
		enabledVal = inputBool(val)
	}
	updates["schedule_mail_enabled"] = boolAsFlag(enabledVal)

	day := 1
	if val, ok := data["day"]; ok && val != nil {
		day = int(inputInt(val))
	}
	if day < 1 {
		day = 1
	} else if day > 31 {
		day = 31
	}
	updates["schedule_mail_day"] = strconv.Itoa(day)

	t := "09:00"
	if val, ok := data["time"]; ok && val != nil {
		if s, ok2 := inputString(val); ok2 && s != "" {
			if scheduleTimeRe.MatchString(s) {
				t = s
			}
		}
	}
	updates["schedule_mail_time"] = t

	cfgJSON := "{}"
	if raw, ok := data["config"]; ok && raw != nil {
		cfgJSON = encodeScheduleConfig(raw)
	}
	updates["schedule_mail_config"] = cfgJSON

	// 关→开转变：记下开启时刻（DateTimeString 口径）
	if !wasEnabled && enabledVal {
		updates["schedule_mail_armed_at"] = d.now().UTC().Format("2006-01-02 15:04:05")
	}

	if err := d.store.MailConfigSetMany(ctxOf(c), updates); err != nil {
		d.failServer(c, "保存定时发信配置", err)
		return
	}

	cfg, err := d.store.MailConfigMany(ctxOf(c), scheduleMailKeys)
	if err != nil {
		d.failServer(c, "读取定时发信配置", err)
		return
	}
	d.success(c, d.scheduleConfigView(cfg), "定时发信配置已保存")
}

// encodeScheduleConfig 对齐 `json_encode($cfg, JSON_UNESCAPED_UNICODE)`。
func encodeScheduleConfig(raw any) string {
	switch t := raw.(type) {
	case map[string]any:
		obj := &jsObj{}
		// PHP 数组/对象键序 = 提交顺序；Go map 无序，按字典序稳定
		for _, k := range sortedKeys(t) {
			obj.put(k, t[k])
		}
		return string(phpEncode(obj))
	default:
		return string(phpEncode(raw))
	}
}

// ---- 发信日志 ----

// mailLogs 对齐 GET /admin-api/email/logs（手写 pagination，页码**不**夹回最后一页）。
func (d *MailDomain) mailLogs(c *gin.Context) {
	typ := ""
	if s := queryString(c, "type"); s != nil {
		typ = *s
	}
	status := ""
	if s := queryString(c, "status"); s != nil {
		status = *s
	}
	page := int64(1)
	if s := queryString(c, "page"); s != nil {
		if n, err := strconv.Atoi(strings.TrimSpace(*s)); err == nil && n >= 1 {
			page = int64(n)
		}
	}

	// 校验（对齐 $request->validate 的 query 规则）
	if typ != "" && !containsString([]string{"notify", "batch", "test", "schedule", "code"}, typ) {
		d.failValidation(c, "The selected type is invalid.")
		return
	}
	if status != "" && !containsString([]string{"sent", "failed", "skipped"}, status) {
		d.failValidation(c, "The selected status is invalid.")
		return
	}

	filter := MailLogFilter{Type: typ, Status: status}
	rows, total, err := d.store.MailLogPage(ctxOf(c), filter, page, 50)
	if err != nil {
		d.failServer(c, "查询发信日志", err)
		return
	}

	items := make(jsArr, 0, len(rows))
	for i := range rows {
		items = append(items, presentMailLog(&rows[i]))
	}
	lastPage := (total + 50 - 1) / 50
	if lastPage < 1 {
		lastPage = 1
	}
	writeJSON(c, phpEncode(jo(
		"code", 0,
		"msg", "ok",
		"data", items,
		"pagination", jo(
			"current_page", page,
			"last_page", lastPage,
			"total", total,
			"per_page", 50,
		),
	)))
}

// mailCodeLogs 处理 GET /admin-api/mail-logs?type=code&page=&per_page=（任务 D）。
//
// 只支持 type 过滤 + 分页，别的参数一律忽略。返回字段最小集：
// id, type, status, to_email(掩码), scene, error, ip, created_at。
// to_email_hash / to_user_id / batch_id / subject 不对外输出（hash 仅内部审计用）。
func (d *MailDomain) mailCodeLogs(c *gin.Context) {
	typ := ""
	if s := queryString(c, "type"); s != nil {
		typ = strings.TrimSpace(*s)
	}
	page := int64(1)
	if s := queryString(c, "page"); s != nil {
		if n, err := strconv.Atoi(strings.TrimSpace(*s)); err == nil && n >= 1 {
			page = int64(n)
		}
	}
	// per_page 限 10–100，默认 50（与审计页一致；不引入筛选面板）。
	perPage := int64(50)
	if s := queryString(c, "per_page"); s != nil {
		if n, err := strconv.Atoi(strings.TrimSpace(*s)); err == nil {
			perPage = int64(n)
		}
	}
	if perPage < 10 {
		perPage = 10
	}
	if perPage > 100 {
		perPage = 100
	}

	rows, total, err := d.store.MailLogByType(ctxOf(c), typ, page, perPage)
	if err != nil {
		d.failServer(c, "查询发码审计", err)
		return
	}

	items := make(jsArr, 0, len(rows))
	for i := range rows {
		items = append(items, presentMailCodeLog(&rows[i]))
	}
	// 页码越界夹回最后一页（与审计页 successPage 同口径）。
	lastPage := (total + perPage - 1) / perPage
	if lastPage < 1 {
		lastPage = 1
	}
	if page > lastPage {
		page = lastPage
	}
	writeJSON(c, phpEncode(jo(
		"code", 0,
		"msg", "ok",
		"data", items,
		"pagination", jo(
			"current_page", page,
			"last_page", lastPage,
			"total", total,
			"per_page", perPage,
		),
	)))
}

// presentMailCodeLog 是发码审计一行的对外映射（最小字段集）。
func presentMailCodeLog(l *MailLogRow) *jsObj {
	return jo(
		"id", l.ID,
		"type", l.Type,
		"status", l.Status,
		"to_email", nullableStr(l.ToEmail),
		"scene", nullableStr(l.Scene),
		"error", nullableStr(l.Error),
		"ip", nullableStr(l.IP),
		"created_at", nullableISO(l.CreatedAt),
	)
}

// presentMailLog 对齐 EmailController::mailLogs 的 map。
func presentMailLog(l *MailLogRow) *jsObj {
	toUserID := any(nil)
	if l.ToUserID != nil {
		toUserID = *l.ToUserID
	}
	batchID := any(nil)
	if l.BatchID != nil {
		batchID = *l.BatchID
	}
	return jo(
		"id", l.ID,
		"type", l.Type,
		"status", l.Status,
		"to_email", nullableStr(l.ToEmail),
		"to_user_id", toUserID,
		"subject", nullableStr(l.Subject),
		"scene", nullableStr(l.Scene),
		"batch_id", batchID,
		"error", nullableStr(l.Error),
		"created_at", nullableISO(l.CreatedAt),
	)
}

// timePtr 便于测试构造。
func timePtr(t time.Time) *time.Time { return &t }
