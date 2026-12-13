package admin

// login_guard.go 是管理端登录失败的限流与锁定（POST /admin-api/login）。
//
// 为什么单独一套、不复用 api 包的 RateGuardService：
// api 的 rateLimiter 绑在 api.Handler 的 cache 上，admin 包拿不到 cache；
// 管理端登录只有「用户名 + 来源 IP + 全站」三个维度，不需要 site_configs 那套可调阈值。
//
// 语义：
//   - 账号维度（user:用户名）：失败数到阈值即锁，锁定期取剩余时长 —— 与原来一致；
//   - 来源 IP 维度有两道闸门：
//       a. 每分钟尝试次数上限（默认 30 次/分钟，env ADMIN_LOGIN_IP_PER_MINUTE）：
//          挡瞬时爆破；超限只回 429、窗口到期即恢复，不会把「同一出口 IP 后面的
//          所有管理员」锁死；
//       b. 失败滑动窗口（默认 10 分钟内 10 次失败，env ADMIN_LOGIN_IP_FAIL_MAX /
//          ADMIN_LOGIN_IP_FAIL_WINDOW_SECONDS）：挡 issue #142 实测的慢速撞库 ——
//          每 15~20 秒一次、每次换个用户名，账号维度到不了阈值，每分钟 30 次也
//          到不了。窗口内失败数到上限即持续拒，直到最老一次失败滑出窗口才放行；
//   - 全站维度（issue #142 剩余部分）：所有来源 IP 合计的失败数在短窗口内到阈值，
//     整站冷却一段时间（默认 5 分钟内 100 次失败 → 冷却 120 秒；env
//     ADMIN_LOGIN_GLOBAL_FAIL_MAX / ADMIN_LOGIN_GLOBAL_FAIL_WINDOW_SECONDS /
//     ADMIN_LOGIN_GLOBAL_COOLDOWN_SECONDS）。冷却内所有登录请求直接 429、不查库、
//     也不再计数 —— 挡「轮换 CDN 出口 IP、每个 IP 只失败 1~2 次」的撞库：账号维度
//     到不了 5 次，IP 维度的失败窗口与每分钟上限也都到不了，只有合计速率抓得住。
//     冷却到期即恢复（刻意不做「锁到窗口滑空」：否则攻击者一次冲动就能把全站锁上
//     十几分钟）；冷却结束后若窗口内失败数仍在上限之上，下一次失败会立刻
//     重新触发一轮冷却 —— 攻击者被压到「每轮冷却最多再试一次」，正常管理员只要密码
//     正确就能立刻登录（成功登录不计数、也不清全站窗口，否则握一个合法账号即可刷掉
//     全站计数）；
//   - 账号 / IP 维度判定（blocked）排在查库之前 —— 锁定期内连正确密码也拒，且不做任何
//     凭据比对；全站维度例外：它只把「失败响应」升级为 429，**绝不拦截凭据校验**，
//     否则任何能制造 100 次失败的第三方都能让正确密码的管理员登不进来（M11 DoS）；
//   - 账号不存在、密码错误、2FA 输错共用同一套计数（对外文案见 handler）；
//   - 登录成功清掉账号维度的失败计数（IP / 全站维度不因成功而重置）；
//   - 计数只在内存（进程重启即清空），惰性清理过期项 + 条目数硬上限，防止被灌大内存；
//   - 登录失败的审计由 recordFailure 返回的汇总事件驱动：同一来源 IP 在一个失败窗口
//     内只落一条 type='system' 记录（带次数），不再一次失败一行 —— 否则一次爆破
//     就能把 operation_logs 灌满（issue #142 第 3 条：18,756 行失败登录占全表 92.5%）。
//
// 为什么 IP 维度必须短窗口：nginx 把 $remote_addr 写进 X-Forwarded-For，而
// set_real_ip_from 只认 Cloudflare 网段。站点挂在阿里云/腾讯云等非 CF 的 CDN 后面时，
// $remote_addr 是 CDN 节点 IP，全站共享「一个 IP」。此时若 IP 维度还按失败数锁 900 秒，
// 攻击者随便编个用户名打 5 次就能把全体管理员锁 15 分钟 —— 一个真实用户名都不用知道。
//
// 计数窗口与锁定期共用一个到期时刻：每次失败把该键的到期时刻推到 now+锁定时长，
// 到期即整条删除（失败数归零）。因此「N 次失败」要求在锁定时长内连续发生，
// 第 N 次失败起到期为止就是锁定期。IP 分钟窗口同理：首次尝试开窗，窗口固定 1 分钟，
// 窗口内累计尝试次数，到期整条删除。
//
// IP 失败窗口是另一种形态 —— 真正的滑动窗口：存最近 window 内的失败时刻，
// 每次判定先丢掉滑出的，再看剩下的是否到上限。不按「固定窗口翻页」是因为
// 攻击者只要把节奏卡在窗口边界就能稳定拿到满额度（实测每 15~20 秒一次）。

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"sync"
	"time"

	"controlhub-server/internal/httpx"
)

