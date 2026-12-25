package api

import (
	"context"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"controlhub-server/internal/httpx"
)

// ctxUserKey 是中间件注入用户时用的 gin.Context 键。
const ctxUserKey = "api.user"

// msgRegisterGeneric 是注册邮箱已存在时的对外通用文案（防枚举）。
const msgRegisterGeneric = "如果邮箱可用，你将收到验证邮件"

// registerExistingEmailDelay 让「邮箱已存在」分支的响应时间接近真实注册，降低时序枚举。
var registerExistingEmailDelay = 250 * time.Millisecond

const registerExistingEmailAuditNote = "防枚举通用响应：邮箱已存在，未创建账号"

// AuthMiddleware 对齐 backend/app/Http/Middleware/ApiAuth.php：
//
//	Authorization: Bearer {token} → 查 access_tokens → expires_at 未过期 → 查 user → enabled
//	→ 更新 last_used_at → 注入 user
//
// 失败文案与 code（HTTP 一律 200，前端只看 code）：
//   - 没有 / 不是 Bearer 前缀 ………「未认证」401
//   - token 查不到 或 已过期 ………「未认证或 token 已过期」401
//   - 用户不存在 或 enabled=0 ……「账号不可用」401
func (h *Handler) AuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		token := bearerToken(c)
		if token == "" {
			fail(c, "未认证", 401)
			c.Abort()
			return
		}

		ctx := c.Request.Context()
		access, err := h.store.AccessTokenByToken(ctx, token)
		if err != nil && !IsNoRows(err) {
			h.logger.Printf("api.auth 查询 access_token 失败: %v", err)
			fail(c, "服务器错误", 500)
			c.Abort()
			return
		}
		now := h.now()
		if access == nil || access.Expired(now) {
			fail(c, "未认证或 token 已过期", 401)
			c.Abort()
			return
		}

		user, uerr := h.store.UserByID(ctx, access.UserID)
		if uerr != nil && !IsNoRows(uerr) {
			h.logger.Printf("api.auth 查询 user 失败: %v", uerr)
			fail(c, "服务器错误", 500)
			c.Abort()
			return
		}
		if user == nil || !user.Enabled {
			fail(c, "账号不可用", 401)
			c.Abort()
			return
		}

		// 与 PHP 一样：无论请求是否成功都刷新 last_used_at（失败不阻断请求 ——
		// 这个字段只用于「最近活跃」展示，写失败不该让用户掉线）。
		if err := h.store.TouchAccessToken(ctx, access.ID, now); err != nil {
			h.logger.Printf("api.auth 更新 last_used_at 失败: %v", err)
		}

		c.Set(ctxUserKey, user)
		c.Next()
	}
}

// handleLogin 对齐 AuthController::login：users.token 换 access_token。
//
//	{"token": "..."} → {"access_token": "..."}
//	缺 token → 「token 必填」400；查不到或 disabled → 「token 无效」401
//
// 限流（安全改造 2026-12，契约 1.1/1.2）：按来源 IP 每分 rate_token_login_per_minute，
// 超限 429。开关 rate_token_login_enabled 关闭时完全放行且不计数。
// 判定排在查库之前（与 login-email 同序），但不区分 token 是否存在 —— 这个端点
// 本来就是拿 token 换 access_token，按 IP 总量卡住即可挡住批量试 token。
func (h *Handler) handleLogin(c *gin.Context) {
	ctx := c.Request.Context()
	ip := clientIP(c)
	limits := h.loadRateLimits(ctx)
	if blocked, err := h.tokenLoginBlocked(ctx, ip, limits); err != nil {
		h.logger.Printf("login 限流查询失败: %v", err)
	} else if blocked {
		failStatus(c, rateTooOftenMsg, 429, http.StatusTooManyRequests)
		return
	}
	if err := h.recordTokenLogin(ctx, ip, limits); err != nil {
		h.logger.Printf("login 记数失败: %v", err)
	}

	input := jsonInput(c)
	// 人机验证（Token 登录口，开关 captcha_on_user_token_login，默认关）。
	// 放在查库之前：没过就不碰 users 表，也不给试 token 的批量请求省下一次查询。
	turnstileToken, _ := input["turnstile_token"].(string)
	if !h.captchaGate(c, turnstileToken, "user_token_login") {
		fail(c, "请先完成人机验证", 400)
		return
	}
	rawToken, ok := input["token"]
	// PHP: $token = $data['token'] ?? null; if (!$token) → 「token 必填」。
	if !ok || phpFalsy(rawToken) {
		fail(c, "token 必填", 400)
		return
	}
	token, isScalar := inputString(rawToken)
	if !isScalar {
		fail(c, "token 必填", 400)
		return
	}

	user, err := h.store.UserByToken(ctx, token)
	if err != nil && !IsNoRows(err) {
		h.logger.Printf("login 查询 user 失败: %v", err)
		fail(c, "服务器错误", 500)
		return
	}
	if user == nil || !user.Enabled {
		fail(c, "token 无效", 401)
		return
	}

	accessToken, err := h.createAccessToken(ctx, user.ID)
	if err != nil {
		h.logger.Printf("login 签发 access_token 失败: %v", err)
		fail(c, "服务器错误", 500)
		return
	}
	// 审计：登录是匿名请求（session 还没建立），把用户塞进 context，
	// 让 OperationLogMiddleware 取到邮箱 —— 否则「用户登录」看不出是谁。
	c.Set("api.user", user)
	success(c, jo("access_token", accessToken))
}

