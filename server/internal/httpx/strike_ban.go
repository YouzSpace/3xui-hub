package httpx

// strike_ban.go 是按 IP 的**累进封禁器**（Issue #187 追加）。
//
// 为什么单独抽出来：404 探测惩罚与全局限流超速都需要「同一个 IP 反复违规就封一段时间」，
// 但两者的**累进节奏不同**（见下方 schedule 说明），所以策略由调用方注入，
// 封禁表、累进计数、遗忘窗口、内存上限这些共性逻辑集中在这里一份。
//
// 设计要点：
//   - 封禁表与累进计数都在进程内（一次内存查找，不打库）—— 被封的 IP 不该再消耗 DB；
//   - 累进计数带「遗忘窗口」：很久不再犯就清零，避免一次误触让正常用户长期背锅；
//   - 表有硬上限：打满时先清过期，仍满则**不封**（宁可漏一次，不误伤）；
//   - 线程安全：调用方可以在任意 goroutine 里用。

import (
	"sync"
	"time"
)

// BanSchedule 按「第几次违规」算出该封多久。strike 从 1 开始。
//
// 两种典型策略：
//   - 404 探测：10min → 20min → 40min → …（翻倍，恶意明确，逐次加重）
//   - 全局限流超速：5min → 5min → 24h（前两次容错，第三次重罚）
type BanSchedule func(strike int) time.Duration

// StrikeBan 是按 IP 的累进封禁器。零值不可用，用 NewStrikeBan 构造。
type StrikeBan struct {
	// schedule 决定每次违规封多久；返回 <= 0 表示本次不封。
	schedule BanSchedule
	// forget 是「多久不再犯就清零累进计数」。
	forget time.Duration
	// maxIPs 是封禁表的硬上限。
	maxIPs int
	// logf 用于记录封禁事件（可为空函数）。
	logf func(string, ...any)
	// tag 用于日志前缀，区分是哪个组件封的（"404探测" / "全局限流"）。
	tag string
	// now 是时钟（测试注入）。
	now func() time.Time

	mu      sync.Mutex
	banned  map[string]time.Time   // ip → 封禁到期时刻
	strikes map[string]banStrike   // ip → 累进记录
}

// banStrike 是一个 IP 的累进记录。
type banStrike struct {
	// level 是已违规次数；下一次违规的封禁时长 = schedule(level+1)。
	level int
	// lastAt 是最近一次违规时刻；距今超 forget 就清零 level。
	lastAt time.Time
}

// StrikeBanOptions 构造参数。
type StrikeBanOptions struct {
	// Schedule 必填；返回 <= 0 表示不封。
	Schedule BanSchedule
	// Forget 是累进计数的遗忘窗口；<= 0 走默认 24h。
	Forget time.Duration
	// MaxIPs 是封禁表上限；<= 0 走默认 20000。
	MaxIPs int
	// Tag 是日志前缀。
	Tag  string
	Now  func() time.Time
	Logf func(string, ...any)
}

// 默认值。
const (
	defaultBanForget = 24 * time.Hour
	defaultBanMaxIPs = 20000
)

// NewStrikeBan 构造累进封禁器；Schedule 为 nil 时返回 nil（调用方据此跳过）。
func NewStrikeBan(opts StrikeBanOptions) *StrikeBan {
	if opts.Schedule == nil {
		return nil
	}
	b := &StrikeBan{
		schedule: opts.Schedule,
		forget:   opts.Forget,
		maxIPs:   opts.MaxIPs,
		tag:      opts.Tag,
		now:      opts.Now,
		logf:     opts.Logf,
		banned:   make(map[string]time.Time),
		strikes:  make(map[string]banStrike),
	}
	if b.forget <= 0 {
		b.forget = defaultBanForget
	}
	if b.maxIPs <= 0 {
		b.maxIPs = defaultBanMaxIPs
	}
	if b.now == nil {
		b.now = time.Now
	}
	if b.logf == nil {
		b.logf = func(string, ...any) {}
	}
	return b
}

// Blocked 报告该 IP 是否处于封禁中，以及还要等多久。只查进程内表，不打库。
func (b *StrikeBan) Blocked(ip string) (bool, time.Duration) {
	if b == nil || ip == "" {
		return false, 0
	}
	now := b.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	until, ok := b.banned[ip]
	if !ok {
		return false, 0
	}
	if !until.After(now) {
		delete(b.banned, ip) // 过期即解封
		return false, 0
	}
	return true, until.Sub(now)
}

// Strike 记一次违规并返回本次封禁时长（0 表示没封）。
//
// 累进：第 n 次违规的时长 = schedule(n)。距上次违规超过 forget 则从第 1 次重新算。
func (b *StrikeBan) Strike(ip string) time.Duration {
	if b == nil || ip == "" {
		return 0
	}
	now := b.now()

	b.mu.Lock()
	if len(b.banned) >= b.maxIPs {
		for k, t := range b.banned {
			if !t.After(now) {
				delete(b.banned, k)
			}
		}
		if len(b.banned) >= b.maxIPs {
			b.mu.Unlock()
			return 0 // 表满：不封（宁可漏一次，不误伤）
		}
	}

	rec := b.strikes[ip]
	if rec.lastAt.IsZero() || now.Sub(rec.lastAt) > b.forget {
		rec.level = 0 // 遗忘窗口外：改过自新，从第一次重新算
	}
	rec.level++
	rec.lastAt = now
	b.strikes[ip] = rec

	dur := b.schedule(rec.level)
	if dur <= 0 {
		b.mu.Unlock()
		return 0
	}
	until := now.Add(dur)
	b.banned[ip] = until
	level := rec.level
	b.mu.Unlock()

	b.logf("%s封禁 ip=%s 第%d次 时长%v 至%s",
		b.tag, ip, level, dur.Round(time.Second), until.Format(time.RFC3339))
	return dur
}

// Reset 清掉某个 IP 的累进计数与封禁（用于「验证通过后不再惩罚」的场景）。
func (b *StrikeBan) Reset(ip string) {
	if b == nil || ip == "" {
		return
	}
	b.mu.Lock()
	delete(b.strikes, ip)
	delete(b.banned, ip)
	b.mu.Unlock()
}
