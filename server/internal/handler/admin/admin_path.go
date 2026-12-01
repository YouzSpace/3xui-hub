package admin

// 管理端路径前缀配置（/admin-api/admin-path，安全改造 · 任务 C）。
//
//   GET  → {path: "admin"}                   读当前路径（永不空，默认 admin）
//   PUT  → body {path: "mypanel"}            校验 → 写 site_configs.admin_path → 立即生效
//
// 生效链路（保存后不需要重启）：
//   - httpx.SetAdminPath 写 atomic，下一次请求的 gin 外层重写中间件就按新前缀走；
//   - index.html 每次请求现读 GetAdminPath() 注入 window.__ADMIN_PATH__；
//   - 旧的 /admin、/admin-api 不在白名单/不在匹配前缀里 → 直接 404。
//
// 保存请求本身是打「旧前缀」进来的（此时还没切换），切换后旧前缀失效 ——
// 所以前端保存成功后整页跳到新地址并重新登录（会话 cookie 的 Path 是 /，不失效）。

import (
	"context"
	"strings"

	"controlhub-server/internal/httpx"

	"github.com/gin-gonic/gin"
)

// adminPathConfigKey 是 site_configs 里保存后台路径的键。
const adminPathConfigKey = "admin_path"

// AdminPathStore 是本域需要的最小 site_configs 读写能力。
//
// 故意不用整个 MailStore：本域只碰 admin_path 一个键，窄接口让单测不必实现
// 邮件域的一堆方法，也避免把「路径配置」和「发信」在类型上绑死。
type AdminPathStore interface {
	MailConfigMany(ctx context.Context, keys []string) (map[string]string, error)
	MailConfigSetMany(ctx context.Context, kv map[string]string) error
}

// AdminPathDomain 是后台路径配置的 HTTP 入口。
type AdminPathDomain struct {
	store AdminPathStore // 复用邮件域的 site_configs 读写（同一张 site_configs 表）
}

// AdminPathDeps 组装依赖。
type AdminPathDeps struct {
	Store AdminPathStore
}

// NewAdminPathDomain 构造。Store 为空直接 panic：配置读写不能静默降级。
func NewAdminPathDomain(d AdminPathDeps) *AdminPathDomain {
	if d.Store == nil {
		panic("admin: AdminPathStore 不能为空")
	}
	return &AdminPathDomain{store: d.Store}
}

// Register 挂路由（在 adminGroup 内，自动带 AdminAuth）。
func (d *AdminPathDomain) Register(r gin.IRouter) {
	r.GET("/admin-path", d.show)
	r.PUT("/admin-path", d.save)
}

// fail 输出失败体（与本包其它域同款：PHP json_encode 口径 + 真实 HTTP status）。
func (d *AdminPathDomain) fail(c *gin.Context, msg string, code int) {
	writeJSONStatus(c, phpEncode(jo("code", code, "msg", msg, "data", nil)), code)
}

// show 回当前后台路径。
func (d *AdminPathDomain) show(c *gin.Context) {
	writeJSON(c, phpEncode(jo("code", 0, "msg", "ok", "data", jo("path", httpx.GetAdminPath()))))
}

// save 校验并保存后台路径，立即生效。
//
// 校验用「去首尾空白后的原值」——不做小写化：契约要求只接受小写字母/数字/连字符，
// 传 "Admin" 必须 400，而不是被悄悄改成 "admin" 保存（用户会以为保存了自己的值）。
func (d *AdminPathDomain) save(c *gin.Context) {
	data := jsonInput(c)
	raw, _ := data["path"].(string)
	p := strings.TrimSpace(raw)
	if p == "" {
		d.fail(c, "后台路径不能为空", 400)
		return
	}
	if err := httpx.ValidateAdminPath(p); err != nil {
		d.fail(c, err.Error(), 400)
		return
	}

	// 与当前一致：直接成功，不重复写库（幂等，避免无意义 updated_at 抖动）。
	if p != httpx.GetAdminPath() {
		if err := d.store.MailConfigSetMany(ctxOf(c), map[string]string{adminPathConfigKey: p}); err != nil {
			d.fail(c, "保存后台路径失败", 500)
			return
		}
		// 写库成功后再切内存值：写失败时保持旧路径可用，用户可重试。
		httpx.SetAdminPath(p)
	}

	writeJSON(c, phpEncode(jo("code", 0, "msg", "ok", "data", jo("path", httpx.GetAdminPath()))))
}