// handleLoginEmail 对齐 AuthController::loginEmail（含 RateGuard 的锁定语义）。
func (h *Handler) handleLoginEmail(c *gin.Context) {
	input := jsonInput(c)
	email, emailOK := inputString(input["email"])
	password, passwordOK := inputString(input["password"])

	// PHP 的判定是 !$email || !$password：null / 空串 / "0" / 0 都算未填。
	if !emailOK || !passwordOK || phpFalsy(input["email"]) || phpFalsy(input["password"]) {
		fail(c, "邮箱和密码必填", 400)
		return
	}

	ctx := c.Request.Context()
	ip := clientIP(c)
	limits := h.loadRateLimits(ctx)

	// 人机验证（邮箱密码登录口，开关 captcha_on_user_email_login，默认关）。
	// 与 Token 登录同序：限流之后、查库/比对密码之前。
	turnstileToken, _ := input["turnstile_token"].(string)
	if !h.captchaGate(c, turnstileToken, "user_email_login") {
		fail(c, "请先完成人机验证", 400)
		return
	}

	// 登录锁定：锁定期内连正确密码也拒。
	if blocked, err := h.loginBlocked(ctx, email, ip, limits); err != nil {
		h.logger.Printf("login-email 限流查询失败: %v", err)
	} else if blocked {
		failStatus(c, rateTooOftenMsg, 429, http.StatusTooManyRequests)
		return
	}

	user, err := h.store.UserByEmail(ctx, email)
	if err != nil && !IsNoRows(err) {
		h.logger.Printf("login-email 查询 user 失败: %v", err)
		fail(c, "服务器错误", 500)
		return
	}

	if user == nil || !user.Password.Valid || user.Password.String == "" ||
		bcrypt.CompareHashAndPassword([]byte(user.Password.String), []byte(password)) != nil {
		// 邮箱不存在与密码错误共用同一条文案，计数也共用同一个键。
		if rerr := h.recordLoginFailure(ctx, email, ip, limits); rerr != nil {
			h.logger.Printf("login-email 记失败次数失败: %v", rerr)
		}
		fail(c, "邮箱或密码错误", 401)
		return
	}

	if !user.Enabled {
		fail(c, "账号已禁用", 403)
		return
	}

	if cerr := h.clearLoginFailures(ctx, email, ip); cerr != nil {
		h.logger.Printf("login-email 清失败次数失败: %v", cerr)
	}

	accessToken, err := h.createAccessToken(ctx, user.ID)
	if err != nil {
		h.logger.Printf("login-email 签发 access_token 失败: %v", err)
		fail(c, "服务器错误", 500)
		return
	}
	// 审计：同 handleLogin，把用户塞进 context 让审计记到邮箱
	c.Set("api.user", user)
	success(c, jo("access_token", accessToken))
}

