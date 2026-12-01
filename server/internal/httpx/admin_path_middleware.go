package httpx

// 管理端路径重写：把「当前配置前缀」的 API 请求翻译成路由表真实注册的 /admin-api，
// 并把旧前缀 /admin-api 打成 404（安全改造 · 任务 C）。
//
// ⚠️ 为什么是 net/http 包装器而不是 gin 的 r.Use 中间件：
//
// gin 的路由匹配发生在全局中间件**之前**（engine.handleHTTPRequest 先用原始路径查
// 路由树，命中后才跑该路由的中间件链；没命中则只跑 NoRoute 链）。因此一个 gin 中间件
// 即使在链首把 c.Request.URL.Path 改成 /admin-api/*，也不会触发重新匹配 —— 它只会
// 改掉「已经选中」的那个 handler 看到的路径。任务书里「挂在 r.Use」的写法在 gin 上
// 达不到「新前缀能路由到真实 handler」的效果，所以这里把重写放到 gin 外层：
// 在最前面读一次当前路径、改写 r.URL.Path，再交给 gin 按原路由表（/admin-api/*）匹配。
//
// 三件事都在进入 gin 之前完成，保证「per-request 读 GetAdminPath()」——保存路径后
// 下一个请求立刻生效，不需要重建路由树（gin 也不允许请求期加路由）：
//   - /<custom>-api/* → /admin-api/*（交给 gin 正常匹配，20 多个子系统不动）；
//   - 旧 /admin-api/*（当前前缀不是 admin 时）→ 直接 404，不碰真实 handler；
//   - 其余路径原样透传（页面路径由 NoRoute + IsFrontendPath 处理）。

import (
	"net/http"
	"strings"
)

// AdminPathHTTPMiddleware 包住整个 gin 引擎，按当前管理端路径重写 / 拦截 API 请求。
//
// json404 由调用方提供（cmd/server 的 writeAPI404 同款 JSON 口径），做成回调是为了
// 避免 httpx → cmd/server 的反向依赖；传 nil 时退回内置的最小编码。
func AdminPathHTTPMiddleware(next http.Handler, json404 func(w http.ResponseWriter)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		custom := GetAdminPath()

		// 自定义前缀（非默认 admin）下，旧 /admin-api 一律 404。
		// 默认 admin 时旧前缀就是当前前缀，下面的「改写」分支会把它当正常请求处理。
		if custom != DefaultAdminPath && IsLegacyAdminAPIPath(p) {
			// gin 内部的 SecurityHeaders 中间件够不到这里（已经绕过 gin），手动补头。
			SetSecurityHeaders(w.Header())
			writeHTTPJSON404(w, json404)
			return
		}

		// 当前前缀 → 内部重写到注册前缀；bare 前缀（/mypanel-api）也要改写，
		// 让它在 NoRoute 里落到 /admin-api 的 JSON 404 分支。
		if p == AdminAPIPrefix() || strings.HasPrefix(p, AdminAPIPrefixWithSlash()) {
			r.URL.Path = RewriteAdminAPIPath(p)
		}
		next.ServeHTTP(w, r)
	})
}

// writeHTTPJSON404 写 API 口径的 404。优先用调用方给的编码器；为 nil 时退回标准库。
func writeHTTPJSON404(w http.ResponseWriter, json404 func(http.ResponseWriter)) {
	if json404 != nil {
		json404(w)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"code":404,"msg":"接口不存在","data":null}`))
}
