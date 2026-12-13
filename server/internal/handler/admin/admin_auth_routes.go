package admin

// admin_auth_routes.go 是管理端认证路由的 handler（login/logout/settings/改密/改用户名/2FA）。
// 逐条对齐 backend/app/Http/Controllers/Admin/AuthController.php。
//
// login 在 AdminAuth 中间件之外（登录前无需 session）；其余在组内。

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	cryptox "controlhub-server/internal/crypto"
	"controlhub-server/internal/httpx"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

// AdminAuthRoutes 持有管理端认证 handler 的依赖。
type AdminAuthRoutes struct {
	app  *httpx.App
	db   *sql.DB
	now  func() time.Time
	auth *loginGuard
	// appKey 解人机验证 secret（site_configs 里加密存）。用 setter 注入而不是改构造签名，
	// 免得动到一堆既有测试的调用点。
	appKey []byte
	// lookupAdmin 按用户名取登录所需凭据；查不到返回 (nil, nil)。
	// 默认实现查 admins 表，单测替换成内存实现（不连库）。
	lookupAdmin func(ctx context.Context, username string) (*adminCredentials, error)
	// auditLogin 落「登录失败到阈值」的汇总审计（operation_logs.type='system'）。
	// 默认实现写库，单测替换成内存捕获（不连库）。
	auditLogin func(ctx context.Context, ev *loginAuditEvent) error
	// lookupSiteTitle 取站点标题作为 2FA 二维码的 issuer。
	// 白标铁律：这里绝不能硬编码品牌名，必须读站点配置；nil 时回落查 site_configs。
	lookupSiteTitle func(ctx context.Context) (string, error)

	// rateConfigLoader 从 site_configs 读登录限流的 8 项 + 开关（安全改造 2026-12）。
	// 默认实现查库；nil 表示未接线（单测/精简部署，保持 env/默认值不刷新）。
	rateConfigLoader func(ctx context.Context) (map[string]string, error)

	// 配置缓存状态（refreshFromConfig 读写）。cfgMu 保护这三个字段。
	cfgMu      sync.Mutex
	cfgFetched bool
	cfgAt      time.Time
	cfgVersion uint64

	// totpMu 保护 totpLastStep：记录每个管理员最近一次用于登录的 TOTP 时间步，
	// 用来拒绝同一验证码的重放（RFC 6238 §5.2 允许服务端只用一次）。
	// 懒初始化，单测直接构造 AdminAuthRoutes 也安全。
	totpMu       sync.Mutex
	totpLastStep map[uint64]int64
}

// adminCredentials 是登录校验要用到的管理员凭据快照。
type adminCredentials struct {
	ID               uint64
	Username         string
	PasswordHash     string
	Google2FAEnabled bool
	Google2FASecret  sql.NullString
}

// NewAdminAuthRoutes 构造管理端认证 handler。
func NewAdminAuthRoutes(app *httpx.App, db *sql.DB) *AdminAuthRoutes {
	h := &AdminAuthRoutes{app: app, db: db, now: time.Now, auth: newLoginGuardFromEnv()}
	h.lookupAdmin = h.queryAdminByUsername
	h.auditLogin = h.insertLoginFailureAudit
	h.rateConfigLoader = h.loadLoginRateConfig
	return h
}

// SetAppKey 注入 Crypt 密钥（人机验证 secret 解密用）。不注入时人机验证自动降级为未启用。
func (h *AdminAuthRoutes) SetAppKey(key []byte) { h.appKey = key }

// SetRateConfigLoader 注入登录限流参数的 DB 来源（cmd/server 用 adminSQLStore 的
// SiteConfigMany 包装）。不注入时保持 env/默认值，不做 60 秒刷新。
func (h *AdminAuthRoutes) SetRateConfigLoader(loader func(ctx context.Context) (map[string]string, error)) {
	h.rateConfigLoader = loader
}