// handleRegister 对齐 AuthController::register。
//
// 顺序很关键（每一步的失败文案与 code 都要对上）：
//
//	IP 限流（放行即记数）→ 必填 → 邮箱格式 → 密码至少 6 字节
//	→ 验证码（有 register_email_verify 走邮箱验证码，否则走图形验证码）
//	→ 邮箱已注册 → 建号 → 异步下发 client → 签发 access_token
func (h *Handler) handleRegister(c *gin.Context) {
	// 注册响应不能被审计写库拖慢；中间件会在响应完成后异步落 operation_logs。
	c.Set(httpx.OpLogAfterResponseKey, true)

	input := jsonInput(c)
	email, _ := inputString(input["email"])
	password, _ := inputString(input["password"])
	captcha, _ := inputString(input["captcha"])
	emailCode, _ := inputString(input["email_code"])

	ctx := c.Request.Context()
	ip := clientIP(c)
	limits := h.loadRateLimits(ctx)

	// 注册按 IP 限流，入口先卡一道；放行即记数（后面的校验失败分支同样占额度）。
	if blocked, err := h.registerBlocked(ctx, ip, email, limits); err != nil {
		h.logger.Printf("register 限流查询失败: %v", err)
	} else if blocked {
		failStatus(c, rateTooOftenMsg, 429, http.StatusTooManyRequests)
		return
	}
	if err := h.recordRegister(ctx, ip, email, limits); err != nil {
		h.logger.Printf("register 记数失败: %v", err)
	}

	if phpFalsy(input["email"]) || phpFalsy(input["password"]) {
		fail(c, "邮箱和密码必填", 400)
		return
	}
	// PHP 用 filter_var(FILTER_VALIDATE_EMAIL)，比 Validator 的 email 规则更严。
	if !filterValidateEmail(email) {
		fail(c, "邮箱格式不正确", 400)
		return
	}
	if phpStrlen(password) < 6 {
		fail(c, "密码至少 6 位", 400)
		return
	}

	configs, cfgErr := h.store.SiteConfigMany(ctx, []string{
		"register_email_verify",
		cfgRegisterEmailAllowedDomains,
		cfgRegisterEmailBlockedDomains,
	})
	if cfgErr != nil {
		h.logger.Printf("register 读取站点配置失败: %v", cfgErr)
	}
	// 邮箱域名白名单 / 一次性邮箱拦截：必须在「格式校验之后、发码或建号之前」，
	// 也让一次性邮箱连发码都拿不到。配置为空时不启用（行为同升级前）。
	if !emailDomainAllowed(configs, email) {
		fail(c, msgEmailDomainDenied, 400)
		return
	}
	useEmailVerify := phpTruthy(configs["register_email_verify"])

	// 人机验证挡在两种模式之前（Issue #184-2：原来只写在图形码 else 分支里，
	// 开了邮箱验证就整段跳过）。
	//
	// 邮箱模式的特殊处理：发码接口（/api/email-verify/send）已经验过一次人机，
	// 注册时再强制会逼用户为一次注册算两遍 PoW。所以这里——
	//   - 传了 turnstile_token：必须验（不能只收不用）
	//   - 没传 + 邮箱模式：放行，靠「发码时的 PoW + 一次性邮箱码 + 邮箱唯一」兜住
	//   - 没传 + 图形码模式：必须验
	// 是否真的校验由注册入口的开关（captcha_on_register）决定，captchaGate 内部判断。
	turnstileToken, _ := input["turnstile_token"].(string)
	if turnstileToken != "" || !useEmailVerify {
		if !h.captchaGate(c, turnstileToken, "register") {
			fail(c, "请先完成人机验证", 400)
			return
		}
	}

	if useEmailVerify {
		if emailCode == "" {
			fail(c, "邮箱验证码必填", 400)
			return
		}
		cached, ok, err := h.cache.Get(ctx, emailVerifyKey(email))
		if err != nil {
			h.logger.Printf("register 读取邮箱验证码失败: %v", err)
		}
		// PHP 是严格比较（$cachedCode !== $emailCode），缓存里是字符串 ——
		// 客户端把验证码当数字提交（JSON number）时，PHP 判为不等，这里同样判不等。
		if !ok || !phpValueIsString(input["email_code"]) || cachedString(cached) != emailCode {
			fail(c, "邮箱验证码错误", 400)
			return
		}
		if err := h.cache.Forget(ctx, emailVerifyKey(email)); err != nil {
			h.logger.Printf("register 删除邮箱验证码失败: %v", err)
		}
	} else if !h.captchaEnabled(ctx) {
		// 图形码模式（仅在完全没配人机验证时启用）：
		// 上面已经统一过了 captchaGate，这里不再重复。
		// 图形验证码：PHP 从 session 读，Go 从签名 cookie 读（见 session.go 的说明）。
		stored, ok := verifyCaptcha(h.captchaSecret, captchaCookieValue(c), h.now().Unix())
		if !ok || phpStrToLower(captcha) != phpStrToLower(stored) {
			fail(c, "验证码错误", 400)
			return
		}
		clearCaptchaCookie(c)
	}

	exists, err := h.store.EmailExists(ctx, email)
	if err != nil {
		h.logger.Printf("register 查询邮箱失败: %v", err)
		fail(c, "服务器错误", 500)
		return
	}
	if exists {
		// 防邮箱枚举：对外与正常提交返回同一种成功响应，不暴露该邮箱是否已存在。
		// 真实注册流程不受影响（新邮箱照旧建号、签发 token）。
		c.Set(httpx.OpLogErrorKey, registerExistingEmailAuditNote)
		c.Set("oplog.actor_name", email)
		if h.logger != nil {
			h.logger.Printf("register 邮箱已存在，返回通用响应: %s", maskEmail(email))
		}
		time.Sleep(registerExistingEmailDelay)
		success(c, nil, msgRegisterGeneric)
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), h.bcryptCost)
	if err != nil {
		h.logger.Printf("register 生成密码哈希失败: %v", err)
		fail(c, "服务器错误", 500)
		return
	}

	user, err := h.store.CreateUser(ctx, CreateUserInput{
		Email:        email,
		PasswordHash: string(hash),
		Token:        "sub_" + randomString(32),
		UUID:         newUUIDv4(),
		Protocol:     "vless",
	})
	if err != nil {
		h.logger.Printf("register 建号失败: %v", err)
		fail(c, "服务器错误", 500)
		return
	}

	accessToken, err := h.createAccessToken(ctx, user.ID)
	if err != nil {
		h.logger.Printf("register 签发 access_token 失败: %v", err)
		fail(c, "服务器错误", 500)
		return
	}

	// 注册是匿名请求（没有 session），把新建的用户对象塞进 context：
	// OperationLogMiddleware 的 actor 提取会按反射取 ID/Email 写进 operation_logs，
	// 否则「用户注册」这条审计只有 IP 和时间，管理员看不出注册的是谁。
	c.Set("api.user", user)

	success(c, jo(
		"access_token", accessToken,
		"token", user.Token,
		"provisioning", true,
	), "注册成功")
}

