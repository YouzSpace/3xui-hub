// Package collector 是 P6 采集常驻层：健康检查、机器流量监控、封禁扫描、月重置、对账。
//
// 逐条对齐：
//
//	backend/app/Services/{HealthCheckService,MonitorService,BanService}.php
//	backend/app/Console/Commands/MonthlyResetTrafficCommand.php
//	backend/app/Jobs/{HealthCheckJob,BanCheckJob}.php
//
// 流量落账不在这里：节点 agent 主动 push（HTTP /api/node/push 与 WebSocket 两条通道，
// 口径见 internal/nodeapi/trafficsync.go），面板侧不需要反向拉取。
//
// 口径铁律（.hermes/plans/go-migration/contracts/{behavior,data}-contract.md）：
//   - 快照表字段是 traffic_snapshots.upload / .download；up/down 只是 3x-ui 上报的变量名；
//   - 增量 = 本轮累计 − 上轮快照；本轮 < 上轮 → 计费增量记 0，快照推进为新基准；
//   - 加权 = floor((up_delta+down_delta) × 倍率)，倍率只乘 delta、绝不进快照；
//   - 周期套餐（plan.type='period'）同时累加 monthly_traffic_used；
//   - 封禁永不封号：只关 3x-ui 流量（users.enabled 永真）；
//   - 月重置只清已用流量，next_traffic_reset_at += 30 天，不动套餐时长/额度。
//
// 与其他 Go 模块的边界：
//   - 依赖 P5 驱动（internal/driver/xray）、P0 的 database/sql，
//     以及 internal/nodeapi 的指令 action 常量（裸内核节点只能经 node_api_commands 下发
//     client_list，见 reconcile_bare.go）；
//   - 不碰 handler/admin（P8a/P8b 负责后台入口），不碰 routes.go / cmd（P9 负责调度）；
//   - 时间列一律按库内字面量读写（DSN loc=UTC 打标签、不换算），与 P4/P8 同口径。
package collector

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"controlhub-server/internal/tgbot"
)

// Options 是采集层的构造参数。
type Options struct {
	// DB 是连接池（P0 store.Open 的产物）。
	DB *sql.DB
	// AppKey 是 APP_KEY 解出的 32 字节 AES 密钥（节点 password/api_key 解密用）。
	AppKey []byte
	// Now 可注入（测试固定时间用）；nil 时用 time.Now().UTC()。
	Now func() time.Time
	// Logf 是日志出口（默认丢弃；P9 接 slog 时注入）。
	Logf func(format string, args ...any)
	// TGSender Telegram 通知（节点离线告警；nil 则跳过 TG 推送）。
	TGSender *tgbot.Sender
}

// Collector 是采集层的入口，持有数据库连接与配置。
//
// 无状态：所有任务方法都可以被并发调用（对账靠 node_api_commands 的在途窗口去重）。
type Collector struct {
	db     *sql.DB
	key    []byte
	nowFn  func() time.Time
	logf   func(format string, args ...any)
	tg     *tgbot.Sender
	logger sync.Mutex // 只用于序列化 Logf 调用，避免业务日志交错
	// notifier 是流量用尽通知的接缝（nil = 不发通知）。启动时注入，之后只读。
	notifier MailNotifier
}

// MailNotifier 是「按场景给用户发一封通知邮件」的接缝。
//
// 实现见 internal/task.SceneNotifier（渲染 + 防重 + 邮件队列都在那边），
// 由 cmd/server 组装时注入 —— collector 不 import task（task 已 import collector）。
type MailNotifier interface {
	NotifyScene(ctx context.Context, scene string, userID int64) error
}

// SetMailNotifier 注入通知器（对齐 PHP 里 BanService 直接调 MailNotifyService）。
func (c *Collector) SetMailNotifier(n MailNotifier) {
	c.notifier = n
}

// New 构造采集器。
func New(opts Options) (*Collector, error) {
	if opts.DB == nil {
		return nil, fmt.Errorf("collector: DB 不能为空")
	}
	if len(opts.AppKey) != 32 {
		return nil, fmt.Errorf("collector: AppKey 必须是 32 字节（APP_KEY 解出的 AES-256 密钥）")
	}
	c := &Collector{
		db:    opts.DB,
		key:   opts.AppKey,
		nowFn: opts.Now,
		logf:  opts.Logf,
		tg:    opts.TGSender,
	}
	if c.nowFn == nil {
		c.nowFn = func() time.Time { return time.Now().UTC() }
	}
	if c.logf == nil {
		c.logf = func(string, ...any) {}
	}
	return c, nil
}

// now 返回 UTC 当前时刻（与 Laravel app.timezone=UTC 的 now() 一致）。
func (c *Collector) now() time.Time { return c.nowFn().UTC() }

func (c *Collector) logf_(format string, args ...any) {
	c.logger.Lock()
	defer c.logger.Unlock()
	c.logf(format, args...)
}

// dbDateTime 是 MySQL datetime 字面量（Y-m-d H:i:s，UTC）。
//
// DSN 已 parseTime=true&loc=UTC：Go 读到的时间带 UTC 标签、不做换算，
// 写回时用同一格式，PHP 读到的字符串与写入时完全一致（data-contract §4）。
func dbDateTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05")
}

// envInt 读整数 env（非法/缺失回落 def）。
func envInt(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}
