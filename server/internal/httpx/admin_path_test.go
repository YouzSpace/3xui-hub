package httpx

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// withAdminPath 在单个用例内切换全局路径，结束时恢复默认。
// 全局 atomic 是进程级状态，用例必须自己还原，否则会串到其它用例。
func withAdminPath(t *testing.T, p string) {
	t.Helper()
	prev := GetAdminPath()
	SetAdminPath(p)
	t.Cleanup(func() { SetAdminPath(prev) })
}

func TestValidateAdminPath(t *testing.T) {
	valid := []string{
		"admin", // 出厂默认：允许改回它恢复原状
		"mypanel", "panel2", "a1", "my-panel", "abcde", "x1234567890",
		"abcdefghijklmnopqrstuvwxyz12",     // 28
		"abcdefghijklmnopqrstuvwxyz1234",   // 30
		"abcdefghijklmnopqrstuvwxyz123456", // 32
	}
	for _, p := range valid {
		if err := ValidateAdminPath(p); err != nil {
			t.Errorf("ValidateAdminPath(%q) = %v, want nil", p, err)
		}
	}

	invalid := []string{
		"",                                  // 空
		"a",                                 // 太短（<2）
		"abcdefghijklmnopqrstuvwxyz1234567", // 33，超长
		"Admin",                             // 大写
		"a b",                               // 空格
		"-abc",                              // 连字符开头
		"abc_",                              // 下划线
		"abc/def",                           // 斜杠
		"api",                               // 保留字
		"admin-api",                         // 保留字（会派生 /admin-api-api）
		"login",                             // 保留字
		"register",                          // 保留字
		"dashboard",                         // 保留字
		"forgot-password",                   // 保留字
		"node-api",                          // 保留字
		"ws",                                // 保留字
		"assets",                            // 保留字
		"vendor",                            // 保留字
		"images",                            // 保留字
		"tutorials",                         // 保留字
		"static",                            // 保留字
		"abc!",                              // 非法字符
		"abc.def",                           // 点号
	}
	for _, p := range invalid {
		if err := ValidateAdminPath(p); err == nil {
			t.Errorf("ValidateAdminPath(%q) = nil, want error", p)
		}
	}
}

func TestGetSetAdminPath(t *testing.T) {
	withAdminPath(t, "admin")
	if got := GetAdminPath(); got != "admin" {
		t.Fatalf("默认 GetAdminPath() = %q, want admin", got)
	}
	if got := AdminAPIPrefix(); got != "/admin-api" {
		t.Fatalf("默认 AdminAPIPrefix() = %q, want /admin-api", got)
	}

	SetAdminPath("mypanel")
	if got := GetAdminPath(); got != "mypanel" {
		t.Fatalf("GetAdminPath() = %q, want mypanel", got)
	}
	if got := AdminAPIPrefix(); got != "/mypanel-api" {
		t.Fatalf("AdminAPIPrefix() = %q, want /mypanel-api", got)
	}

	// 非法值被忽略，保持当前值。
	SetAdminPath("Admin")
	if got := GetAdminPath(); got != "mypanel" {
		t.Fatalf("非法 SetAdminPath 后的 GetAdminPath() = %q, want mypanel（非法值应被忽略）", got)
	}
}

