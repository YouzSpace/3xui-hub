package httpx

// 管理端 session 鉴权（P8d）。
//
// 对齐 backend/app/Http/Middleware/AdminAuth.php + Controllers/Admin/AuthController 的登录段：
//
//	session('admin_id') → Admin::find → 注入 $request->user()
//	缺失 / 查不到 → session 清键 + {"code":401,"msg":"未登录","data":null}（HTTP 200）
//
// 会话方案（MIGRATION.md「关键决策点 2」已拍板）：**独立 session**。Go 不读 Laravel 的
// sessions 表（payload 是 PHP 序列化/JSON + cookie 前缀加密，格式与 Go 侧不同），
// 切 Go 后管理员重新登录一次即可。因此这里用 App 自带的内存 SessionStore，
// 并用独立的 cookie 名（ch_admin_session），与 PHP 的 laravel-session 互不干扰 ——
// 灰度期两个后端指向同一浏览器时不会互相踩踏会话。
//
// 已知边界（交付风险，不是实现缺陷）：
//   - 内存 session 随进程重启丢失（需重新登录）、不跨实例共享；多实例部署需换 Redis/DB 后端；
//   - 不做会话滑动续期（Laravel 每次响应刷新过期时间），前端在 lifetime 内活跃即可用。

import (
	"database/sql"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	// AdminSessionCookie 是 Go 管理端会话 cookie 名（与 PHP 的 laravel-session 区分）。
	AdminSessionCookie = "ch_admin_session"

	// ctxAdminKey 是中间件注入管理员时用的 gin.Context 键。
	ctxAdminKey = "httpx.admin"
)

// AdminIdentity 是会话中保存的管理员身份（只取展示与鉴权需要的字段）。
//
// 密码哈希故意不放进上下文：中间件只需要「这个 session 属于哪个管理员」，
// 需要校验密码的端点（改密/改用户名/关 2FA）自己按 ID 重新查库。
type AdminIdentity struct {
	ID       uint64
	Username string
}

// SetAdminSession 为管理员签发一个新的会话：写 SessionStore + 下发 cookie。
//
// MaxAge 取 config/session.php 的 SESSION_LIFETIME（分钟，默认 120），与 PHP 的
// Set-Cookie: Max-Age=7200 对齐；HttpOnly + SameSite=Lax 与 PHP 的默认一致。
func (a *App) SetAdminSession(c *gin.Context, adminID uint64) string {
	id := NewSessionID()
	now := time.Now()
	// 记下首次登录的 IP/UA（安全审计 6.5）：后续请求用它判断「是不是同一台设备」。
	// UA 完全变化 → 强制重新登录；IP 变化只记日志（手机漫游很常见）。
	a.session.Set(id, SessionEntry{
		AdminID:   adminID,
		IP:        c.ClientIP(),
		UA:        c.Request.UserAgent(),
		CreatedAt: now,
		LastSeen:  now,
	})

	maxAge := 120 * 60
	if a.Cfg != nil && a.Cfg.Session.Lifetime > 0 {
		maxAge = int(a.Cfg.Session.Lifetime / time.Second)
	}
	secure := adminCookieSecure(c.Request)
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     AdminSessionCookie,
		Value:    id,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
	return id
}

// adminCookieSecure 判定管理端会话 cookie 是否加 Secure 标记。
//
// 为什么不能只看 c.Request.TLS：面板几乎都挂在 nginx/Caddy 反代后面，Go 收到的是
// 明文 HTTP，TLS != nil 恒为 false —— cookie 不带 Secure，浏览器在降级到 http
// 的请求里照样会带上它。反代场景以 X-Forwarded-Proto 为准。
//
// 优先级：
//   - COOKIE_SECURE=1 / 0 显式强制开 / 关（调试、自签证书、内网明文部署会用到）；
//   - 未设或取值无法识别 → 自动：直连 TLS 或 XFP 含 https。
func adminCookieSecure(r *http.Request) bool {
	switch strings.TrimSpace(os.Getenv("COOKIE_SECURE")) {
	case "1":
		return true
	case "0":
		return false
	}
	if r == nil {
		return false
	}
	return r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

// ClearAdminSession 注销会话：删存储 + 让浏览器丢弃 cookie（MaxAge=-1）。
//
// Secure 与本会话下发时同口径：浏览器只在同名 cookie 的安全属性匹配时才覆盖/删除，
// 设 Secure、删不设（或反过来）会留下一个删不掉的会话 cookie。
func (a *App) ClearAdminSession(c *gin.Context) {
	if id, err := c.Cookie(AdminSessionCookie); err == nil && id != "" {
		a.session.Del(id)
	}
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     AdminSessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   adminCookieSecure(c.Request),
		SameSite: http.SameSiteLaxMode,
	})
}

