package admin

// 人机验证（/admin-api/captcha）：目前接 Cloudflare Turnstile。
//
// 独立成一个域而不是塞进邮件设置：后面要接 hCaptcha / reCAPTCHA / 自建滑块，
// 那些 key 跟 SMTP 一点关系没有，混在同一个表单里迟早要拆。
//
// 键设计：
//   captcha_provider    当前启用的服务商（turnstile；留空=不启用）
//   turnstile_site_key  公开 key，前端渲染 widget 用
//   turnstile_secret   服务端校验用，加密存（和 smtp_password 同一套 Crypt 实现）

import (
	"strings"

	lcrypto "controlhub-server/internal/crypto"

	"github.com/gin-gonic/gin"
)

// captchaConfigKeys 是本域读写的全部键。
// provider 单独一列：以后加新厂商时老配置不用迁移，改这一列即可切换。
var captchaConfigKeys = []string{
	"captcha_provider",
	"turnstile_site_key",
	"turnstile_secret",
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
	for _, k := range captchaConfigKeys {
		v := cfg[k]
		if k == "turnstile_secret" && v != "" {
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
	v.field("captcha_provider", "nullable", "string", "in:,turnstile")
	v.field("turnstile_site_key", "nullable", "string", "max:255")
	v.field("turnstile_secret", "nullable", "string", "max:255")
	if !v.passes() {
		if err := v.storeFailure(); err != nil {
			d.fail(c, "校验人机验证配置失败", 500)
			return
		}
		d.fail(c, v.summary(), 400)
		return
	}

	kv := map[string]string{}
	for _, k := range captchaConfigKeys {
		raw, exists := data[k]
		if !exists {
			continue
		}
		s, _ := raw.(string)
		s = strings.TrimSpace(s)
		if k == "turnstile_secret" {
			if s == "" {
				continue // 空 = 不改，保留库里原值
			}
			enc, err := lcrypto.EncryptString(s, d.appKey)
			if err != nil {
				d.fail(c, "加密 secret 失败", 500)
				return
			}
			kv[k] = enc
			continue
		}
		kv[k] = s
	}

	// 启用 turnstile 时必须两个 key 都在（否则前端渲染出永远过不了的 widget）
	if kv["captcha_provider"] == "turnstile" {
		existing, _ := d.store.MailConfigMany(ctxOf(c), []string{"turnstile_site_key", "turnstile_secret"})
		siteKey := firstNonEmpty(kv["turnstile_site_key"], existing["turnstile_site_key"])
		secret := firstNonEmpty(kv["turnstile_secret"], existing["turnstile_secret"])
		if siteKey == "" || secret == "" {
			d.fail(c, "启用 Turnstile 需要同时填 Site Key 和 Secret Key", 422)
			return
		}
	}

	if err := d.store.MailConfigSetMany(ctxOf(c), kv); err != nil {
		d.fail(c, "保存人机验证配置失败", 500)
		return
	}
	d.ok(c, nil)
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

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