const (
	// defaultLoginMaxAttempts / defaultLoginLockSeconds 是未配置 env 时的默认阈值。
	defaultLoginMaxAttempts = 5
	defaultLoginLockSeconds = 900

	// defaultLoginIPPerMinute 是来源 IP 维度的默认上限：每分钟 30 次登录尝试。
	// 取值依据：管理员手工登录每分钟不会超过几次；同一 CDN 出口后面的正常流量
	// 也远低于 30 次/分钟，而窗口只有 60 秒，超限最多等一分钟就恢复。
	defaultLoginIPPerMinute = 30

	// defaultLoginIPFailMax / defaultLoginIPFailWindowSeconds 是来源 IP 维度
	// 「失败滑动窗口」的默认值：10 分钟内累计 10 次失败即持续限流。
	//
	// 取值依据（issue #142 实测：17 天 18,756 次失败，单 IP 每 15~20 秒一次）：
	// 每分钟 3~4 次的上限永远到不了 30 次/分钟，账号维度也到不了 5 次；换成
	// 10 分钟 / 10 次后，同一 IP 最多撑 2~3 分钟就会被挡住，之后只能按窗口衰减
	// 的节奏继续（约 1 次/分钟）。对正常管理员仍是保守值：同一出口（含 CDN 共享
	// 出口）10 分钟内失败 10 次极罕见，且命中后最长等 10 分钟，不会像账号维度
	// 那样锁满 900 秒。
	defaultLoginIPFailMax           = 10
	defaultLoginIPFailWindowSeconds = 600

	// defaultLoginGlobalFailMax / defaultLoginGlobalFailWindowSeconds /
	// defaultLoginGlobalCooldownSeconds 是全站维度（所有来源 IP 合计）的默认值：
	// 5 分钟内全站累计 100 次登录失败 → 整站冷却 120 秒。
	//
	// 取值依据（issue #142 实测：轮换 CDN 出口 IP，每个 IP 只失败 1~2 次）：
	// 管理端登录量极小（几个管理员手工登录），5 分钟内 100 次失败只可能是撞库，
	// 正常业务碰不到 —— 这一维只在「合计速率」明显异常时触发，不进正常路径。
	// 冷却只 120 秒且成功登录不受影响：冷却一到期，正常管理员用正确密码立刻能进；
	// 攻击者则每轮冷却最多再试一次（一失败就重新触发冷却）。
	defaultLoginGlobalFailMax           = 100
	defaultLoginGlobalFailWindowSeconds = 300
	defaultLoginGlobalCooldownSeconds   = 120

	// envAdminLoginMaxAttempts / envAdminLoginLockSeconds / envAdminLoginIPPerMinute /
	// envAdminLoginIPFailMax / envAdminLoginIPFailWindowSeconds /
	// envAdminLoginGlobalFailMax / envAdminLoginGlobalFailWindowSeconds /
	// envAdminLoginGlobalCooldownSeconds 是可调项的变量名。
	envAdminLoginMaxAttempts         = "ADMIN_LOGIN_MAX_ATTEMPTS"
	envAdminLoginLockSeconds         = "ADMIN_LOGIN_LOCK_SECONDS"
	envAdminLoginIPPerMinute         = "ADMIN_LOGIN_IP_PER_MINUTE"
	envAdminLoginIPFailMax           = "ADMIN_LOGIN_IP_FAIL_MAX"
	envAdminLoginIPFailWindowSeconds = "ADMIN_LOGIN_IP_FAIL_WINDOW_SECONDS"

	// 全站维度（issue #142 剩余部分）的三个可调项。
	envAdminLoginGlobalFailMax           = "ADMIN_LOGIN_GLOBAL_FAIL_MAX"
	envAdminLoginGlobalFailWindowSeconds = "ADMIN_LOGIN_GLOBAL_FAIL_WINDOW_SECONDS"
	envAdminLoginGlobalCooldownSeconds   = "ADMIN_LOGIN_GLOBAL_COOLDOWN_SECONDS"

	// loginIPWindow 是 IP 维度「每分钟尝试次数」的计数窗口（固定 1 分钟，不可配）。
	loginIPWindow = time.Minute

	// maxLoginLockSeconds 是锁定时长上限（30 天）：再长就是配错，按非法值回退默认，
	// 同时挡住 time.Duration 溢出。
	maxLoginLockSeconds = 30 * 24 * 3600

	// maxLoginIPFailWindowSeconds 是 IP 失败窗口的上限（24 小时）：再长就是配错，
	// 按非法值回退默认，同时挡住 time.Duration 溢出。
	maxLoginIPFailWindowSeconds = 24 * 3600

	// maxLoginGlobalFailMax 是全站失败阈值的上限（10 万次）：再大就是配错，按非法值
	// 回退默认。全站窗口要为每次失败存一个时间戳，阈值即这个切片的长度上限
	// （10 万项约 2MB 量级），不设上限等于把内存交给配错的人。
	maxLoginGlobalFailMax = 100000

	// maxLoginGlobalFailWindowSeconds / maxLoginGlobalCooldownSeconds 是全站窗口与
	// 冷却的上限（24 小时）：超了按配错回退默认，同时挡住 time.Duration 溢出。
	maxLoginGlobalFailWindowSeconds = 24 * 3600
	maxLoginGlobalCooldownSeconds   = 24 * 3600

	// loginGuardMaxEntries 是计数表条目上限。正常量级（几个管理员 + 少量来源 IP）
	// 远用不到，它挡的是「拿海量不同 IP / 用户名灌计数表」的撑内存手法。
	loginGuardMaxEntries = 20000

	// loginGuardSweepInterval 是惰性清理的最小间隔（不挂后台 goroutine，
	// 下一次登录请求到来时顺手扫一遍）。
	loginGuardSweepInterval = time.Minute
)