// createAccessToken 对齐 AuthController::createAccessToken：64 位随机、30 天过期。
func (h *Handler) createAccessToken(ctx context.Context, userID uint64) (string, error) {
	token := randomString(64)
	expires := h.now().Add(h.tokenTTL)
	if err := h.store.CreateAccessToken(ctx, userID, token, expires); err != nil {
		return "", err
	}
	return token, nil
}

// ---- 随机串 / UUID ----

// randomString 对齐 Str::random($n) 的字符空间（base64 去掉 '/' '+' '='，即 [A-Za-z0-9]）。
//
// 实现方式略有不同但分布等价：直接取 62 进制字符（PHP 是先 base64 再剔除三个字符，
// 分布轻微不均但没有安全影响；令牌熵都在 32/64 字符 × log2(62) 之上）。
func randomString(n int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	buf := randomBytes(n)
	out := make([]byte, n)
	for i := 0; i < n; i++ {
		out[i] = alphabet[int(buf[i])%len(alphabet)]
	}
	return string(out)
}

// newUUIDv4 对齐 Str::uuid()->toString()：8-4-4-4-12 小写十六进制，version=4、variant=10xx。
func newUUIDv4() string {
	b := randomBytes(16)
	b[6] = (b[6] & 0x0F) | 0x40
	b[8] = (b[8] & 0x3F) | 0x80
	var dst [36]byte
	hex.Encode(dst[0:8], b[0:4])
	dst[8] = '-'
	hex.Encode(dst[9:13], b[4:6])
	dst[13] = '-'
	hex.Encode(dst[14:18], b[6:8])
	dst[18] = '-'
	hex.Encode(dst[19:23], b[8:10])
	dst[23] = '-'
	hex.Encode(dst[24:36], b[10:16])
	return string(dst[:])
}

