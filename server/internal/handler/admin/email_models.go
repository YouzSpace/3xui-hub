package admin

// 管理端邮件域（P8c）的类型与依赖。
//
// 逐条对齐 backend/app/Http/Controllers/Admin/EmailController.php 与
// backend/app/Services/{MailNotifyService,MailScheduleService,MailBatchService,SimpleMailerService}.php。

import (
	"context"
	"log"
	"time"
)

// ---- SiteConfig 键（EmailController::KEYS + MailNotifyService::CONFIG_KEYS + MailScheduleService）----

// emailConfigKeys 对齐 EmailController::KEYS（show/save 的完整键集，保序）。
var emailConfigKeys = []string{
	"smtp_host",
	"smtp_port",
	"smtp_username",
	"smtp_password", // 加密存储
	"smtp_encryption",
	"smtp_from_name",
	"email_template",
	"register_email_verify",
	"register_email_allowed_domains", // 注册邮箱域名白名单（逗号分隔，空=不限制）
	"register_email_blocked_domains", // 一次性邮箱黑名单（逗号分隔，优先于白名单）
	"verify_mail_sender",             // 验证码发信用哪个账号：pool（默认）或池账号 id
	"mail_rate_limit_enabled",
	"mail_rate_per_minute",
	"mail_send_interval_ms", // 串行 worker 两封之间的间隔（毫秒，默认 0 = 不等）
	"rate_code_interval",
	"rate_code_per_day",
	"rate_code_ip_hourly",
	"rate_verify_max_attempts",
	"rate_verify_lock_seconds",
	"rate_login_max_attempts",
	"rate_login_lock_seconds",
	"rate_register_ip_hourly",
}

// mailNotifyScenes 对齐 MailNotifyService::SCENES（保序）。
var mailNotifyScenes = []string{"traffic_exhausted", "traffic_almost", "expiring", "expired"}

// mailNotifySceneDefaults 是每个场景的出厂标题/正文/收件人。
var mailNotifySceneDefaults = map[string]struct {
	Label string
	Title string
	Body  string
	To    string
}{
	"traffic_exhausted": {
		Label: "流量用尽",
		Title: "您的流量已用尽",
		Body:  "<p>您好，</p><p>您的流量已用尽，流量已被暂停。请续费或重置流量后继续使用。</p>",
		To:    "user",
	},
	"traffic_almost": {
		Label: "流量即将用尽",
		Title: "您的流量即将用尽",
		Body:  "<p>您好，</p><p>您的流量已使用 {{percent}}%，请及时续费，避免服务中断。</p>",
		To:    "user",
	},
	"expiring": {
		Label: "套餐即将到期",
		Title: "您的套餐即将到期",
		Body:  "<p>您好，</p><p>您的套餐将于 {{expire_date}} 到期（剩余 {{days_left}} 天），请及时续费。</p>",
		To:    "user",
	},
	"expired": {
		Label: "套餐已到期",
		Title: "您的套餐已到期",
		Body:  "<p>您好，</p><p>您的套餐已于 {{expire_date}} 到期，流量已关闭。续费后可继续使用。</p>",
		To:    "user",
	},
}

// MailLog type 常量（对齐 MailLog 模型）。
const (
	mailLogTypeNotify   = "notify"
	mailLogTypeBatch    = "batch"
	mailLogTypeTest     = "test"
	mailLogTypeSchedule = "schedule"

	mailLogStatusSent   = "sent"
	mailLogStatusFailed = "failed"
)

// MailUser 是收件人解析需要的用户列（对齐 MailBatchService::recipientQuery 的 with('plan')）。
type MailUser struct {
	ID                  uint64
	Email               string
	Token               string
	PlanName            *string
	TrafficLimit        int64
	TrafficUsed         int64
	MonthlyTrafficUsed  int64
	MonthlyTrafficLimit int64
	ExpiredAt           *time.Time
}

// MailLogRow 是 mail_logs 一行。
//
// ToUserID 按模型 cast 输出 integer；列本身是 string，空串视作 null。
type MailLogRow struct {
	ID          uint64
	Type        string
	Status      string
	ToEmail     *string
	ToEmailHash *string // 收件人邮箱 HMAC-SHA256（任务 D，审计用；不对外输出）
	ToUserID    *int64
	Subject     *string
	Scene       *string
	BatchID     *int64
	Error       *string
	IP          *string // 发起发码请求的客户端 IP（任务 D）
	CreatedAt   *time.Time
}

// MailLogFilter 是发信日志的筛选（GET /admin-api/email/logs）。
type MailLogFilter struct {
	Type   string // notify|batch|test|schedule，空 = 不筛
	Status string // sent|failed，空 = 不筛
}