// loginAttempt 是单个维度（某用户名，或某来源 IP 的每分钟尝试）的计数。
type loginAttempt struct {
	hits      int
	expiresAt time.Time // 账号维度：最后一次失败 + 锁定时长；IP 维度：窗口结束时刻
}

// loginIPFailureWindow 是单个来源 IP 的失败滑动窗口（只记失败，不记成功）。
//
// 用时间戳切片而不是「固定窗口计数」：慢速撞库每 15~20 秒一次，固定窗口到点
// 清零等于重新给满额度；滑动窗口里只要最近 window 内还留着 max 次失败就继续拒，
// 且最老一次失败过期后才逐个放行。
type loginIPFailureWindow struct {
	failures []time.Time         // 窗口内的失败时刻，升序
	users    map[string]struct{} // 窗口内涉及的用户名（去重，审计汇总用）
	audited  bool                // 本窗口是否已落过汇总审计（同一 IP 一个窗口只落一条）
}

// loginAuditEvent 是一条「登录失败到阈值」的汇总（由 recordFailure 返回）。
// 一个来源 IP 在一个失败窗口内最多产生一条，handler 据此落 operation_logs
// （type='system'），取代原先「每次失败一行 admin 明细」的写法。
type loginAuditEvent struct {
	IP            string        // 来源 IP（空表示没取到）
	Username      string        // 触发这次汇总的用户名（归一化后的样本）
	IPFailures    int           // 该 IP 在当前失败窗口内的失败次数
	Accounts      int           // 窗口内涉及的账号数
	Window        time.Duration // 失败窗口长度
	IPLimited     bool          // 触发原因：来源 IP 失败次数达到上限
	AccountLocked bool          // 触发原因：该用户名达到账号维度阈值
}

// loginGuard 是登录失败计数器。并发安全（一次登录可能同时被两个请求命中）。
type loginGuard struct {
	mu               sync.Mutex
	entries          map[string]*loginAttempt         // "user:" 失败计数 + "ip:" 每分钟尝试计数
	ipFailures       map[string]*loginIPFailureWindow // 来源 IP 的失败滑动窗口
	globalFailures   []time.Time                      // 全站失败滑动窗口（所有 IP 合计，升序）
	globalBlockUntil time.Time                        // 全站冷却截止时刻（零值 / 已过 = 未触发）
	now              func() time.Time
	maxAttempts      int
	lockFor          time.Duration
	ipPerMinute      int
	ipFailMax        int
	ipFailWindow     time.Duration
	globalFailMax    int
	globalFailWindow time.Duration
	globalCooldown   time.Duration
	maxEntries       int
	lastSweep        time.Time

	// enabled 是 rate_admin_login_enabled 的运行时值：false 时跳过全部锁定（仍记录失败审计）。
	enabled bool
}

// newLoginGuardFromEnv 按 env 构造计数器；非法值（非整数 / <=0 / 超上限）回退默认。
func newLoginGuardFromEnv() *loginGuard {
	lockSec := envPositiveInt(envAdminLoginLockSeconds, defaultLoginLockSeconds)
	if lockSec > maxLoginLockSeconds {
		lockSec = defaultLoginLockSeconds
	}
	failWindowSec := envPositiveInt(envAdminLoginIPFailWindowSeconds, defaultLoginIPFailWindowSeconds)
	if failWindowSec > maxLoginIPFailWindowSeconds {
		failWindowSec = defaultLoginIPFailWindowSeconds
	}
	globalFailMax := envPositiveInt(envAdminLoginGlobalFailMax, defaultLoginGlobalFailMax)
	if globalFailMax > maxLoginGlobalFailMax {
		globalFailMax = defaultLoginGlobalFailMax
	}
	globalWindowSec := envPositiveInt(envAdminLoginGlobalFailWindowSeconds, defaultLoginGlobalFailWindowSeconds)
	if globalWindowSec > maxLoginGlobalFailWindowSeconds {
		globalWindowSec = defaultLoginGlobalFailWindowSeconds
	}
	globalCooldownSec := envPositiveInt(envAdminLoginGlobalCooldownSeconds, defaultLoginGlobalCooldownSeconds)
	if globalCooldownSec > maxLoginGlobalCooldownSeconds {
		globalCooldownSec = defaultLoginGlobalCooldownSeconds
	}
	g := newLoginGuard(
		envPositiveInt(envAdminLoginMaxAttempts, defaultLoginMaxAttempts),
		time.Duration(lockSec)*time.Second,
		time.Now,
	)
	g.ipPerMinute = envPositiveInt(envAdminLoginIPPerMinute, defaultLoginIPPerMinute)
	g.ipFailMax = envPositiveInt(envAdminLoginIPFailMax, defaultLoginIPFailMax)
	g.ipFailWindow = time.Duration(failWindowSec) * time.Second
	g.globalFailMax = globalFailMax
	g.globalFailWindow = time.Duration(globalWindowSec) * time.Second
	g.globalCooldown = time.Duration(globalCooldownSec) * time.Second
	return g
}