// AdminAuth 对齐 Middleware/AdminAuth.php：cookie → session store → 查 admins → 注入。
//
// 失败语义与 PHP 逐字一致（HTTP status 200，前端只看 code）：
//   - 没有 cookie / 会话不存在 ………「未登录」401
//   - admins 里查不到该 id ………清会话 +「未登录」401（PHP 同样 forget）
//   - 查库出错 ………这里回「服务器错误」500 并记日志；PHP 会把 PDO 异常文案透出，
//     故意不复刻（把 SQL 细节回给前端属于信息泄露），文案差异见交付风险。
func (a *App) AdminAuth(logf func(string, ...any)) gin.HandlerFunc {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return func(c *gin.Context) {
		id, err := c.Cookie(AdminSessionCookie)
		if err != nil || id == "" {
			adminFail(c, "未登录", 401)
			c.Abort()
			return
		}
		entry, ok := a.session.Get(id)
		if !ok {
			adminFail(c, "未登录", 401)
			c.Abort()
			return
		}
		adminID := entry.AdminID
		now := time.Now()

		// 会话硬过期（安全审计 6.5）：内存 session 原先永不过期，只能等进程重启。
		if a.Cfg != nil && a.Cfg.Session.Lifetime > 0 && now.Sub(entry.CreatedAt) > a.Cfg.Session.Lifetime {
			a.session.Del(id)
			logf("管理端会话已过期: admin=%d session=%s", adminID, shortSessionID(id))
			adminFail(c, "登录状态已过期，请重新登录", 401)
			c.Abort()
			return
		}

		// UA 完全变化 = 换了客户端（安全审计 6.5）：拒绝并要求重新登录。
		// 报告实测：token 被偷后可从任意设备无痕复用，服务端完全看不出来。
		// 空 UA 会话同样参与比对：攻击者不能靠「登录时没带 UA」跳过这道校验。
		if ua := c.Request.UserAgent(); ua != entry.UA {
			a.session.Del(id)
			logf("管理端会话 UA 变化，已强制下线: admin=%d session=%s ip=%s",
				adminID, shortSessionID(id), c.ClientIP())
			adminFail(c, "登录状态已失效，请重新登录", 401)
			c.Abort()
			return
		}
		// IP 变化默认只记日志（手机漫游 / 多出口切换太常见，拒了会天天掉线）；
		// SESSION_BIND_IP=1 时改为强制下线，与 UA 分支同口径（删会话 + 401）。
		if entry.IP != "" {
			if ip := c.ClientIP(); ip != entry.IP {
				if a.Cfg != nil && a.Cfg.Session.BindIP {
					a.session.Del(id)
					logf("管理端会话 IP 变化，已强制下线: admin=%d session=%s %s → %s",
						adminID, shortSessionID(id), entry.IP, ip)
					adminFail(c, "登录状态已失效，请重新登录", 401)
					c.Abort()
					return
				}
				logf("管理端会话 IP 变化（放行）: admin=%d session=%s %s → %s",
					adminID, shortSessionID(id), entry.IP, ip)
			}
		}

		// CSRF 同源校验（L17）：浏览器的跨站表单/JSON 请求会带上不同源的 Origin，
		// 在查库前就拒掉；非浏览器客户端不带 Origin/Referer，保持放行。
		if !adminSameOrigin(c) {
			logf("管理端请求来源校验失败: admin=%d method=%s path=%s origin=%q referer=%q host=%q",
				adminID, c.Request.Method, c.Request.URL.Path,
				c.Request.Header.Get("Origin"), c.Request.Header.Get("Referer"), c.Request.Host)
			adminFail(c, "请求来源校验失败", 403)
			c.Abort()
			return
		}
		a.session.Touch(id, now)

		var (
			username string
			got      uint64
		)
		err = a.DB.QueryRowContext(c.Request.Context(),
			"SELECT id, username FROM admins WHERE id = ?", adminID).Scan(&got, &username)
		if err == sql.ErrNoRows {
			a.session.Del(id)
			adminFail(c, "未登录", 401)
			c.Abort()
			return
		}
		if err != nil {
			logf("admin.auth 查询 admins 失败: %v", err)
			adminFail(c, "服务器错误", 500)
			c.Abort()
			return
		}

		// 默认口令/首次登录强制改密：只放行「读设置、改密、退出」这几条，
		// 其余管理接口一律拒绝。老库/最小测试库没有该列时按「不强制」处理；
		// 真实部署由 ensureSchema 补列，并在结构版本首次落库时标记默认口令。
		var mustChange bool
		if a.DB != nil {
			if err := a.DB.QueryRowContext(c.Request.Context(),
				"SELECT must_change_password FROM admins WHERE id = ?", adminID).Scan(&mustChange); err != nil {
				mustChange = false
			}
		}
		if mustChange && !allowBeforePasswordChange(c.Request.Method, c.Request.URL.Path) {
			adminFail(c, "首次登录请先修改管理员密码", 403)
			c.Abort()
			return
		}

		c.Set(ctxAdminKey, &AdminIdentity{ID: got, Username: username})
		c.Next()
	}
}