// queryAdminByUsername 是 lookupAdmin 的生产实现。
func (h *AdminAuthRoutes) queryAdminByUsername(ctx context.Context, username string) (*adminCredentials, error) {
	var creds adminCredentials
	err := h.db.QueryRowContext(ctx,
		"SELECT id, username, password, google2fa_enabled, google2fa_secret FROM admins WHERE username = ?",
		username).Scan(&creds.ID, &creds.Username, &creds.PasswordHash, &creds.Google2FAEnabled, &creds.Google2FASecret)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &creds, nil
}

// RegisterLogin 挂 POST /admin-api/login（无需 AdminAuth 中间件）。
func (h *AdminAuthRoutes) RegisterLogin(r gin.IRouter) {
	r.POST("/admin-api/login", h.Login)
	// 登录页要知道要不要渲染人机验证，这个接口必须免鉴权
	r.GET("/admin-api/login-config", h.LoginConfig)
}

// RegisterAuthed 挂需要 session 的认证路由（在 admin-api 分组内）。
func (h *AdminAuthRoutes) RegisterAuthed(r gin.IRouter) {
	r.POST("/logout", h.Logout)
	// 批量吊销：让该管理员在所有设备上的会话立即失效（当前会话也包含在内）。
	r.POST("/logout-all", h.LogoutAll)
	r.GET("/settings", h.Settings)
	r.POST("/change-password", h.ChangePassword)
	r.POST("/update-username", h.UpdateUsername)
	r.POST("/google2fa/generate", h.Google2faGenerate)
	r.POST("/google2fa/enable", h.Google2faEnable)
	r.POST("/google2fa/disable", h.Google2faDisable)
}