// newLoginGuard 直接给阈值构造（单测用）。now 为 nil 时用 time.Now。
func newLoginGuard(maxAttempts int, lockFor time.Duration, now func() time.Time) *loginGuard {
	if maxAttempts <= 0 {
		maxAttempts = defaultLoginMaxAttempts
	}
	if lockFor <= 0 {
		lockFor = time.Duration(defaultLoginLockSeconds) * time.Second
	}
	if now == nil {
		now = time.Now
	}
	return &loginGuard{
		entries:          make(map[string]*loginAttempt),
		ipFailures:       make(map[string]*loginIPFailureWindow),
		now:              now,
		maxAttempts:      maxAttempts,
		lockFor:          lockFor,
		ipPerMinute:      defaultLoginIPPerMinute,
		ipFailMax:        defaultLoginIPFailMax,
		ipFailWindow:     defaultLoginIPFailWindowSeconds * time.Second,
		globalFailMax:    defaultLoginGlobalFailMax,
		globalFailWindow: defaultLoginGlobalFailWindowSeconds * time.Second,
		globalCooldown:   defaultLoginGlobalCooldownSeconds * time.Second,
		maxEntries:       loginGuardMaxEntries,
		lastSweep:        now(),
		enabled:          true,
	}
}

// ---- 运行时参数覆盖（安全改造 2026-12，契约 1.4）----
//
// 阈值优先级：site_configs 非空（且合法）> env（构造时的值）> 代码默认。
// 因此从库读到的值只在「合法」时才覆盖：非法值/缺失一律保留构造时的值（即 env 或默认），
// 而不是把它抹回代码默认 —— 那样会悄悄把运维在 env 里调过的阈值丢掉。

// LoginRateConfigKeys 返回管理端登录限流读取的键（供 cmd/server 注入 loader 时复用）。
func LoginRateConfigKeys() []string {
	out := make([]string, len(loginCfgKeys))
	copy(out, loginCfgKeys)
	return out
}

// loginCfgKeys 是本 guard 从 site_configs 读的 8 个参数键 + 1 个开关。
var loginCfgKeys = []string{
	"rate_admin_login_max_attempts",
	"rate_admin_login_lock_seconds",
	"rate_admin_login_ip_per_minute",
	"rate_admin_login_ip_fail_max",
	"rate_admin_login_ip_fail_window_seconds",
	"rate_admin_login_global_fail_max",
	"rate_admin_login_global_fail_window_seconds",
	"rate_admin_login_global_cooldown_seconds",
	"rate_admin_login_enabled",
}

// applyLoginConfig 把 site_configs 里合法（正整数、未超上限）的阈值套到 guard 上。
// 返回值表示是否有任何字段发生变化 —— 调用方据此判断是否值得清空锁状态缓存。
func (g *loginGuard) applyLoginConfig(values map[string]string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	// env 兜底：构造时已写入 env/默认；这里以「当前值」为下一次判非法的回退，
	// 但不把用户显式写成空串的键重置 —— 空串视为「未配置」。
	pick := func(key string, cur, def, max int) int {
		raw, ok := values[key]
		if !ok || raw == "" {
			return cur
		}
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || n <= 0 {
			return cur
		}
		if max > 0 && n > max {
			return cur
		}
		_ = def
		return n
	}

	g.maxAttempts = pick("rate_admin_login_max_attempts", g.maxAttempts, defaultLoginMaxAttempts, 0)
	if secs := pick("rate_admin_login_lock_seconds", int(g.lockFor/time.Second), defaultLoginLockSeconds, maxLoginLockSeconds); secs != int(g.lockFor/time.Second) {
		g.lockFor = time.Duration(secs) * time.Second
	}
	g.ipPerMinute = pick("rate_admin_login_ip_per_minute", g.ipPerMinute, defaultLoginIPPerMinute, 0)
	g.ipFailMax = pick("rate_admin_login_ip_fail_max", g.ipFailMax, defaultLoginIPFailMax, 0)
	if secs := pick("rate_admin_login_ip_fail_window_seconds", int(g.ipFailWindow/time.Second), defaultLoginIPFailWindowSeconds, maxLoginIPFailWindowSeconds); secs != int(g.ipFailWindow/time.Second) {
		g.ipFailWindow = time.Duration(secs) * time.Second
	}
	g.globalFailMax = pick("rate_admin_login_global_fail_max", g.globalFailMax, defaultLoginGlobalFailMax, maxLoginGlobalFailMax)
	if secs := pick("rate_admin_login_global_fail_window_seconds", int(g.globalFailWindow/time.Second), defaultLoginGlobalFailWindowSeconds, maxLoginGlobalFailWindowSeconds); secs != int(g.globalFailWindow/time.Second) {
		g.globalFailWindow = time.Duration(secs) * time.Second
	}
	if secs := pick("rate_admin_login_global_cooldown_seconds", int(g.globalCooldown/time.Second), defaultLoginGlobalCooldownSeconds, maxLoginGlobalCooldownSeconds); secs != int(g.globalCooldown/time.Second) {
		g.globalCooldown = time.Duration(secs) * time.Second
	}

	// 开关：空值 / 缺失 = 开启；只有 "0" 关闭。
	if raw, ok := values["rate_admin_login_enabled"]; ok && raw != "" {
		g.enabled = raw != "0"
	}
}