// MailRecipientFilter 是批量发信的收件人筛选（mode=all|filter）。
//
// 所有分支都隐含两条硬条件（封禁与无邮箱的人永不收信）：
//   - u.enabled = 1       —— 被封禁的账号不发（产品口径，见 mailBatchSend）
//   - u.email 非空         —— users.email 列可空，空邮箱发不出去，扫进来还会让整批失败
type MailRecipientFilter struct {
	// PlanIDs 限定套餐（可多选）；空 = 不限套餐。
	PlanIDs []int64
	// NoPlan 表示「未购买过套餐」（u.plan_id IS NULL）。
	// 与 PlanIDs 同时给 → (plan_id IN (...) OR plan_id IS NULL)：套餐多选里勾了「未购买过套餐」。
	NoPlan     bool
	UserStatus string // all（全部已启用用户）|normal（正常：未过期且未超量）|depleted（已耗尽：过期或超量）；空按 normal
}

// MailBatchProgress 是一个批次的发送进度（GET /admin-api/email/batch-progress）。
//
// 分母没法从库里反推得完全准确（收件人集合会随用户状态变化），所以两套都给：
// Sent+Failed 是库里的既成事实，Total/Remaining 是本批入队时的 total 与队列内存水位。
type MailBatchProgress struct {
	BatchID int64
	// Total 是入队时算出的总封数（前端发 batch-send 时拿到的 total，可传回来做分母）。
	Total int64
	// Sent / Failed 是库里该批次已落库的封数。
	Sent   int64
	Failed int64
	// FirstAt / LastAt 是该批次首/末封的落库时刻。
	FirstAt *time.Time
	LastAt  *time.Time
	// Queued 是队列里还没取出的封数（进程内存水位，重启归零）。
	Queued int64
	// Sending 是正在发的那封（0/1）。
	Sending int64
	// QueueFailed 是本次进程启动以来发信失败的封数（含非本批）。
	QueueFailed int64
}

// MailBatch 是 mail_batches 一行（一条手动发信任务）。
//
// 排队中的封数只活在进程内存里，刷新页面 / 重启进程就没了；
// 任务的总量、收件方式、标题落这张表，进度再由 mail_logs 的 sent/failed 现算，
// 这样「刷新后还能看到发到哪了」不依赖浏览器里的 batchResult。
type MailBatch struct {
	BatchID   int64
	Kind      string // manual
	Mode      string // single / filter / all
	Subject   string
	Total     int64
	CreatedAt *time.Time
}

// mailBatchStore 是「发信任务持久化」的可选能力。
//
// 不并进 MailStore：测试里的窄 fake 按需实现，不实现就退回到老的内存进度的行为，
// 不会因为新增方法而让一堆现有 fake 编译不过。
type mailBatchStore interface {
	CreateMailBatch(ctx context.Context, b MailBatch) error
	MailBatchList(ctx context.Context, limit int64) ([]MailBatch, error)
	MailBatchByID(ctx context.Context, batchID int64) (*MailBatch, error)
}

// MailStore 是邮件域对数据库的全部依赖。
type MailStore interface {
	// SiteConfig 读写（键值表；缺失键读出空串，与 SiteConfig::getMany 一致）
	MailConfigMany(ctx context.Context, keys []string) (map[string]string, error)
	MailConfigSetMany(ctx context.Context, kv map[string]string) error

	// 收件人解析
	MailUserByLogin(ctx context.Context, query string) (*MailUser, error) // 邮箱精确或 ID 精确
	MailRecipients(ctx context.Context, f MailRecipientFilter, now time.Time) ([]MailUser, error)

	// 发信日志
	MailLogPage(ctx context.Context, f MailLogFilter, page, perPage int64) ([]MailLogRow, int64, error)
	// MailLogByType 按 type 分页取日志（任务 D 的发码审计，GET /admin-api/mail-logs）。
	MailLogByType(ctx context.Context, typ string, page, perPage int64) ([]MailLogRow, int64, error)
	CreateMailLog(ctx context.Context, row MailLogRow) error
	// MailBatchProgress 按 batch_id 聚合已发/失败（批量发信进度条用）。
	MailBatchProgress(ctx context.Context, batchID int64) (*MailBatchProgress, error)

	// SMTP 账号池
	SMTPAccountStore
}

// SMTPSettings 是一次发信要使用的 SMTP 配置（密码已解密）。
type SMTPSettings struct {
	Host       string
	Port       int
	Username   string
	Password   string
	Encryption string // tls|ssl|none
	FromName   string
}