// adminSameOrigin 是管理端写请求的 CSRF 同源兜底（L17）。
//
// 规则：
//   - GET/HEAD/OPTIONS 放行（只读，不产生副作用）；
//   - 其余方法取 Origin，没有再看 Referer，解析后与请求 Host 的 hostname 比较
//     （忽略 scheme / 端口，大小写不敏感）；
//   - 头存在但解析失败、或不同源 → false；两者都没有 → true（curl / 服务端调用）。
//
// 只认 c.Request.Host，不采信 X-Forwarded-Host —— 后者可被客户端任意伪造。
func adminSameOrigin(c *gin.Context) bool {
	switch c.Request.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if origin := strings.TrimSpace(c.Request.Header.Get("Origin")); origin != "" {
		return sameOriginHost(origin, c.Request.Host)
	}
	if referer := strings.TrimSpace(c.Request.Header.Get("Referer")); referer != "" {
		return sameOriginHost(referer, c.Request.Host)
	}
	return true
}

// sameOriginHost 判断 raw（Origin/Referer）与请求 Host 的 hostname 是否一致。
func sameOriginHost(raw, reqHost string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Hostname(), requestHostOnly(reqHost))
}

// requestHostOnly 去掉 Host 头里的端口与 IPv6 方括号，得到可与 url.Hostname()
// 比较的裸主机名。
func requestHostOnly(host string) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		return strings.Trim(h, "[]")
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		return strings.Trim(host, "[]")
	}
	return host
}

// allowBeforePasswordChange 判断「必须先改密」的管理员还能访问哪些接口。
//
// 只允许前端完成改密流程所需的三类请求：读设置（拿 must_change_password）、
// 改密、退出；后台路径前缀已经在路由层重写成 /admin-api/*，这里按内部路径判断。
func allowBeforePasswordChange(method, path string) bool {
	switch {
	case method == http.MethodGet && (path == "/admin-api/settings" || path == "/admin-api/admin-path"):
		return true
	case method == http.MethodPost && (path == "/admin-api/change-password" ||
		path == "/admin-api/logout" || path == "/admin-api/logout-all"):
		return true
	}
	return false
}

// AdminFromContext 取中间件注入的管理员（鉴权组内必然非 nil）。
func AdminFromContext(c *gin.Context) *AdminIdentity {
	if v, ok := c.Get(ctxAdminKey); ok {
		if a, ok := v.(*AdminIdentity); ok {
			return a
		}
	}
	return nil
}