// Login 对齐 AuthController::login（外加登录失败限流与锁定，见 login_guard.go）。
func (h *AdminAuthRoutes) Login(c *gin.Context) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		OTP      string `json:"otp"`
		// TurnstileToken 是人机验证 widget 给的 token；未启用该功能时前端不会传。
		TurnstileToken string `json:"turnstile_token"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		h.fail(c, "参数错误", 400)
		return
	}

	// 先把阈值从 site_configs 刷新一次（60 秒缓存，契约 1.4），让后台改的参数立即生效。
	h.refreshFromConfig(c.Request.Context())

	ip := c.ClientIP()
	// 账号/IP 维度的锁排在查库之前：锁定期内连正确密码也拒，也不做任何凭据比对
	// （爆破方拿不到「密码对了」这个信号，账号是否存在同样不泄露）。
	// 全站维度不在此列：它只把失败响应升为 429，正确密码仍走完整校验（M11）。
	// 先判后记：beginAttempt 在同一次加锁内完成「判锁 + 计入 IP 分钟窗口」，
	// 第 N+1 次请求被判限时本次不再计入窗口（否则窗口会被自己越推越满）。
	// 开关关闭时 blockedLocked 恒放行（仍会 recordFailure 记账与审计）。
	if locked, retryAfter := h.auth.beginAttempt(ip, body.Username); locked {
		h.failLocked(c, retryAfter)
		return
	}

	// 人机验证：放在查库之前，没过就不碰凭据（省一次 bcrypt，也不给爆破方任何信号）。
	// 未启用时 turnstileGate 直接返回 true，老部署行为不变。
	if !h.captchaGate(c, body.TurnstileToken, "admin_login") {
		h.loginFailure(c, ip, body.Username, "请先完成人机验证")
		return
	}

	creds, err := h.lookupAdmin(c.Request.Context(), body.Username)
	if err != nil {
		h.fail(c, "服务器错误", 500)
		return
	}
	// 账号不存在与密码错误共用同一条文案、同一个计数（不泄露账号是否存在）。
	if creds == nil {
		h.loginFailure(c, ip, body.Username, "账号或密码错误")
		return
	}

	if bcrypt.CompareHashAndPassword([]byte(creds.PasswordHash), []byte(body.Password)) != nil {
		h.loginFailure(c, ip, body.Username, "账号或密码错误")
		return
	}

	if creds.Google2FAEnabled && creds.Google2FASecret.Valid && creds.Google2FASecret.String != "" {
		if body.OTP == "" {
			h.loginFailure(c, ip, body.Username, "请输入验证码")
			return
		}
		ok, step := verifyTOTPStep(h.decryptTOTPSecret(creds.Google2FASecret.String), body.OTP, h.now())
		if !ok {
			h.loginFailure(c, ip, body.Username, "验证码错误")
			return
		}
		// 防重放：同一时间步（或更早的窗口）的验证码只能成功一次。
		if !h.claimTOTPStep(creds.ID, step) {
			h.loginFailure(c, ip, body.Username, "验证码错误")
			return
		}
	}

	h.auth.clear(ip, body.Username)
	h.app.SetAdminSession(c, creds.ID)
	// 审计：登录这一刻 session 还没被中间件读到，直接给出用户名
	c.Set("oplog.actor_name", creds.Username)
	writeJSON(c, phpEncode(jo("code", 0, "msg", "登录成功", "data",
		jo("admin", jo("id", creds.ID, "username", creds.Username,
			"must_change_password", h.mustChangePassword(c.Request.Context(), creds.ID))))))
}

// mustChangePassword 读「首次登录必须改密」标记。
//
// 老库/最小测试库可能还没有该列（真实部署由 ensureSchema 补列），读失败按 false
// 处理：不能因为一个附加标记把管理端整体锁死。
func (h *AdminAuthRoutes) mustChangePassword(ctx context.Context, adminID uint64) bool {
	if h.db == nil {
		return false
	}
	var must bool
	if err := h.db.QueryRowContext(ctx,
		"SELECT must_change_password FROM admins WHERE id = ?", adminID).Scan(&must); err != nil {
		return false
	}
	return must
}

// loginFailure 记一次失败（两个维度各一次）并按原口径回 401。
// 第 N 次失败本身仍回 401；紧接的第 N+1 次才会被判锁回 429（外部验收口径）。
//
// 审计：逐条明细不再落库（登录失败由 httpx.OperationLogMiddleware 按 OpLogSkipKey
// 跳过），改为在失败数到阈值时只写一条汇总（type='system'，带窗口内次数）——
// issue #142 实测 18,756 行登录失败把审计表占了 92.5%，真正的系统事件被埋。
func (h *AdminAuthRoutes) loginFailure(c *gin.Context, ip, username, msg string) {
	// 全站冷却只升级失败响应，不拦截凭据校验：第三方合计的失败不能让正确密码
	// 也登不进来。进入本次失败前已在冷却中 → 回 429；否则维持 401。
	cooling, retryAfter := h.auth.globalCoolingDown()
	ev := h.auth.recordFailure(ip, username)
	c.Set(httpx.OpLogSkipKey, true)
	if ev != nil && h.auditLogin != nil {
		// 用 Background 而不是请求 ctx：审计不该因为客户端断开就丢。
		if err := h.auditLogin(context.Background(), ev); err != nil {
			log.Printf("记录登录失败汇总失败: %v", err)
		}
	}
	if cooling {
		h.failLocked(c, retryAfter)
		return
	}
	h.fail(c, msg, 401)
}

// loginAuditAction 是登录失败汇总写进 operation_logs.action 的固定值，
// 审计页按 action 就能筛出爆破告警。
const loginAuditAction = "登录爆破告警"

// insertLoginFailureAudit 写一条系统审计（operation_logs.type='system'）。
//
// 与逐条明细的区别：一行代表「某来源 IP 在一个失败窗口内达到阈值」这个事件，
// 带窗口内失败次数、涉及账号数与样本用户名，审计页首屏能直接看见；被限流期间的
// 每次 429 不再各写一行（handler 侧统一置 OpLogSkipKey）。
func (h *AdminAuthRoutes) insertLoginFailureAudit(ctx context.Context, ev *loginAuditEvent) error {
	if h.db == nil {
		return nil
	}
	ip := strings.TrimSpace(ev.IP)
	if ip == "" {
		ip = "未知"
	}
	var reasons []string
	if ev.IPLimited {
		reasons = append(reasons, "来源 IP 失败次数达到上限")
	}
	if ev.AccountLocked {
		reasons = append(reasons, "账号失败次数达到上限")
	}
	// humanDuration 是 agent_upgrade.go 的包内工具（600s → 10 分钟），复用即可。
	sample := ev.Username
	if sample == "" {
		sample = "（空用户名）"
	}
	detail := fmt.Sprintf("%s 在 %s 内登录失败 %d 次，涉及 %d 个账号（样本：%s）；触发：%s",
		ip, humanDuration(ev.Window), ev.IPFailures, ev.Accounts, sample, strings.Join(reasons, "、"))

	var ipArg any
	if strings.TrimSpace(ev.IP) != "" {
		ipArg = strings.TrimSpace(ev.IP)
	}
	_, err := h.db.ExecContext(ctx,
		`INSERT INTO operation_logs (type, actor_name, action, method, path, status, error, ip, created_at)
		 VALUES ('system', 'login-guard', ?, 'POST', 'admin-api/login', 401, ?, ?, ?)`,
		loginAuditAction, detail, ipArg, time.Now().UTC(),
	)
	return err
}

// failLocked 输出锁定期的 429：body code 与 HTTP status 都是 429
// （外部扫描器/网关按 http status 判定，前端仍可读 body code）。
func (h *AdminAuthRoutes) failLocked(c *gin.Context, retryAfter time.Duration) {
	// 限流期间的每次 429 不落审计明细：同一个 IP 的这次（这轮）爆破已经由
	// loginFailure 落过一条汇总，再逐条记只会把审计表重新灌满。
	c.Set(httpx.OpLogSkipKey, true)
	secs := int(retryAfter/time.Second) + 1 // 向上取整，至少 1 秒
	if secs < 1 {
		secs = 1
	}
	c.Data(http.StatusTooManyRequests, "application/json; charset=utf-8",
		phpEncode(jo("code", 429, "msg", fmt.Sprintf("登录失败次数过多，请 %d 秒后再试", secs), "data", nil)))
}

// Logout 对齐 AuthController::logout。
func (h *AdminAuthRoutes) Logout(c *gin.Context) {
	h.app.ClearAdminSession(c)
	writeJSON(c, phpEncode(jo("code", 0, "msg", "已退出", "data", nil)))
}

// LogoutAll 吊销该管理员的所有会话（含当前设备），用于「退出所有设备」。
func (h *AdminAuthRoutes) LogoutAll(c *gin.Context) {
	admin := httpx.AdminFromContext(c)
	if admin == nil {
		h.fail(c, "未登录", 401)
		return
	}
	revoked := 0
	if h.app != nil {
		revoked = h.app.RevokeAdminSessions(admin.ID, "")
		h.app.ClearAdminSession(c)
	}
	writeJSON(c, phpEncode(jo("code", 0, "msg", "已退出所有设备", "data",
		jo("revoked", revoked))))
}

// revokeOtherSessions 在改密/改用户名/开关 2FA 后吊销该管理员的其它设备会话。
// 当前设备保留，避免操作完自己也被踢下线。
func (h *AdminAuthRoutes) revokeOtherSessions(c *gin.Context, adminID uint64) {
	if h.app == nil {
		return
	}
	keep, _ := c.Cookie(httpx.AdminSessionCookie)
	if n := h.app.RevokeAdminSessions(adminID, keep); n > 0 {
		log.Printf("管理员敏感操作后吊销其它会话: admin=%d count=%d", adminID, n)
	}
}

// Settings 对齐 AuthController::settings。
func (h *AdminAuthRoutes) Settings(c *gin.Context) {
	admin := httpx.AdminFromContext(c)
	if admin == nil {
		h.fail(c, "未登录", 401)
		return
	}

	var google2faEnabled bool
	_ = h.db.QueryRowContext(c.Request.Context(),
		"SELECT google2fa_enabled FROM admins WHERE id = ?", admin.ID).Scan(&google2faEnabled)

	writeJSON(c, phpEncode(jo("code", 0, "msg", "ok", "data",
		jo("id", admin.ID, "username", admin.Username, "google2fa_enabled", google2faEnabled,
			"must_change_password", h.mustChangePassword(c.Request.Context(), admin.ID)))))
}

// ChangePassword 对齐 AuthController::changePassword。
func (h *AdminAuthRoutes) ChangePassword(c *gin.Context) {
	admin := httpx.AdminFromContext(c)
	if admin == nil {
		h.fail(c, "未登录", 401)
		return
	}

	var body struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		h.fail(c, "old_password 字段不能为空。,new_password 字段不能为空。", 500)
		return
	}
	if len(body.NewPassword) < 6 || len(body.NewPassword) > 64 {
		h.fail(c, "new_password 长度必须介于 6 - 64 个字符之间。", 500)
		return
	}

	var passwordHash string
	err := h.db.QueryRowContext(c.Request.Context(),
		"SELECT password FROM admins WHERE id = ?", admin.ID).Scan(&passwordHash)
	if err != nil {
		h.fail(c, "服务器错误", 500)
		return
	}

	if bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(body.OldPassword)) != nil {
		h.fail(c, "原密码错误", 400)
		return
	}

	newHash, err := bcrypt.GenerateFromPassword([]byte(body.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		h.fail(c, "服务器错误", 500)
		return
	}

	_, err = h.db.ExecContext(c.Request.Context(),
		"UPDATE admins SET password = ? WHERE id = ?", string(newHash), admin.ID)
	if err != nil {
		h.fail(c, "服务器错误", 500)
		return
	}
	// 清「首次登录必须改密」标记。老库/测试库没有该列时忽略错误（真实部署有）。
	_, _ = h.db.ExecContext(c.Request.Context(),
		"UPDATE admins SET must_change_password = 0 WHERE id = ?", admin.ID)
	h.revokeOtherSessions(c, admin.ID)

	writeJSON(c, phpEncode(jo("code", 0, "msg", "密码已修改", "data", nil)))
}

// UpdateUsername 对齐 AuthController::updateUsername。
func (h *AdminAuthRoutes) UpdateUsername(c *gin.Context) {
	admin := httpx.AdminFromContext(c)
	if admin == nil {
		h.fail(c, "未登录", 401)
		return
	}

	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		h.fail(c, "username 字段不能为空。,password 字段不能为空。", 500)
		return
	}
	if len(body.Username) < 3 || len(body.Username) > 32 {
		h.fail(c, "username 长度必须介于 3 - 32 个字符之间。", 500)
		return
	}

	var passwordHash string
	err := h.db.QueryRowContext(c.Request.Context(),
		"SELECT password FROM admins WHERE id = ?", admin.ID).Scan(&passwordHash)
	if err != nil {
		h.fail(c, "服务器错误", 500)
		return
	}

	if bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(body.Password)) != nil {
		h.fail(c, "密码错误", 400)
		return
	}

	_, err = h.db.ExecContext(c.Request.Context(),
		"UPDATE admins SET username = ? WHERE id = ?", body.Username, admin.ID)
	if err != nil {
		h.fail(c, "用户名已被使用", 500)
		return
	}
	h.revokeOtherSessions(c, admin.ID)

	writeJSON(c, phpEncode(jo("code", 0, "msg", "用户名已修改", "data", nil)))
}

// Google2faGenerate 对齐 AuthController::google2faGenerate。
//
// 返回三项（缺一不可，前端三处都依赖）：
//   - secret：base32 密钥，前端「手动输入密钥」与 enable 时回传都要用；
//   - qr_url：标准 otpauth:// URI，前端直接交给二维码服务渲染 —— 不能只给 secret
//     让前端自己拼，前端拿不到 issuer 信息会拼出扫不了的码；
//   - issuer/label：一并回传，便于前端提示"加到哪个应用下"。
func (h *AdminAuthRoutes) Google2faGenerate(c *gin.Context) {
	admin := httpx.AdminFromContext(c)
	if admin == nil {
		h.fail(c, "未登录", 401)
		return
	}

	secret := generateBase32Secret()
	if secret == "" {
		h.fail(c, "生成密钥失败", 500)
		return
	}
	issuer := h.otpIssuer(ctxOf(c))
	label := otpAccountLabel(issuer, admin.Username)
	writeJSON(c, phpEncode(jo("code", 0, "msg", "ok", "data", jo(
		"secret", secret,
		"qr_url", buildOTPAuthURL(issuer, label, secret),
		"issuer", issuer,
		"label", label,
	))))
}

// otpDefaultIssuer 是没配站点标题时的兜底值：只允许用项目自己的名字，不允许出现任何客户品牌。
const otpDefaultIssuer = "ControlHub"

// otpIssuer 返回写进 otpauth:// 的服务名：优先站点标题（白标），兜底项目名。
//
// 优先级：单测注入的 lookupSiteTitle → site_configs.site_title → otpDefaultIssuer。
func (h *AdminAuthRoutes) otpIssuer(ctx context.Context) string {
	if h.lookupSiteTitle != nil {
		if v, err := h.lookupSiteTitle(ctx); err == nil {
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		}
		return otpDefaultIssuer
	}
	if h.db != nil {
		var v sql.NullString
		if err := h.db.QueryRowContext(ctx, "SELECT value FROM site_configs WHERE `key` = 'site_title'").Scan(&v); err == nil && v.Valid {
			if s := strings.TrimSpace(v.String); s != "" {
				return s
			}
		}
	}
	return otpDefaultIssuer
}

// otpAccountLabel 返回「issuer:用户名」。
//
// Authenticator 里以冒号分段显示，多个站点都叫 admin 时也能分清是哪一家。
func otpAccountLabel(issuer, username string) string {
	u := strings.TrimSpace(username)
	if u == "" {
		u = "admin"
	}
	return issuer + ":" + u
}

// buildOTPAuthURL 拼标准 otpauth://totp URI（RFC 3952 / Google Authenticator Key Uri Format）。
//
// 参数全部 url.QueryEscape：issuer/label 含中文与空格，不转义会导致二维码内容非法、
// 验证器拒收。算法固定 SHA1 / 6 位 / 30 秒，与 verifyTOTP 的实现严格一致
// （改这里必须同步改 verifyTOTP，否则算出来的码永远对不上）。
func buildOTPAuthURL(issuer, label, secret string) string {
	q := url.Values{}
	q.Set("secret", secret)
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", "6")
	q.Set("period", "30")
	// label 里的 ":" 是 otpauth 的分段符，必须保留字面冒号而不是 %3A，
	// 但 issuer/username 自身不能含冒号 —— 已在 otpAccountInfo 里用固定前缀保证。
	escapedLabel := strings.ReplaceAll(url.QueryEscape(label), "%3A", ":")
	return "otpauth://totp/" + escapedLabel + "?" + q.Encode()
}

// Google2faEnable 对齐 AuthController::google2faEnable。
func (h *AdminAuthRoutes) Google2faEnable(c *gin.Context) {
	admin := httpx.AdminFromContext(c)
	if admin == nil {
		h.fail(c, "未登录", 401)
		return
	}

	var body struct {
		Secret   string `json:"secret"`
		OTP      string `json:"otp"`
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		h.fail(c, "参数错误", 400)
		return
	}

	// 密钥必须是 generate 发下去的那一个：空 = 没点「开启」就提交（老前端只传 otp 会撞这里）；
	// 格式非法 = 被改过或传错字段，提前给准确文案，别让用户对着「验证码错误」反复试。
	body.Secret = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(body.Secret), " ", ""))
	if body.Secret == "" {
		h.fail(c, "请先生成密钥", 400)
		return
	}
	if _, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(body.Secret); err != nil {
		h.fail(c, "密钥格式不正确，请重新生成", 400)
		return
	}
	if strings.TrimSpace(body.OTP) == "" {
		h.fail(c, "请输入验证码", 400)
		return
	}

	// 二次认证：拿到会话不等于能改绑第二因素。与关闭 2FA 同口径按会话身份查库，
	// 否则被盗会话可以直接把 2FA 覆盖成攻击者的种子（M3）。
	var passwordHash string
	if err := h.db.QueryRowContext(c.Request.Context(),
		"SELECT password FROM admins WHERE id = ?", admin.ID).Scan(&passwordHash); err != nil {
		h.fail(c, "服务器错误", 500)
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(body.Password)) != nil {
		h.fail(c, "密码错误", 400)
		return
	}

	if !verifyTOTP(body.Secret, body.OTP, h.now()) {
		h.fail(c, "验证码错误", 400)
		return
	}

	storedSecret, err := h.encryptTOTPSecret(body.Secret)
	if err != nil {
		h.fail(c, "服务器错误", 500)
		return
	}
	_, err = h.db.ExecContext(c.Request.Context(),
		"UPDATE admins SET google2fa_enabled = 1, google2fa_secret = ? WHERE id = ?",
		storedSecret, admin.ID)
	if err != nil {
		h.fail(c, "服务器错误", 500)
		return
	}
	h.revokeOtherSessions(c, admin.ID)

	writeJSON(c, phpEncode(jo("code", 0, "msg", "两步验证已启用", "data", nil)))
}

// Google2faDisable 对齐 AuthController::google2faDisable。
func (h *AdminAuthRoutes) Google2faDisable(c *gin.Context) {
	admin := httpx.AdminFromContext(c)
	if admin == nil {
		h.fail(c, "未登录", 401)
		return
	}

	var body struct {
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		h.fail(c, "password 字段不能为空。", 500)
		return
	}

	var passwordHash string
	err := h.db.QueryRowContext(c.Request.Context(),
		"SELECT password FROM admins WHERE id = ?", admin.ID).Scan(&passwordHash)
	if err != nil {
		h.fail(c, "服务器错误", 500)
		return
	}

	if bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(body.Password)) != nil {
		h.fail(c, "密码错误", 400)
		return
	}

	_, err = h.db.ExecContext(c.Request.Context(),
		"UPDATE admins SET google2fa_enabled = 0, google2fa_secret = NULL WHERE id = ?", admin.ID)
	if err != nil {
		h.fail(c, "服务器错误", 500)
		return
	}
	h.revokeOtherSessions(c, admin.ID)

	writeJSON(c, phpEncode(jo("code", 0, "msg", "两步验证已关闭", "data", nil)))
}

// fail 输出 PHP ApiResponse::error 口径。
func (h *AdminAuthRoutes) fail(c *gin.Context, msg string, code int) {
	writeJSONStatus(c, phpEncode(jo("code", code, "msg", msg, "data", nil)), code)
}

// ---- TOTP 工具 ----

// verifyTOTP 验证 TOTP 验证码（RFC 6238，30 秒窗口，±1 容差）。
func verifyTOTP(secret, code string, now time.Time) bool {
	ok, _ := verifyTOTPStep(secret, code, now)
	return ok
}

// verifyTOTPStep 与 verifyTOTP 同口径，但额外返回命中的时间步（counter），
// 供登录流程做防重放。比较走 subtle.ConstantTimeCompare，避免按字符提前返回。
func verifyTOTPStep(secret, code string, now time.Time) (bool, int64) {
	if len(code) != 6 {
		return false, 0
	}
	secret = strings.ToUpper(strings.ReplaceAll(secret, " ", ""))
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		return false, 0
	}

	timestamp := now.Unix()
	want := []byte(code)
	for _, offset := range []int64{-1, 0, 1} {
		counter := (timestamp + offset*30) / 30
		if subtle.ConstantTimeCompare([]byte(totpCode(key, counter)), want) == 1 {
			return true, counter
		}
	}
	return false, 0
}

// claimTOTPStep 记录管理员已用过的时间步。同一时间步或更早的步只能成功一次：
// 返回 false 表示验证码已被用过（重放）。
func (h *AdminAuthRoutes) claimTOTPStep(adminID uint64, step int64) bool {
	h.totpMu.Lock()
	defer h.totpMu.Unlock()
	if h.totpLastStep == nil {
		h.totpLastStep = make(map[uint64]int64)
	}
	if last, ok := h.totpLastStep[adminID]; ok && step <= last {
		return false
	}
	h.totpLastStep[adminID] = step
	return true
}

// totpCode 生成 TOTP 验证码（HMAC-SHA1，6 位）。
func totpCode(key []byte, counter int64) string {
	buf := make([]byte, 8)
	binary.BigEndian.PutUint64(buf, uint64(counter))
	mac := hmac.New(sha1.New, key)
	mac.Write(buf)
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0F
	code := (int(sum[offset])&0x7F)<<24 |
		(int(sum[offset+1])&0xFF)<<16 |
		(int(sum[offset+2])&0xFF)<<8 |
		(int(sum[offset+3]) & 0xFF)
	return fmt.Sprintf("%06d", code%1000000)
}

// encryptTOTPSecret 用 APP_KEY 加密 TOTP 种子后落库。
//
// 没有 APP_KEY（单测/极端配置）时退回明文；生产启动强制要求 APP_KEY。
func (h *AdminAuthRoutes) encryptTOTPSecret(plain string) (string, error) {
	if len(h.appKey) == 0 {
		return plain, nil
	}
	return cryptox.EncryptString(plain, h.appKey)
}

// decryptTOTPSecret 解密 TOTP 种子；解不开按历史明文处理（老库兼容）。
func (h *AdminAuthRoutes) decryptTOTPSecret(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if len(h.appKey) == 0 {
		return raw
	}
	if plain, err := cryptox.DecryptString(raw, h.appKey); err == nil && plain != "" {
		return plain
	}
	return raw
}

// MigrateTOTPSecrets 把历史明文 TOTP 种子就地加密（启动时幂等执行）。
//
// 只处理能成功 base32 解码的合法明文；已经能解密的行跳过，脏数据不反复加密。
func (h *AdminAuthRoutes) MigrateTOTPSecrets(ctx context.Context) error {
	if h.db == nil || len(h.appKey) == 0 {
		return nil
	}
	rows, err := h.db.QueryContext(ctx,
		"SELECT id, google2fa_secret FROM admins "+
			"WHERE google2fa_enabled = 1 AND google2fa_secret IS NOT NULL AND google2fa_secret <> ''")
	if err != nil {
		return err
	}
	defer rows.Close()

	type pending struct {
		id  uint64
		enc string
	}
	var updates []pending
	for rows.Next() {
		var (
			id  uint64
			raw string
		)
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		if _, derr := cryptox.DecryptString(raw, h.appKey); derr == nil {
			continue // 已是密文
		}
		plain := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(raw), " ", ""))
		if _, berr := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(plain); berr != nil {
			continue // 不是历史 base32 明文，不动
		}
		enc, eerr := cryptox.EncryptString(plain, h.appKey)
		if eerr != nil {
			return eerr
		}
		updates = append(updates, pending{id: id, enc: enc})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, u := range updates {
		if _, err := h.db.ExecContext(ctx,
			"UPDATE admins SET google2fa_secret = ? WHERE id = ?", u.enc, u.id); err != nil {
			return err
		}
	}
	return nil
}

// generateBase32Secret 生成 20 字节的 base32 密钥。
func generateBase32Secret() string {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)
}