// MailTransport 是发信接缝（对齐 SimpleMailerService::send / Mail::html）。
//
// Go 侧「forgetMailers」的等价物：**每次发送都由调用方把新解出来的 SMTPSettings 传进来**，
// 不在 Transport 内缓存连接配置 —— 改 mail 配置后下一封信立即生效，不会复用旧 mailer。
type MailTransport interface {
	Send(cfg SMTPSettings, to, subject, htmlBody string) error
}

// MailJob 是一封待发信（对齐 SendMailJob 的入参）。
type MailJob struct {
	ToEmail      string
	Subject      string
	HTMLBody     string
	Type         string // notify|batch|test|schedule
	UserID       *uint64
	BatchID      *int64
	Scene        *string
	// DelaySeconds 是「相对入队时刻的最早可发偏移」（秒），不是每封之间要睡的秒数。
	DelaySeconds int
	// EnqueuedAt 是入队时刻，worker 用它把 DelaySeconds 换算成绝对时刻，避免延迟逐封累加。
	// 由队列在 Enqueue 时补（调用方零值即可）。
	EnqueuedAt time.Time
}

// MailQueue 是队列接缝（PHP 的 SendMailJob::dispatch）。
type MailQueue interface {
	Enqueue(job MailJob) error
}

// MailQueueStater 是可选接口：队列若能报实时水位就实现它（系统监控页用）。
//
// goroutine 队列不落库（jobs 表恒 0 行），所以监控页的数字只能由队列自己报。
type MailQueueStater interface {
	Stats() MailQueueStats
}

// MailQueueBatchStater 是可选接口：队列若能按批次报水位就实现它（批次进度条用）。
//
// 与 MailQueueStater 分开是因为 Stats() 是**整条队列**的水位：批量发信 A 在跑时
// 另一批 B 或定时通知邮件也在同一条队列里，拿全局 Pending 当某批的分母会让
// total 虚高、done 迟迟不到位。进度条只要本批的数字。
type MailQueueBatchStater interface {
	BatchState(batchID int64) MailQueueBatchState
}

// MailDeps 是邮件域的依赖清单。
type MailDeps struct {
	Store     MailStore
	Transport MailTransport
	Queue     MailQueue
	// AppKey 用于 Crypt::encryptString / decryptString（smtp_password）。
	AppKey []byte
	Now    func() time.Time
	Logger loggerLike
}

// MailDomain 是邮件域的 HTTP 入口。
type MailDomain struct {
	store     MailStore
	transport MailTransport
	queue     MailQueue
	appKey    []byte
	now       func() time.Time
	logger    loggerLike
}

// NewMailDomain 组装邮件域。Transport / Queue 为空时用真实实现（不是 noop 假成功）：
//   - Transport 空 → NewSMTPTransport（net/smtp 真实发信）；
//   - Queue 空 → newMailQueue（单 goroutine 串行 + DelaySeconds + mail_send_interval_ms 封间隔，
//     执行体是 m.deliver）。
//
// 测试可注入 mock 覆盖两者；nil 不再退化为「记日志后假装成功」。
func NewMailDomain(d MailDeps) *MailDomain {
	if d.Store == nil {
		panic("admin: MailStore 不能为空")
	}
	now := d.Now
	if now == nil {
		now = time.Now
	}
	logger := d.Logger
	if logger == nil {
		logger = log.Default()
	}
	transport := d.Transport
	if transport == nil {
		transport = NewSMTPTransport(logger)
	}
	m := &MailDomain{
		store:     d.Store,
		transport: transport,
		appKey:    d.AppKey,
		now:       now,
		logger:    logger,
	}
	queue := d.Queue
	if queue == nil {
		queue = newMailQueue(m.deliver, logger, m.mailSendInterval)
	}
	m.queue = queue
	return m
}

// MailQueue 暴露邮件队列（单 goroutine 串行），供 commandRunner 的定时通知邮件
// （mail:notify-scan / mail:schedule-scan）复用同一队列，避免各自起 worker 并发发信。
func (d *MailDomain) MailQueue() MailQueue { return d.queue }

// QueueStats 报告邮件队列实时水位（实现 MailQueueCounter，供系统监控页显示）。
//
// 队列不是 goroutine 实现（测试注入的 mock）时返回零值 + false，调用方可回退到库表口径。
func (d *MailDomain) QueueStats() (MailQueueStats, bool) {
	if stater, ok := d.queue.(MailQueueStater); ok {
		return stater.Stats(), true
	}
	return MailQueueStats{}, false
}
