package httpx

// 管理端路径前缀（安全改造 · 任务 C）。
//
// 后台默认挂在 /admin 与 /admin-api 下，这两个地址是公开扫描器的第一目标
// （/admin、/wp-admin、/admin-api/login 之类的字典请求）。允许改成任意前缀后，
// 扫描器打旧路径只能拿到 404，真正的入口路径只有站主知道。
//
// 运行期可改（保存后立即生效，不重启）：路径用 atomic.Value 存，
// 读多写少 —— 每个请求的中间件、SPA 白名单判定、index.html 注入都现读。
//
// 关键设计：**路由表仍然按 /admin-api 注册**。改路径只影响「外部看到的地址」，
// 20 多个管理子系统的 Register 调用一律不动；由路由层的重写中间件把
// /<custom>-api/* 内部改写成 /admin-api/*，再把旧的 /admin-api/* 打成 404。

import (
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
)

// DefaultAdminPath 是出厂路径。改回它 = 恢复成改造前的行为。
const DefaultAdminPath = "admin"

// adminPathValue 存当前路径（string）。必须在 init 里写入初值：
// atomic.Value 首次 Load 为空接口会 panic。
var adminPathValue atomic.Value

func init() {
	adminPathValue.Store(DefaultAdminPath)
}

// reservedAdminPaths 是后台路径不允许取的名字。
//
// 两类：
//   - 现有/未来会占用的后端与前端根：取了会与真实路由相撞，或把用户端页面
//     变成后台入口（比如取 login，/login 就同时是用户端登录页）。"admin-api"
//     取进去会派生 /admin-api-api，与真实接口前缀纠缠，同样拒绝。
//   - 与派生出的 API 前缀撞车的：取 x 会生成 /x-api，若 x 本身就叫 api，
//     会生成 /api-api；取 node-api 同理与节点通道相邻，语义上误导。
//
// 注意 admin **不在**这里：它是出厂默认值，必须允许「改回 admin 恢复原状」。
// 「不能新设成 admin」与「不能恢复成 admin」是两回事，保留字只挡前者没有意义
// （admin 已是默认，改回它就是回到默认行为），所以把它当合法默认值处理。
var reservedAdminPaths = map[string]bool{
	"api":             true,
	"admin-api":       true,
	"login":           true,
	"register":        true,
	"dashboard":       true,
	"forgot-password": true,
	"node-api":        true,
	"ws":              true,
	"assets":          true,
	"vendor":          true,
	"images":          true,
	"tutorials":       true,
	"static":          true,
}

// adminPathPattern 是允许的字符集：小写字母/数字/连字符，必须字母数字开头。
// 不用下划线/大写：路径会被直接拼进 URL 与路由树，限死字符集也顺带挡掉
// 路径穿越、百分号编码与大小写歧义（Vue Router 默认大小写敏感）。
var adminPathPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// adminPathMinLen / adminPathMaxLen 是长度边界。
//
// 下限 2：单字符前缀（如 /x）和常见静态路径/扫描器探测名太容易撞，
// 且 /x-api 这种极短前缀看起来不像危险入口。
// 上限 32：够长到有意义，又不会把 URL 撑得难用。
const (
	adminPathMinLen = 2
	adminPathMaxLen = 32
)

// GetAdminPath 返回当前生效的后台路径前缀（不含斜杠），默认 "admin"。
func GetAdminPath() string {
	if v, ok := adminPathValue.Load().(string); ok && v != "" {
		return v
	}
	return DefaultAdminPath
}

// SetAdminPath 切换后台路径。调用方必须先用 ValidateAdminPath 校验；
// 这里再做一次兜底 —— 非法值直接忽略，绝不把站点切到一个不可用的路径上。
func SetAdminPath(p string) {
	if ValidateAdminPath(p) != nil {
		return
	}
	adminPathValue.Store(p)
}

// AdminAPIPrefix 返回管理端 API 前缀（以 / 开头）："/" + p + "-api"。
func AdminAPIPrefix() string { return "/" + GetAdminPath() + "-api" }

// legacyAdminAPIPrefix 是路由表实际注册的前缀，也是重写目标。
const legacyAdminAPIPrefix = "/admin-api"

// LegacyAdminAPIPrefix 导出注册前缀，供路由组装方（cmd/server）判断 NoRoute 时的
// 「重写后的管理端路径」。路由表永远按它注册，不随配置变化。
const LegacyAdminAPIPrefix = legacyAdminAPIPrefix

// AdminAPIPathMatch 判断 p 是否落在当前管理端 API 前缀下（p 与 /x-api 或 /x-api/... 匹配）。
//
// 边界按「前缀 + 结尾」或「前缀 + /」判，而不是裸 HasPrefix：
// /mypanel-api2 不应被当成 /mypanel-api 的子路径。
func AdminAPIPathMatch(p string) bool {
	prefix := AdminAPIPrefix()
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

// IsLegacyAdminAPIPath 判断 p 是否落在注册前缀 /admin-api 下。
func IsLegacyAdminAPIPath(p string) bool {
	return p == legacyAdminAPIPrefix || strings.HasPrefix(p, legacyAdminAPIPrefix+"/")
}

// RewriteAdminAPIPath 把「当前管理端前缀」的请求路径改写成注册前缀 /admin-api 下的路径。
//
// 传入的 p 必须已经被 AdminAPIPathMatch 命中（同一次读到的路径值）；
// 返回值是内部路由树上真实存在的路径，例如：
//
//	/mypanel-api/users  → /admin-api/users
//	/mypanel-api        → /admin-api
//
// 当前路径就是 admin 时原样返回（与改造前完全一致）。
func RewriteAdminAPIPath(p string) string {
	prefix := AdminAPIPrefix()
	if p == prefix {
		return legacyAdminAPIPrefix
	}
	if strings.HasPrefix(p, prefix+"/") {
		return legacyAdminAPIPrefix + strings.TrimPrefix(p, prefix)
	}
	return p
}

// AdminAPIPrefixWithSlash 便于拼「/x-api/」做 HasPrefix（当前前缀 + 结尾斜杠）。
func AdminAPIPrefixWithSlash() string { return AdminAPIPrefix() + "/" }

// ValidateAdminPath 校验后台路径。合法返回 nil，非法返回带明确原因的错误
// （错误文案直接回给前端，所以用中文）。
//
// 契约：2-32 字符、`^[a-z0-9][a-z0-9-]*$`、不在保留字表；保留字之外的普通值都放行，
// 包括出厂默认 admin（改回 admin 就是恢复原状）。
func ValidateAdminPath(p string) error {
	if len(p) < adminPathMinLen || len(p) > adminPathMaxLen {
		return fmt.Errorf("后台路径长度需要在 %d ~ %d 个字符之间", adminPathMinLen, adminPathMaxLen)
	}
	if !adminPathPattern.MatchString(p) {
		return fmt.Errorf("后台路径只能使用小写字母、数字和连字符，且必须以字母或数字开头")
	}
	if reservedAdminPaths[p] {
		return fmt.Errorf("「%s」是系统保留路径，请换一个", p)
	}
	return nil
}

// NormalizeAdminPath 把库里的值收敛成合法路径：空/非法一律回落到默认 admin。
//
// 启动时读 site_configs 用：手工改库写进坏值时不能让进程起不来，
// 也不能让全站挂在一个坏前缀上。
func NormalizeAdminPath(raw string) string {
	p := strings.TrimSpace(strings.ToLower(raw))
	if ValidateAdminPath(p) != nil {
		return DefaultAdminPath
	}
	return p
}
