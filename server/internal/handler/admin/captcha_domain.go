package admin

// 人机验证（/admin-api/captcha）：支持多服务商。
//
// 独立成一个域而不是塞进邮件设置：这些 key 跟 SMTP 一点关系没有，
// 而且服务商会不断增加（Turnstile / ALTCHA / Cap / 以后可能还有别的）。
//
// 键设计：
//   captcha_provider     当前启用：'' = 不启用 / turnstile / altcha / cap
//   captcha_fallback     备用服务商：主服务商加载或校验失败时自动切到它，同样取值
//   turnstile_site_key   公开 key，前端渲染 widget 用
//   turnstile_secret     服务端校验用，加密存（和 smtp_password 同一套 Crypt）
//   altcha_hmac_key      ALTCHA 验签密钥，加密存（泄露就等于能伪造通过）
//   altcha_cost          PBKDF2 迭代次数（越大越抗刷也越慢；SHA 系已移除，只剩 PBKDF2）
//   altcha_ttl_minutes   challenge 有效期（分钟），过期 payload 直接作废
//   cap_endpoint         Cap 服务 API 地址，形如 http://127.0.0.1:3000/cap
//   cap_site_key         Cap widget 用的公开标识
//
// 入口开关（值 '1'/'0'，空按关闭处理）：
//   captcha_on_register         注册
//   captcha_on_send_code        发送邮箱验证码（注册 / 找回密码共用发码接口）
//   captcha_on_user_email_login 用户端邮箱密码登录
//   captcha_on_user_token_login 用户端 Token 登录
//   captcha_on_forgot_password  找回密码发码
//   captcha_on_admin_login      管理员登录
//
// 配了 provider 不等于处处强制：每个入口单独开，避免「只想挡注册」的站被迫
// 让管理员登录也算一遍 PoW。

import (
	"context"
	"database/sql"
	"log"
	"strconv"
	"strings"
	"time"

	lcrypto "controlhub-server/internal/crypto"

	"github.com/gin-gonic/gin"
)

// 入口开关的 site_configs 键。
const (
	CaptchaOnRegister       = "captcha_on_register"
	CaptchaOnSendCode       = "captcha_on_send_code"
	CaptchaOnUserEmailLogin = "captcha_on_user_email_login"
	CaptchaOnUserTokenLogin = "captcha_on_user_token_login"
	CaptchaOnForgotPassword = "captcha_on_forgot_password"
	CaptchaOnAdminLogin     = "captcha_on_admin_login"
)

// captchaScopeKeys 是入口 scope → 开关键。scope 由各调用点显式传入。
var captchaScopeKeys = map[string]string{
	"register":         CaptchaOnRegister,
	"send_code":        CaptchaOnSendCode,
	"user_email_login": CaptchaOnUserEmailLogin,
	"user_token_login": CaptchaOnUserTokenLogin,
	"forgot_password":  CaptchaOnForgotPassword,
	"admin_login":      CaptchaOnAdminLogin,
}

// captchaScopeKeyList 是 6 个开关键的固定顺序（惰性补写用）。
var captchaScopeKeyList = []string{
	CaptchaOnRegister,
	CaptchaOnSendCode,
	CaptchaOnUserEmailLogin,
	CaptchaOnUserTokenLogin,
	CaptchaOnForgotPassword,
	CaptchaOnAdminLogin,
}

// CaptchaScopeKey 把入口 scope 映射成 site_configs 开关键。
// 第二个返回值为 false 表示 scope 未登记（调用方应保守按旧行为处理）。
func CaptchaScopeKey(scope string) (string, bool) {
	k, ok := captchaScopeKeys[strings.TrimSpace(scope)]
	return k, ok
}

// captchaConfigKeys 是本域读写的全部键。
// provider 单独一列：以后加新厂商时老配置不用迁移，改这一列即可切换。
var captchaConfigKeys = []string{
	"captcha_provider",
	"captcha_fallback",
	"turnstile_site_key",
	"turnstile_secret",
	"altcha_hmac_key",
	"altcha_cost",
	"altcha_ttl_minutes",
	"cap_endpoint",
	"cap_site_key",
	CaptchaOnRegister,
	CaptchaOnSendCode,
	CaptchaOnUserEmailLogin,
	CaptchaOnUserTokenLogin,
	CaptchaOnForgotPassword,
	CaptchaOnAdminLogin,
}

