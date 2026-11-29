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
//   altcha_max_number    难度上限：浏览器从 0 试到它为止，平均试一半（越大越抗刷也越慢）
//   altcha_ttl_minutes   challenge 有效期（分钟），过期 payload 直接作废
//   cap_endpoint         Cap 服务 API 地址，形如 http://127.0.0.1:3000/cap
//   cap_site_key         Cap widget 用的公开标识

import (
	"strconv"
	"strings"

	lcrypto "controlhub-server/internal/crypto"

	"github.com/gin-gonic/gin"
)

// captchaConfigKeys 是本域读写的全部键。
// provider 单独一列：以后加新厂商时老配置不用迁移，改这一列即可切换。
var captchaConfigKeys = []string{
	"captcha_provider",
	"captcha_fallback",
	"turnstile_site_key",
	"turnstile_secret",
	"altcha_hmac_key",
	"altcha_max_number",
	"altcha_ttl_minutes",
	"cap_endpoint",
	"cap_site_key",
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
}

// CaptchaDeps 组装依赖。
type CaptchaDeps struct {
	Store  MailStore
	AppKey []byte
}

// NewCaptchaDomain 构造。Store 为空直接 panic：配置读写不能静默降级。
func NewCaptchaDomain(d CaptchaDeps) *CaptchaDomain {
	if d.Store == nil {
		panic("admin: CaptchaStore 不能为空")
	}
	return &CaptchaDomain{store: d.Store, appKey: d.AppKey}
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
	cfg, err := d.store.MailConfigMany(ctxOf(c), captchaConfigKeys)
	if err != nil {
		d.fail(c, "读取人机验证配置失败", 500)
		return
	}
	out := &jsObj{}
	// 没设过的键回默认值，让管理员看到「当前实际生效」的数字，而不是空白
	captchaDefaults := map[string]string{
		"altcha_max_number": "1000000",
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
	v.field("altcha_max_number", "nullable", "integer")
	v.field("altcha_ttl_minutes", "nullable", "integer")
	v.field("cap_endpoint", "nullable", "string", "max:255")
	v.field("cap_site_key", "nullable", "string", "max:255")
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
	if n, ok := intInput(data, "altcha_max_number"); ok && n != 0 {
		if n < 10000 || n > 10000000 {
			d.fail(c, "ALTCHA 难度需要在 10000 ~ 10000000 之间", 422)
			return
		}
	}
	if n, ok := intInput(data, "altcha_ttl_minutes"); ok && n != 0 {
		if n < 1 || n > 60 {
			d.fail(c, "ALTCHA 有效期需要在 1 ~ 60 分钟之间", 422)
			return
		}
	}
	for _, k := range captchaConfigKeys {
		if k == "captcha_provider" || k == "captcha_fallback" {
			continue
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