// loginGuardCacheTTL 是管理端登录 guard 配置的内存缓存时长（契约 1.4：60 秒）。
const loginGuardCacheTTL = 60 * time.Second

// refreshFromConfig 从 site_configs 重读阈值（60 秒内存缓存，避免每请求查库）。
//
// 优先级：site_configs 有值 > env（构造时）> 代码默认。
// 缓存失效有两条途径：到期（60 秒），或 httpx 的进程内配置版本号变化
// —— 后者由 PUT /admin-api/rate-limits 保存后推进，使改动立即生效
// （A3/A4 共用同一个版本号，见 httpx.BumpRateConfigVersion）。
func (a *AdminAuthRoutes) refreshFromConfig(ctx context.Context) {
	if a.auth == nil {
		return
	}
	version := httpx.RateConfigVersion()

	a.cfgMu.Lock()
	if a.cfgFetched && a.cfgVersion == version && a.now().Sub(a.cfgAt) < loginGuardCacheTTL {
		a.cfgMu.Unlock()
		return
	}
	loader := a.rateConfigLoader
	a.cfgMu.Unlock()

	if loader == nil {
		// 未接线（单测/精简部署）：只记一次「已就绪」，避免每请求重进。
		a.cfgMu.Lock()
		a.cfgFetched, a.cfgAt, a.cfgVersion = true, a.now(), version
		a.cfgMu.Unlock()
		return
	}

	values, err := loader(ctx)
	if err != nil {
		// 读库失败：继续用现有值（不要因为一次抖动把限流清零），60 秒后再试。
		a.cfgMu.Lock()
		a.cfgFetched, a.cfgAt = true, a.now()
		a.cfgMu.Unlock()
		return
	}
	a.cfgMu.Lock()
	a.auth.applyLoginConfig(values)
	a.cfgFetched, a.cfgAt, a.cfgVersion = true, a.now(), version
	a.cfgMu.Unlock()
}

// loadLoginRateConfig 是 rateConfigLoader 的生产实现：读 loginCfgKeys。
func (h *AdminAuthRoutes) loadLoginRateConfig(ctx context.Context) (map[string]string, error) {
	if h.db == nil {
		return nil, nil
	}
	out := make(map[string]string, len(loginCfgKeys))
	marks := make([]string, 0, len(loginCfgKeys))
	args := make([]any, 0, len(loginCfgKeys))
	for _, k := range loginCfgKeys {
		marks = append(marks, "?")
		args = append(args, k)
	}
	rows, err := h.db.QueryContext(ctx,
		"SELECT `key`, value FROM site_configs WHERE `key` IN ("+strings.Join(marks, ",")+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var v sql.NullString
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v.String
	}
	return out, rows.Err()
}

// normalizeLoginUsername 是计数键的归一化口径：to lower + trim。
// 只是为了「Admin」「 admin 」落进同一个桶，不改变实际查库用的原始用户名。
func normalizeLoginUsername(v string) string { return strings.ToLower(strings.TrimSpace(v)) }

func loginIPKey(ip string) string { return "ip:" + strings.TrimSpace(ip) }

// loginUserKey 是「账号 + IP」双键。
//
// 为什么带 IP：原来只按用户名（user:admin），任何来源试 5 次错误密码就能把
// admin 锁 15 分钟，管理员从任何地方都登不进 —— 攻击者一个脚本即可拒绝服务。
// 加上 IP 后，攻击者只能锁死「自己这个 IP 上的 admin」，管理员从自己的 IP
// 照常登录；跨 IP 的分布式爆破由全站冷却兜底（100 次失败才触发）。
func loginUserKey(name, ip string) string {
	return "user:" + normalizeLoginUsername(name) + "@" + strings.TrimSpace(ip)
}