// filterValidateEmail 对齐 filter_var($email, FILTER_VALIDATE_EMAIL)。
//
// 与 Validator 的 email 规则（RFC）不同：注册用的是 filter_var，它更严 ——
// 例如 "用户@b.co" 能过 RFC 却过不了 filter_var，a@b 也不合法（无点域名）。
// 这里实现其可观测口径（对拍自真实 PHP，见 auth_test.go 的语料）。
func filterValidateEmail(s string) bool {
	if s == "" || strings.ContainsAny(s, "\r\n ") {
		return false
	}
	at := strings.LastIndexByte(s, '@')
	if at <= 0 || at == len(s)-1 {
		return false
	}
	local, domain := s[:at], s[at+1:]
	// 未加引号的 local part 内不允许再出现 @（引号内的按 quoted-pair 合法，如 "a@b"@c.co）。
	if !strings.HasPrefix(local, `"`) && strings.Count(local, "@") > 0 {
		return false
	}

	if !filterLocalOK(local) {
		return false
	}
	if strings.HasPrefix(domain, "[") {
		// IP 字面量：[1.2.3.4] 通过；[IPv6:...] 通过。
		if !strings.HasSuffix(domain, "]") {
			return false
		}
		inner := domain[1 : len(domain)-1]
		if strings.HasPrefix(inner, "IPv6:") {
			return strings.Contains(inner, ":")
		}
		return ipv4Literal(inner)
	}
	return filterDomainOK(domain)
}

// filterLocalOK 对齐 FILTER_VALIDATE_EMAIL 的 local part：dot-atom（ASCII atext）
// 或引号包裹；不允许首尾点、连续点。
func filterLocalOK(local string) bool {
	if local == "" {
		return false
	}
	if strings.HasPrefix(local, `"`) {
		// filter_var 接受不加空格的引号串（"ab"@c.co），但拒绝带空格的（"a b"@c.co）——
		// 与 RFC（允许 quoted-pair）不同，这里按 PHP 的可观测口径来。
		if len(local) < 2 || !strings.HasSuffix(local, `"`) {
			return false
		}
		inner := local[1 : len(local)-1]
		for i := 0; i < len(inner); i++ {
			c := inner[i]
			if c == ' ' || c == '	' || c < 0x20 || c == 0x7F {
				return false
			}
		}
		return true
	}
	if strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") {
		return false
	}
	const atext = "!#$%&'*+-/=?^_`{|}~."
	for i := 0; i < len(local); i++ {
		c := local[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte(atext, c) >= 0:
		default:
			return false // 含非 ASCII（如中文）→ filter_var 拒绝
		}
	}
	return true
}

// filterDomainOK 对齐 FILTER_VALIDATE_EMAIL 的 domain：至少一个点、标签字母数字或 '-'、
// 末段标签必须以字母开头（数字或连字符开头会被拒），标签不以 '-' 开头/结尾。
func filterDomainOK(domain string) bool {
	if domain == "" || strings.HasSuffix(domain, ".") {
		return false
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return false // "a@b" 不合法：必须有点
	}
	last := labels[len(labels)-1]
	if last == "" {
		return false
	}
	// TLD：filter_var 要求以字母开头（"a@b.c1" 通过、"a@b.1c" 不通过）。
	if c := last[0]; c >= '0' && c <= '9' {
		return false
	}
	if last[0] == '-' || last[len(last)-1] == '-' {
		return false
	}

	for _, label := range labels {
		if label == "" || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			switch {
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-':
			default:
				return false
			}
		}
	}
	return true
}

// captchaCookieValue 取验证码 cookie（不存在返回空串）。
func captchaCookieValue(c *gin.Context) string {
	v, err := c.Cookie(captchaCookieName)
	if err != nil {
		return ""
	}
	return v
}