func TestNormalizeAdminPath(t *testing.T) {
	cases := map[string]string{
		"":          "admin",
		"  ":        "admin",
		"mypanel":   "mypanel",
		" MyPanel ": "mypanel", // 去空白 + 转小写后合法
		"Admin":     "admin",   // 转小写后是保留字? "admin" 是合法默认值
		"a b":       "admin",   // 非法 → 默认
		"bad!":      "admin",
		"login":     "admin", // 保留字 → 默认
		"mypanel-2": "mypanel-2",
	}
	for in, want := range cases {
		if got := NormalizeAdminPath(in); got != want {
			t.Errorf("NormalizeAdminPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAdminAPIPathMatchAndRewrite(t *testing.T) {
	withAdminPath(t, "mypanel")

	yes := []string{"/mypanel-api", "/mypanel-api/", "/mypanel-api/users", "/mypanel-api/users/1"}
	for _, p := range yes {
		if !AdminAPIPathMatch(p) {
			t.Errorf("AdminAPIPathMatch(%q) = false, want true", p)
		}
	}
	no := []string{"/admin-api", "/admin-api/users", "/mypanel-api2", "/mypanel", "/mypanel-apix/users"}
	for _, p := range no {
		if AdminAPIPathMatch(p) {
			t.Errorf("AdminAPIPathMatch(%q) = true, want false", p)
		}
	}

	rewrite := map[string]string{
		"/mypanel-api":             "/admin-api",
		"/mypanel-api/":            "/admin-api/",
		"/mypanel-api/users":       "/admin-api/users",
		"/mypanel-api/users/1?q=x": "/admin-api/users/1?q=x",
	}
	for in, want := range rewrite {
		if got := RewriteAdminAPIPath(in); got != want {
			t.Errorf("RewriteAdminAPIPath(%q) = %q, want %q", in, got, want)
		}
	}

	// 默认 admin 时改写是恒等。
	withAdminPath(t, "admin")
	if got := RewriteAdminAPIPath("/admin-api/users"); got != "/admin-api/users" {
		t.Errorf("默认路径下 RewriteAdminAPIPath = %q", got)
	}
}

func TestIsLegacyAdminAPIPath(t *testing.T) {
	yes := []string{"/admin-api", "/admin-api/", "/admin-api/users"}
	for _, p := range yes {
		if !IsLegacyAdminAPIPath(p) {
			t.Errorf("IsLegacyAdminAPIPath(%q) = false, want true", p)
		}
	}
	no := []string{"/admin-api2", "/admin", "/mypanel-api"}
	for _, p := range no {
		if IsLegacyAdminAPIPath(p) {
			t.Errorf("IsLegacyAdminAPIPath(%q) = true, want false", p)
		}
	}
}

func TestIsFrontendPath_DynamicAdmin(t *testing.T) {
	// 默认 admin：/admin/* 是前端路由（与改造前一致）。
	withAdminPath(t, "admin")
	for _, p := range []string{"/admin", "/admin/users", "/admin/login"} {
		if !IsFrontendPath(p) {
			t.Errorf("默认路径下 IsFrontendPath(%q) = false, want true", p)
		}
	}

	// 改成 mypanel：新前缀命中，旧 admin 不命中。
	withAdminPath(t, "mypanel")
	for _, p := range []string{"/mypanel", "/mypanel/users", "/mypanel/login"} {
		if !IsFrontendPath(p) {
			t.Errorf("路径 mypanel 下 IsFrontendPath(%q) = false, want true", p)
		}
	}
	for _, p := range []string{"/admin", "/admin/users", "/admin/login"} {
		if IsFrontendPath(p) {
			t.Errorf("路径 mypanel 下 IsFrontendPath(%q) = true, want false（旧 admin 应 404）", p)
		}
	}
	// 用户端路由不受影响。
	for _, p := range []string{"/login", "/dashboard", "/dashboard/shop"} {
		if !IsFrontendPath(p) {
			t.Errorf("路径 mypanel 下 IsFrontendPath(%q) = false, want true（用户端不应受影响）", p)
		}
	}
}

// fakeGinNext 记录是否被调用，用来验证 http 层中间件是否放行。
func TestAdminPathHTTPMiddleware(t *testing.T) {
	var got404 bool
	json404 := func(w http.ResponseWriter) {
		got404 = true
		w.WriteHeader(http.StatusNotFound)
	}
	var reachedPath string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reachedPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	})
	h := AdminPathHTTPMiddleware(inner, json404)

	// 自定义前缀：新前缀被改写并放行到内层。
	withAdminPath(t, "mypanel")
	reachedPath = ""
	got404 = false
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mypanel-api/users", nil))
	if got404 {
		t.Fatalf("/mypanel-api/users 不应 404")
	}
	if reachedPath != "/admin-api/users" {
		t.Fatalf("新前缀改写后内层路径 = %q, want /admin-api/users", reachedPath)
	}

	// 旧前缀：被拦截为 404，且不进内层。
	reachedPath = ""
	got404 = false
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin-api/users", nil))
	if !got404 || rec.Code != http.StatusNotFound {
		t.Fatalf("旧前缀 /admin-api/users 应 404，got404=%v code=%d", got404, rec.Code)
	}
	if reachedPath != "" {
		t.Fatalf("旧前缀不应进入内层 handler，reachedPath=%q", reachedPath)
	}
	// 旧前缀的 404 也带安全头。
	if rec.Header().Get(headerHSTS) == "" {
		t.Errorf("旧前缀 404 响应缺少安全头 HSTS")
	}

	// 页面路径 /mypanel 不归它管：原样透传。
	reachedPath = ""
	got404 = false
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mypanel", nil))
	if got404 || reachedPath != "/mypanel" {
		t.Fatalf("页面路径应原样透传，got404=%v reachedPath=%q", got404, reachedPath)
	}

	// 默认 admin：/admin-api 是正常业务路径，不改写不拦截。
	withAdminPath(t, "admin")
	reachedPath = ""
	got404 = false
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin-api/users", nil))
	if got404 || reachedPath != "/admin-api/users" {
		t.Fatalf("默认路径下 /admin-api/users 应原样放行，got404=%v reachedPath=%q", got404, reachedPath)
	}
}