// 空 IP / 空用户名一律不入键 —— 否则所有「没带用户名」的请求会挤进同一个桶，
// 互相锁死。账号 / IP 两个维度的入键判断分别写在 blocked / recordFailure 里
// （全站维度不按键，所有失败合计）。

// blocked 判断是否应拒绝本次登录。返回 true 时同时给出还需等待的时长。
//
// 四个判定规则不同：
//   - user: 失败数到阈值 → 锁 session（默认 900 秒）；
//   - ip:   窗口内尝试次数到每分钟上限 → 只等本分钟结束（最多 60 秒），不产生长锁；
//   - ip:   失败滑动窗口内失败数到上限 → 等到最老一次失败滑出窗口（最多一个窗口）；
//   - 全站: 冷却期内 → 不在这里拒；由 handler 在凭据失败后回 429。正确密码永远放行。
func (g *loginGuard) blocked(ip, username string) (bool, time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.blockedLocked(g.now(), ip, username)
}

// blockedLocked 是 blocked 的主体，调用方必须已持有 g.mu。
func (g *loginGuard) blockedLocked(now time.Time, ip, username string) (bool, time.Duration) {
	// 开关关闭 = 跳过全部锁定（含账号/IP/全站）。失败仍由 recordFailure 记录审计。
	if !g.enabled {
		return false, 0
	}

	g.sweepLocked(now)

	var remaining time.Duration
	// 全站冷却**不**在这里硬拦：全站失败数是所有来源合计、第三方可控，
	// 用它拒绝凭据校验会让攻击者把正确密码的管理员一起锁在外面（M11）。
	// 它只由 loginFailure 用来把失败响应升级为 429。
	pick := func(e *loginAttempt, threshold int) {
		if e == nil || threshold <= 0 || e.hits < threshold {
			return
		}
		if left := e.expiresAt.Sub(now); left > remaining {
			remaining = left
		}
	}

	if normalizeLoginUsername(username) != "" {
		pick(g.entries[loginUserKey(username, ip)], g.maxAttempts)
	}
	// CDN 未还原真实 IP 时，同一出口的全体用户共用一个 IP —— 这里只做时间窗很短的
	// 限流（每分钟尝试数 + 失败滑动窗口），绝不把整个出口锁成 15 分钟以上的长锁。
	if trimmed := strings.TrimSpace(ip); trimmed != "" {
		if w := g.ipFailures[trimmed]; w != nil {
			g.trimIPFailuresLocked(w, now)
			if g.ipFailMax > 0 && len(w.failures) >= g.ipFailMax {
				// 只有「最老一次失败滑出窗口」才会剩下 max-1 次，剩余时长即这个时刻。
				if left := w.failures[0].Add(g.ipFailWindow).Sub(now); left > remaining {
					remaining = left
				}
			}
		}
		pick(g.entries[loginIPKey(trimmed)], g.ipPerMinute)
	}

	if remaining <= 0 {
		return false, 0
	}
	return true, remaining
}

// recordAttempt 给 IP 维度记一次登录尝试（成功失败都算）。
//
// 语义是「每分钟尝试次数」，不是失败次数：共享出口上攻击者可以用大量不存在的
// 用户名制造失败，也可以混入成功请求；按尝试计数才能给出稳定的上限。
// 窗口固定 1 分钟，到期整条删除 —— 计数本身不进 cache，进程重启即清空。
func (g *loginGuard) recordAttempt(ip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.recordAttemptLocked(ip, g.now())
}

// recordAttemptLocked 是 recordAttempt 的主体，调用方必须已持有 g.mu。
func (g *loginGuard) recordAttemptLocked(ip string, now time.Time) {
	trimmed := strings.TrimSpace(ip)
	if trimmed == "" || g.ipPerMinute <= 0 {
		return
	}

	g.sweepLocked(now)

	key := loginIPKey(trimmed)
	e := g.entries[key]
	if e == nil || !now.Before(e.expiresAt) {
		e = &loginAttempt{expiresAt: now.Add(loginIPWindow)}
		g.entries[key] = e
	}
	e.hits++
	g.trimLocked(now)
}

// beginAttempt 在同一个临界区里完成「判锁 + 记账」：先 blockedLocked（开关/清理/
// 账号/IP 判定），未锁再 recordAttemptLocked。分两步调用时，并发请求可能都在
// 计数前看到「未到上限」，从而一起放行进到凭据校验；原子化后同一 IP 的放行数
// 严格不超过 ipPerMinute（并发爆破实测锚点见 TestBeginAttemptAtomicUnderBurst）。
func (g *loginGuard) beginAttempt(ip, username string) (bool, time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := g.now()
	if locked, retryAfter := g.blockedLocked(now, ip, username); locked {
		return true, retryAfter
	}
	g.recordAttemptLocked(ip, now)
	return false, 0
}

