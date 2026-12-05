// Package web 把前端构建产物（internal/web/dist）当静态站点对外提供。
//
// 两套实现同签名、按构建 tag 二选一：
//   - embed_on.go（-tags=embed，生产）：dist 用 go:embed 编进二进制，单文件部署不依赖磁盘目录
//   - embed_off.go（默认 tag，本地开发）：直接读磁盘 internal/web/dist，vite 重建后刷新即可见
//
// 两边都返回 Handler(fs)，本文件是唯一的服务逻辑：命中文件发文件，其余非 API 路径回
// index.html，交给 Vue Router 做 SPA fallback。
package web

import (
	"bytes"
	"html"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"

	"controlhub-server/internal/httpx"
)

// apiPrefixes 是后端专属路径前缀：这些路径不参与 SPA fallback，由调用方按 API 口径回 404。
// 前端路由里不会出现以它们开头的地址（/api、/admin-api 是接口，/node-* 是节点安装脚本与资产）。
var apiPrefixes = []string{"/api/", "/admin-api/", "/node-"}

// IsAPIPath 报告 p 是否属于后端路径（接口 / 节点资产），这类路径不该回 index.html。
func IsAPIPath(p string) bool {
	for _, prefix := range apiPrefixes {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	// 裸前缀没有结尾斜杠，上面的 HasPrefix 匹配不到，单独判一下。
	return p == "/api" || p == "/admin-api"
}

// Handler 用指定文件系统构造前端服务，返回 nil 表示「这里没有前端」。
//
// 返回 nil 的两种情况，调用方应当退回 API 口径 404 而不是 5xx：
//   - fsys 为 nil
//   - 根下没有 index.html（仓库里只有 dist/.gitkeep 占位，前端还没构建）
func Handler(fsys fs.FS) http.Handler {
	if fsys == nil {
		return nil
	}
	index, err := fs.ReadFile(fsys, "index.html")
	if err != nil {
		return nil
	}

	files := http.FileServer(http.FS(fsys))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Clean 去掉 ../ 之类的穿越段；fs.FS 本身也拒绝越界路径，这里只是提前归一化。
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name != "" && isFile(fsys, name) {
			// vite 产出的 assets 文件名带内容哈希，可以放心长期缓存；
			// index.html 与业务路由走下面的 no-cache，保证升级后立刻拿到新引用。
			if strings.HasPrefix(name, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			files.ServeHTTP(w, r)
			return
		}

		// assets 下的缺失文件必须 404：升级后浏览器若还拿着旧 index.html，
		// 老哈希的 js/css 会请求到这里，回 index.html 只会变成莫名其妙的 JS 语法错误。
		if strings.HasPrefix(name, "assets/") {
			http.NotFound(w, r)
			return
		}

		// 每次都从 fsys 重读 index.html：本地开发时 vite 重建会改掉 asset 哈希，
		// 缓存启动时那份就会让新 index 引用到已不存在的旧文件（表现为整站白屏）。
		// 读失败（dist 正在重建/被清空）时退回启动时读到的那份，至少不是 500。
		body := index
		if fresh, err := fs.ReadFile(fsys, "index.html"); err == nil {
			body = fresh
		}
		serveIndex(w, r, body)
	})
}

// isFile 判断 fsys 里是否存在 name 且不是目录（目录走 index.html，不走文件服务）。
func isFile(fsys fs.FS, name string) bool {
	info, err := fs.Stat(fsys, name)
	return err == nil && !info.IsDir()
}

// SiteMeta 是服务端注入 index.html <head> 的站点元信息。
//
// 三个字段来自后台「站点设置」，由调用方（main）通过 SetSiteMetaProvider 接入。
// 为空时保留 index.html 里的静态默认值 —— 静态那套是给「配置还没填」和
// 「DB 不可用」兜底的，两者不会互相打架。
type SiteMeta struct {
	Title       string
	Description string
	Keywords    string
}

// siteMetaProvider 由 SetSiteMetaProvider 注入；nil 表示不接管（用静态默认值）。
var siteMetaProvider func() SiteMeta

// SetSiteMetaProvider 注入站点元信息来源（生产环境接 site_configs 表）。
//
// 之所以在服务端做而不是等前端 JS 拿 /api/site-config 再改 document.title：
// 那样首帧一定是 index.html 里的静态标题，等请求回来才换成后台标题，用户会看到
// 标题闪一下；爬虫更糟，多数不执行 JS，只认服务端返回的 HTML。在这里直接替换，
// 用户和爬虫看到的是同一份。
func SetSiteMetaProvider(fn func() SiteMeta) { siteMetaProvider = fn }