// StatusForCode 把业务 code 映射成真实 HTTP status（安全审计 6.1）。
//
// 为什么必须给真实状态码：nginx 日志里「读到数据」和「未登录被拒」原先都是 200，
// 入侵检测、限流、WAF 的按状态码匹配全部失效。body 仍保留 code 供前端判断 ——
// 前端拦截器把 HTTP status 与 body.code 归一成同一个 err.code 字段，前端零改动。
//
// 只映射 HTTP 语义的业务码；业务自定义码（如 1001）保持 200，那些是「提示」不是
// 「协议层失败」，改成非 2xx 会让浏览器/代理/前端重试逻辑误判。
func StatusForCode(code int) int {
	switch code {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
		http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity,
		http.StatusTooManyRequests, http.StatusInternalServerError,
		http.StatusBadGateway, http.StatusServiceUnavailable:
		return code
	}
	return http.StatusOK
}

// adminFail 输出 PHP json_encode 口径的失败体。
//
// 为什么不用本包的 Error()：httpx.Error 走 gin.H + encoding/json（中文原样输出、
// 转义 <>&），而 PHP 输出 \uXXXX、不转义 <>&。管理端要能跟 PHP 逐字节对拍，
// 所以这里复用最小编码器（只覆盖 status 里用到的类型）。
func adminFail(c *gin.Context, msg string, code int) {
	c.Data(StatusForCode(code), "application/json; charset=utf-8",
		adminPHPEncode(map[string]any{"code": code, "msg": msg, "data": nil},
			[]string{"code", "msg", "data"}))
}

// adminPHPEncode 按给定键序输出 PHP json_encode 默认选项的字节。
// 键序固定（PHP 关联数组保序），因此调用方显式传 keys。
func adminPHPEncode(obj map[string]any, keys []string) []byte {
	buf := make([]byte, 0, 96)
	buf = append(buf, '{')
	for i, k := range keys {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = appendAdminPHPString(buf, k)
		buf = append(buf, ':')
		buf = appendAdminPHPValue(buf, obj[k])
	}
	return append(buf, '}')
}

func appendAdminPHPValue(dst []byte, v any) []byte {
	switch t := v.(type) {
	case nil:
		return append(dst, "null"...)
	case string:
		return appendAdminPHPString(dst, t)
	case int:
		return strconv.AppendInt(dst, int64(t), 10)
	case bool:
		if t {
			return append(dst, "true"...)
		}
		return append(dst, "false"...)
	}
	return append(dst, "null"...)
}

// appendAdminPHPString 复刻 PHP json_encode 的字符串转义：\" \\ \/ 控制字符，
// 非 ASCII 一律 \uXXXX（BMP 外用 UTF-16 代理对）。
func appendAdminPHPString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	for _, r := range s {
		switch r {
		case '"':
			dst = append(dst, '\\', '"')
		case '\\':
			dst = append(dst, '\\', '\\')
		case '/':
			dst = append(dst, '\\', '/')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\f':
			dst = append(dst, '\\', 'f')
		default:
			switch {
			case r < 0x20:
				dst = append(dst, '\\', 'u', '0', '0', adminHex(byte(r)>>4), adminHex(byte(r)&0xF))
			case r < 0x80:
				dst = append(dst, byte(r))
			case r <= 0xFFFF:
				dst = appendAdminU16(dst, uint16(r))
			default:
				v := r - 0x10000
				dst = appendAdminU16(dst, uint16(0xD800+(v>>10)))
				dst = appendAdminU16(dst, uint16(0xDC00+(v&0x3FF)))
			}
		}
	}
	return append(dst, '"')
}

func appendAdminU16(dst []byte, v uint16) []byte {
	return append(dst, '\\', 'u',
		adminHex(byte(v>>12)&0xF), adminHex(byte(v>>8)&0xF),
		adminHex(byte(v>>4)&0xF), adminHex(byte(v)&0xF))
}

func adminHex(b byte) byte {
	if b < 10 {
		return '0' + b
	}
	return 'a' + b - 10
}

// shortSessionID 截断 session id 用于日志。
//
// 完整 session id 本身就是会话凭据 —— 落进日志等于把凭据写进可被读走的文件，
// 所以日志里只用前 8 位做关联。
func shortSessionID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8] + ".."
}