// recordFailure 给账号维度记一次失败，并推进来源 IP 的失败滑动窗口与全站失败窗口
// （IP 维度的「每分钟尝试次数」已由 recordAttempt 记过）。
//
// 放行前已经判过锁，所以这里不再判断是否已锁 —— 锁定期内的请求根本走不到这一步，
// 锁不会被无限顺延。
//
// 返回非 nil 表示本次失败让某个维度到达阈值、且该 IP 的当前失败窗口还没落过审计：
// handler 据此只写一条汇总审计（operation_logs.type='system'），而不是每次失败一行。
// 同一 IP 一个窗口最多返回一次 —— 触发后后续请求都会被 blocked 提前拒掉，不再计数。
func (g *loginGuard) recordFailure(ip, username string) *loginAuditEvent {
	name := normalizeLoginUsername(username)

	g.mu.Lock()
	defer g.mu.Unlock()

	now := g.now()
	g.sweepLocked(now)

	// 账号维度：失败数到阈值即锁 lockFor（口径与原来一致）。
	// 空用户名不入账号桶（否则所有「没带用户名」的请求会挤在一个桶里互相锁死），
	// 但下面的 IP 维度照样要记 —— 否则编个空用户名就能绕开 IP 失败窗口。
	accountLocked := false
	if name != "" {
		key := loginUserKey(username, ip)
		e := g.entries[key]
		if e == nil || !now.Before(e.expiresAt) {
			e = &loginAttempt{}
			g.entries[key] = e
		}
		e.hits++
		e.expiresAt = now.Add(g.lockFor)
		accountLocked = g.maxAttempts > 0 && e.hits >= g.maxAttempts
	}

	// IP 维度：失败滑动窗口 + 一个窗口只落一条审计。
	var (
		w          *loginIPFailureWindow
		ipLimited  bool
		ipFailures int
		accounts   int
		trimmed    = strings.TrimSpace(ip)
	)
	if trimmed != "" && g.ipFailMax > 0 {
		w = g.ipFailureWindowLocked(trimmed, now)
		w.failures = append(w.failures, now)
		if len(w.failures) > g.ipFailMax {
			// 理论到不了上限（到上限就被 blocked 拦住不再计数），这里兜住并发/调参。
			w.failures = w.failures[len(w.failures)-g.ipFailMax:]
		}
		if name != "" {
			w.users[name] = struct{}{}
		}
		ipLimited = len(w.failures) >= g.ipFailMax
		ipFailures, accounts = len(w.failures), len(w.users)
	}

	// 全站维度：所有来源 IP 合计的失败滑动窗口 —— 与 IP 是否为空、ipFailMax 是否
	// 开启都无关（空 IP / 关掉 IP 维度都不能成为绕过全站速率的路径）。
	// 命中即整站冷却 globalCooldown 秒；冷却内 blocked 直接拒、不再走到这里，
	// 所以冷却不会被自己的请求无限顺延。
	g.recordGlobalFailureLocked(now)

	if !ipLimited && !accountLocked {
		g.trimLocked(now)
		return nil
	}
	if w != nil {
		if w.audited {
			g.trimLocked(now)
			return nil
		}
		w.audited = true
	}

	g.trimLocked(now)
	return &loginAuditEvent{
		IP:            trimmed,
		Username:      name,
		IPFailures:    ipFailures,
		Accounts:      accounts,
		Window:        g.ipFailWindow,
		IPLimited:     ipLimited,
		AccountLocked: accountLocked,
	}
}

// ipFailureWindowLocked 取（必要时新建）某 IP 的失败窗口，并先把滑出窗口的旧失败清掉。
func (g *loginGuard) ipFailureWindowLocked(ip string, now time.Time) *loginIPFailureWindow {
	w := g.ipFailures[ip]
	if w == nil {
		w = &loginIPFailureWindow{users: make(map[string]struct{})}
		g.ipFailures[ip] = w
	}
	g.trimIPFailuresLocked(w, now)
	return w
}

// trimIPFailuresLocked 把滑出窗口的失败记录丢掉；整个窗口空了就一并重置审计标记
// （下一轮爆破要能再报一条）。
func (g *loginGuard) trimIPFailuresLocked(w *loginIPFailureWindow, now time.Time) {
	cut := now.Add(-g.ipFailWindow)
	keep := 0
	for keep < len(w.failures) && !w.failures[keep].After(cut) {
		keep++
	}
	if keep > 0 {
		w.failures = append(w.failures[:0], w.failures[keep:]...)
	}
	if len(w.failures) == 0 {
		w.users = make(map[string]struct{})
		w.audited = false
	}
}