// applySiteMeta 用后台配置替换 index.html 的 title 与三个 meta。
// 任一字段为空就跳过对应替换，避免把静态默认值清掉。
func applySiteMeta(index []byte, meta SiteMeta) []byte {
	if meta.Title == "" && meta.Description == "" && meta.Keywords == "" {
		return index
	}
	s := string(index)
	if meta.Title != "" {
		s = replaceInner(s, "<title>", "</title>", html.EscapeString(meta.Title))
		s = replaceMetaContent(s, "property", "og:title", meta.Title)
	}
	if meta.Description != "" {
		s = replaceMetaContent(s, "name", "description", meta.Description)
		s = replaceMetaContent(s, "property", "og:description", meta.Description)
	}
	if meta.Keywords != "" {
		// 静态 index.html 里刻意不写 keywords（避免编造用户没配置的关键词），
		// 所以这里要区分「有标签就替换」和「没标签就插入」。
		if strings.Contains(s, `name="keywords"`) {
			s = replaceMetaContent(s, "name", "keywords", meta.Keywords)
		} else {
			s = insertHeadSnippet(s, `<meta name="keywords" content="`+html.EscapeString(meta.Keywords)+`" />`)
		}
	}
	return []byte(s)
}

// insertHeadSnippet 在 </head> 前插入一段 HTML；找不到 </head> 时原样返回。
func insertHeadSnippet(s, snippet string) string {
	const marker = "</head>"
	i := strings.Index(s, marker)
	if i < 0 {
		return s
	}
	return s[:i] + snippet + s[i:]
}

// replaceInner 把 open...close 之间的内容换成 value（value 需已转义）。
// 找不到标签就原样返回：自定义构建的 index.html 可能没有这些标签，不能因此报错。
func replaceInner(s, open, close, value string) string {
	i := strings.Index(s, open)
	if i < 0 {
		return s
	}
	start := i + len(open)
	j := strings.Index(s[start:], close)
	if j < 0 {
		return s
	}
	return s[:start] + value + s[start+j:]
}

// replaceMetaContent 改 <meta {attr}="{key}" content="..."> 的 content 值。
// 只认「属性在前、content 在后」这一种写法 —— index.html 由本仓库维护，格式固定；
// 顺序不匹配就跳过（等价于用静态默认值），不会把页面改坏。
func replaceMetaContent(s, attr, key, value string) string {
	prefix := `<meta ` + attr + `="` + key + `" content="`
	i := strings.Index(s, prefix)
	if i < 0 {
		return s
	}
	start := i + len(prefix)
	j := strings.Index(s[start:], `"`)
	if j < 0 {
		return s
	}
	return s[:start] + html.EscapeString(value) + s[start+j:]
}

// serveIndex 输出 index.html。ServeContent 顺带处理 HEAD / Range / 条件请求；
// 零值 modtime 表示不生成 Last-Modified，配合 Cache-Control: no-cache 每次都会重新校验。
//
// 管理端路径注入（安全改造 · 任务 C）：在 </head> 前插入
// <script>window.__ADMIN_PATH__="<当前路径>";</script>，前端据此拼后台页面与接口前缀。
// 每次请求现算（不缓存 HTML）：保存新路径后刷新页面就拿到新值。
// CSP 目前是 Report-Only，内联脚本不会被拦；将来若收紧为强制 CSP，需给这段脚本发 nonce。
func serveIndex(w http.ResponseWriter, r *http.Request, index []byte) {
	body := index
	// 站点元信息先替换（title / description / keywords / og），再注入管理端路径。
	// 顺序无所谓 —— 两处插入点不同，但先做 meta 更贴近「原始 HTML 已有 head 结构」的语义。
	if siteMetaProvider != nil {
		body = applySiteMeta(body, siteMetaProvider())
	}
	body = injectAdminPath(body, httpx.GetAdminPath(), r.URL.Path)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(body))
}

// injectAdminPath 只有在**请求路径本身就在后台路径下**时才注入
// window.__ADMIN_PATH__（安全改造 · 任务 C）。
//
// 为什么不无脑注入到每一份 index.html：注入值就是自定义后台路径，只要写进公开页面
// （首页 /、用户端 /login 等），任何人 view-source 或 curl 就能读到，改路径防扫描的
// 意义就没了。首页不需要这个值——首页的「登录」是用户端登录（/login），后台登录是
// 独立的 /{adminPath}/login，由用户直接访问；用户访问后台时路径已在 URL 里，注入
// 只是把它交给前端路由用。
//
// 插在 </head> 之前；找不到 </head>（自定义构建/异常 dist）时原样返回，
// 不能让「注入失败」把整站搞成白屏 —— 前端 adminPath.js 有默认值 admin 兜底。
// 路径本身已过 ValidateAdminPath（小写字母/数字/连字符），不含引号，直接拼进字符串安全。
func injectAdminPath(index []byte, adminPath string, reqPath string) []byte {
	if adminPath == "" {
		return index
	}
	if !isUnderAdminPath(reqPath, adminPath) {
		return index
	}
	const marker = "</head>"
	pos := bytes.Index(index, []byte(marker))
	if pos < 0 {
		return index
	}
	snippet := `<script>window.__ADMIN_PATH__="` + adminPath + `";</script>`
	out := make([]byte, 0, len(index)+len(snippet))
	out = append(out, index[:pos]...)
	out = append(out, []byte(snippet)...)
	out = append(out, index[pos:]...)
	return out
}

// isUnderAdminPath 报告 reqPath 是否落在 /{adminPath} 之下（含自身）。
// 比较带边界，避免 adminPath=panel 时把 /panelx 误判成后台路径。
func isUnderAdminPath(reqPath, adminPath string) bool {
	if reqPath == "/"+adminPath {
		return true
	}
	return strings.HasPrefix(reqPath, "/"+adminPath+"/")
}