// captchaScopeDefaultOn 记录升级前「配了 provider 就强制」的三个入口。
// 其余三个是本次新增的入口，升级默认关闭（加功能不改变既有体验）。
var captchaScopeDefaultOn = map[string]bool{
	CaptchaOnRegister:   true,
	CaptchaOnSendCode:   true,
	CaptchaOnAdminLogin: true,
}

// EnsureCaptchaScopeDefaults 是升级兼容的惰性补写：
// 6 个入口开关一个都不存在、且 captcha_provider 非空时，按升级前行为写入默认值
// （register / send_code / admin_login 为 '1'，其余为 '0'）。已存在任一键则完全不动。
//
// 幂等：重复调用只会读到已存在的键并直接返回。失败由调用方记日志，不阻断请求。
func EnsureCaptchaScopeDefaults(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	probe := append(append([]string{}, captchaScopeKeyList...), "captcha_provider")
	marks := make([]string, 0, len(probe))
	args := make([]any, 0, len(probe))
	for _, k := range probe {
		marks = append(marks, "?")
		args = append(args, k)
	}
	rows, err := db.QueryContext(ctx,
		"SELECT `key`, value FROM site_configs WHERE `key` IN ("+strings.Join(marks, ",")+")", args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	existing := map[string]string{}
	for rows.Next() {
		var k string
		var v sql.NullString
		if err := rows.Scan(&k, &v); err != nil {
			return err
		}
		existing[k] = v.String
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for _, k := range captchaScopeKeyList {
		if _, ok := existing[k]; ok {
			return nil // 已存在任一开关：说明不是本次升级前的旧库，不动
		}
	}
	if strings.TrimSpace(existing["captcha_provider"]) == "" {
		return nil // 没启用过人机验证：不需要补写
	}

	now := time.Now().UTC().Truncate(time.Second)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, k := range captchaScopeKeyList {
		v := "0"
		if captchaScopeDefaultOn[k] {
			v = "1"
		}
		// INSERT IGNORE：并发下管理员刚好先保存了该键时，不能把管理员的值覆盖回默认值。
		if _, err := tx.ExecContext(ctx,
			"INSERT IGNORE INTO site_configs (`key`, value, created_at, updated_at) VALUES (?, ?, ?, ?)",
			k, v, now, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// captchaSecretKeys 是需要加密存储的键（其余按明文存）。
var captchaSecretKeys = map[string]bool{
	"turnstile_secret": true,
	"altcha_hmac_key":  true,
}

// captchaProviders 是允许的 provider 值：空 = 不启用。
var captchaProviders = map[string]bool{
	"":          true,
	"turnstile": true,
	"altcha":    true,
	"cap":       true,
}

// CaptchaDomain 是人机验证配置的 HTTP 入口。
type CaptchaDomain struct {
	store  MailStore // 复用邮件域的站点配置读写（同一张 site_configs 表）
	appKey []byte    // 加密 secret，和 smtp_password 同一套
	// db 只用于升级兼容的惰性补写（EnsureCaptchaScopeDefaults）。nil 时跳过补写，
	// 配置读写仍走 store（单测可不提供 DB）。
	db     *sql.DB
	logger loggerLike
}

// CaptchaDeps 组装依赖。
type CaptchaDeps struct {
	Store  MailStore
	AppKey []byte
	// DB 可选：提供时 show 会做一次升级兼容的入口开关补写。
	DB     *sql.DB
	Logger loggerLike
}

// NewCaptchaDomain 构造。Store 为空直接 panic：配置读写不能静默降级。
func NewCaptchaDomain(d CaptchaDeps) *CaptchaDomain {
	if d.Store == nil {
		panic("admin: CaptchaStore 不能为空")
	}
	logger := d.Logger
	if logger == nil {
		logger = log.Default()
	}
	return &CaptchaDomain{store: d.Store, appKey: d.AppKey, db: d.DB, logger: logger}
}

// ok / fail 是这一个小域的响应捷径，和 MailDomain 的那两个同款。
func (d *CaptchaDomain) ok(c *gin.Context, data any) {
	writeJSON(c, phpEncode(jo("code", 0, "msg", "ok", "data", data)))
}

func (d *CaptchaDomain) fail(c *gin.Context, msg string, code int) {
	writeJSONStatus(c, phpEncode(jo("code", code, "msg", msg, "data", nil)), code)
}

// Register 挂路由。
func (d *CaptchaDomain) Register(r gin.IRouter) {
	r.GET("/captcha", d.show)
	r.PUT("/captcha", d.save)
}

// show 读配置。secret 解密后回显（管理员要能看到自己填了什么；空值就是空）。
func (d *CaptchaDomain) show(c *gin.Context) {
	ctx := ctxOf(c)
	// 老站升级：6 个入口开关一个都没有时按升级前行为补写一次（幂等，失败只记日志）。
	if d.db != nil {
		if err := EnsureCaptchaScopeDefaults(ctx, d.db); err != nil {
			d.logger.Printf("人机验证入口开关补写失败: %v", err)
		}
	}
	cfg, err := d.store.MailConfigMany(ctx, captchaConfigKeys)
	if err != nil {
		d.fail(c, "读取人机验证配置失败", 500)
		return
	}
	out := &jsObj{}
	// 没设过的键回默认值，让管理员看到「当前实际生效」的数字，而不是空白
	captchaDefaults := map[string]string{
		"altcha_cost":        "5000",
		"altcha_ttl_minutes": "10",
	}
	for _, k := range captchaConfigKeys {
		v := cfg[k]
		if v == "" {
			if dv, ok := captchaDefaults[k]; ok {
				v = dv
			}
		}
		if captchaSecretKeys[k] && v != "" {
			v = d.decrypt(v)
		}
		out.put(k, v)
	}
	// provider 为空就是「不启用」，不要根据 site_key 有没有值去猜。
	// 之前这里做过一次「有 key 就当成 turnstile」的兼容，结果管理员点「不启用」后
	// 保存成功、功能也确实停了，但下拉框又跳回 Cloudflare，看着像没保存。
	d.ok(c, out)
}

// save 写配置。secret 空值表示「保持原样」，避免管理员只想改 site key 时把 secret 清掉。
func (d *CaptchaDomain) save(c *gin.Context) {
	data := jsonInput(c)
	v := newValidator(ctxOf(c), data)
	v.field("captcha_provider", "nullable", "string", "max:32")
	v.field("captcha_fallback", "nullable", "string", "max:32")
	v.field("turnstile_site_key", "nullable", "string", "max:255")
	v.field("turnstile_secret", "nullable", "string", "max:255")
	v.field("altcha_hmac_key", "nullable", "string", "max:255")
	v.field("altcha_cost", "nullable", "integer")
	v.field("altcha_ttl_minutes", "nullable", "integer")
	v.field("cap_endpoint", "nullable", "string", "max:255")
	v.field("cap_site_key", "nullable", "string", "max:255")
	// 入口开关：前端传 '1'/'0'（checkbox 的 true-value/false-value），只收这两个值。
	for _, k := range captchaScopeKeyList {
		v.field(k, "nullable", "string", "in:0,1")
	}
	if !v.passes() {
		if err := v.storeFailure(); err != nil {
			d.fail(c, "校验人机验证配置失败", 500)
			return
		}
		d.fail(c, v.summary(), 400)
		return
	}

	provider, _ := data["captcha_provider"].(string)
	provider = strings.TrimSpace(provider)
	if !captchaProviders[provider] {
		d.fail(c, "不支持的人机验证服务商", 422)
		return
	}

	fallback, _ := data["captcha_fallback"].(string)
	fallback = strings.TrimSpace(fallback)
	if !captchaProviders[fallback] {
		d.fail(c, "不支持的备用服务商", 422)
		return
	}
	if fallback == provider && fallback != "" {
		d.fail(c, "备用服务商不能和主服务商相同", 422)
		return
	}

	kv := map[string]string{"captcha_provider": provider, "captcha_fallback": fallback}

	// 难度和有效期的范围：太小等于没防护，太大会把正常用户挡在门外
	if n, ok := intInput(data, "altcha_cost"); ok && n != 0 {
		if n < 1000 || n > 100000 {
			d.fail(c, "ALTCHA 的 cost（PBKDF2 迭代次数）需要在 1000 ~ 100000 之间", 422)
			return
		}
	}
	if n, ok := intInput(data, "altcha_ttl_minutes"); ok && n != 0 {
		if n < 1 || n > 60 {
			d.fail(c, "ALTCHA 有效期需要在 1 ~ 60 分钟之间", 422)
			return
		}
	}
	// 入口开关：缺省不写（保持库内原值），传了必须是 '1'/'0'。
	// 归一成这两个值再落库，避免前端传 true/false 之类把配置写脏。
	for _, k := range captchaScopeKeyList {
		raw, exists := data[k]
		if !exists || raw == nil {
			continue
		}
		s, _ := raw.(string)
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if s != "0" && s != "1" {
			d.fail(c, "人机验证入口开关的取值不合法", 422)
			return
		}
		kv[k] = s
	}

	for _, k := range captchaConfigKeys {
		if k == "captcha_provider" || k == "captcha_fallback" {
			continue
		}
		if _, isScope := captchaScopeKeys[strings.TrimPrefix(k, "captcha_on_")]; isScope {
			continue // 入口开关已在上面单独处理
		}
		raw, exists := data[k]
		if !exists {
			continue
		}
		s, _ := raw.(string)
		s = strings.TrimSpace(s)
		if captchaSecretKeys[k] {
			if s == "" {
				continue // 空 = 不改，保留库里原值
			}
			enc, err := lcrypto.EncryptString(s, d.appKey)
			if err != nil {
				d.fail(c, "加密密钥失败", 500)
				return
			}
			kv[k] = enc
			continue
		}
		kv[k] = s
	}

	// 启用某服务商时把必要项校验齐（secret 传空表示不改，要从库里补）
	if msg := d.checkRequired(c, provider, kv); msg != "" {
		d.fail(c, msg, 422)
		return
	}
	if fallback != "" {
		if msg := d.checkRequired(c, fallback, kv); msg != "" {
			d.fail(c, "备用服务商配置不全："+msg, 422)
			return
		}
	}

	if err := d.store.MailConfigSetMany(ctxOf(c), kv); err != nil {
		d.fail(c, "保存人机验证配置失败", 500)
		return
	}
	d.ok(c, nil)
}

// checkRequired 检查「启用该 provider 时缺不缺必填项」。
// secret 传空表示「不改」，所以要拿库里的值一起判断。
func (d *CaptchaDomain) checkRequired(c *gin.Context, provider string, kv map[string]string) string {
	if provider == "" {
		return ""
	}
	existing, _ := d.store.MailConfigMany(ctxOf(c), captchaConfigKeys)
	merged := func(k string) string {
		if v, ok := kv[k]; ok && v != "" {
			return v
		}
		return existing[k]
	}

	switch provider {
	case "turnstile":
		if merged("turnstile_site_key") == "" {
			return "启用 Turnstile 需要填 Site Key"
		}
		if merged("turnstile_secret") == "" {
			return "启用 Turnstile 需要填 Secret Key"
		}
	case "altcha":
		if merged("altcha_hmac_key") == "" {
			return "启用 ALTCHA 需要填 HMAC Key"
		}
	case "cap":
		if merged("cap_endpoint") == "" {
			return "启用 Cap 需要填服务地址（例如 http://127.0.0.1:3000/cap）"
		}
	}
	return ""
}

func (d *CaptchaDomain) decrypt(encrypted string) string {
	if len(d.appKey) == 0 {
		return ""
	}
	plain, err := lcrypto.DecryptString(encrypted, d.appKey)
	if err != nil {
		return ""
	}
	return plain
}

// intInput 从 JSON 输入里取整数。前端可能传数字也可能传字符串（表单输入框），两种都认。
func intInput(data map[string]any, key string) (int64, bool) {
	raw, ok := data[key]
	if !ok || raw == nil {
		return 0, false
	}
	switch v := raw.(type) {
	case float64:
		return int64(v), true
	case int64:
		return v, true
	case int:
		return int64(v), true
	case string:
		t := strings.TrimSpace(v)
		if t == "" {
			return 0, false
		}
		n, err := strconv.ParseInt(t, 10, 64)
		if err != nil {
			return 0, false
		}
		return n, true
	}
	return 0, false
}