// recordGlobalFailureLocked 把一次失败推进全站滑动窗口，到阈值即开一轮整站冷却。
//
// 冷却只影响失败响应的状态码（429），不会拦截正确密码；已在冷却中时后续失败
// 不会把截止时刻继续后推（避免攻击者用廉价失败无限顺延）。
//
// 冷却到期**不**把窗口清零：窗口里剩下的失败仍算数，所以攻击者冷却一结束再失败一次
// 就会立刻重新触发冷却；正常管理员用正确密码登录不产生失败，随时能进。
func (g *loginGuard) recordGlobalFailureLocked(now time.Time) {
	if g.globalFailMax <= 0 || g.globalFailWindow <= 0 {
		return
	}
	g.trimGlobalLocked(now)
	g.globalFailures = append(g.globalFailures, now)
	// 到阈值即停（冷却内不再计数），这里兜住并发与调参：只保留最近的 max 条，
	// 切片长度因此以 globalFailMax 为上限（env 侧另有 maxLoginGlobalFailMax 兜底）。
	if len(g.globalFailures) > g.globalFailMax {
		g.globalFailures = g.globalFailures[len(g.globalFailures)-g.globalFailMax:]
	}
	if len(g.globalFailures) >= g.globalFailMax && !now.Before(g.globalBlockUntil) {
		g.globalBlockUntil = now.Add(g.globalCooldown)
	}
}

// globalCoolingDown 返回全站失败冷却是否生效及剩余时长（只读，不计数、不延期）。
//
// 用途：handler 在记录失败后据此把响应升级为 429，让爆破方看到整体限速；
// 正确密码在登录成功路径直接放行，永远不经过这个判定。
func (g *loginGuard) globalCoolingDown() (bool, time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.enabled {
		return false, 0
	}
	now := g.now()
	if now.Before(g.globalBlockUntil) {
		return true, g.globalBlockUntil.Sub(now)
	}
	return false, 0
}

// trimGlobalLocked 丢掉全站窗口里滑出的失败时刻（升序切片，从头丢）。
func (g *loginGuard) trimGlobalLocked(now time.Time) {
	if len(g.globalFailures) == 0 {
		return
	}
	cut := now.Add(-g.globalFailWindow)
	keep := 0
	for keep < len(g.globalFailures) && !g.globalFailures[keep].After(cut) {
		keep++
	}
	if keep > 0 {
		g.globalFailures = append(g.globalFailures[:0], g.globalFailures[keep:]...)
	}
}

// clear 清掉账号维度的失败计数（登录成功时调用）。
//
// IP / 全站维度**刻意不清**：它们是「本分钟尝试次数」与「失败滑动窗口」，不是凭据状态。
// 成功登录若把它清零，攻击者只要握有一个合法账号（或管理员自己顺手登录一次），
// 就能反复把共享出口 IP 与全站计数刷回 0，限流形同虚设。
func (g *loginGuard) clear(ip, username string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if normalizeLoginUsername(username) != "" {
		delete(g.entries, loginUserKey(username, ip))
	}
}

// sweepLocked 惰性清理过期项：最多每 sweepInterval 扫一遍全表。
func (g *loginGuard) sweepLocked(now time.Time) {
	if now.Sub(g.lastSweep) < loginGuardSweepInterval {
		return
	}
	g.lastSweep = now
	for key, e := range g.entries {
		if !now.Before(e.expiresAt) {
			delete(g.entries, key)
		}
	}
	for ip, w := range g.ipFailures {
		g.trimIPFailuresLocked(w, now)
		if len(w.failures) == 0 {
			delete(g.ipFailures, ip)
		}
	}
	// 全站窗口不必删：它是个固定长度的切片，空了就是空切片，冷却截止时刻比时间即可。
	g.trimGlobalLocked(now)
}

// trimLocked 守住条目上限：到上限先清过期项，仍满则淘汰最早到期的一条。
// 淘汰最旧的（而非拒绝新键）是为了让限流对**新出现**的 IP/用户名依旧生效。
func (g *loginGuard) trimLocked(now time.Time) {
	if g.maxEntries <= 0 {
		return
	}
	if len(g.entries) >= g.maxEntries {
		oldestKey := ""
		var oldestAt time.Time
		for key, e := range g.entries {
			if !now.Before(e.expiresAt) {
				delete(g.entries, key)
				continue
			}
			if oldestKey == "" || e.expiresAt.Before(oldestAt) {
				oldestKey, oldestAt = key, e.expiresAt
			}
		}
		if oldestKey != "" && len(g.entries) >= g.maxEntries {
			delete(g.entries, oldestKey)
		}
	}

	// 失败窗口同样要防撑大：先清过期，仍满则淘汰「最久没再失败」的 IP。
	if len(g.ipFailures) >= g.maxEntries {
		oldestIP := ""
		var oldestAt time.Time
		for ip, w := range g.ipFailures {
			g.trimIPFailuresLocked(w, now)
			if len(w.failures) == 0 {
				delete(g.ipFailures, ip)
				continue
			}
			if last := w.failures[len(w.failures)-1]; oldestIP == "" || last.Before(oldestAt) {
				oldestIP, oldestAt = ip, last
			}
		}
		if oldestIP != "" && len(g.ipFailures) >= g.maxEntries {
			delete(g.ipFailures, oldestIP)
		}
	}
}
