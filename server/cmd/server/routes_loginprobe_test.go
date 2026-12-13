package main

import (
	"testing"

	"controlhub-server/internal/httpx"
)

// TestIsFakeAdminLoginProbe 锁定反枚举判据：随机前缀要被假响应接管，
// 任何真实/废弃管理端路径都必须放回原来的 404 口径。
func TestIsFakeAdminLoginProbe(t *testing.T) {
	cases := []struct {
		name string
		path string
		want bool
	}{
		{"随机前缀", "/randompref-api/login", true},
		{"短随机前缀", "/zz-api/login", true},
		{"真实前缀（默认 admin）", "/admin-api/login", false},
		{"legacy 旧前缀", "/admin-api/login", false},
		{"login-config 不是 login", "/randompref-api/login-config", false},
		{"非 login 路径", "/randompref-api/users", false},
		{"用户端 /api/login", "/api/login", false},
		{"根路径", "/", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isFakeAdminLoginProbe(tc.path); got != tc.want {
				t.Fatalf("isFakeAdminLoginProbe(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}

// TestIsFakeAdminLoginProbeCustomAdminPath 验证「当前真实前缀」排除不是靠 legacy 判据
// 顺带生效的：切成自定义前缀后，该前缀仍必须返回 false（AdminAPIPathMatch 生效）。
func TestIsFakeAdminLoginProbeCustomAdminPath(t *testing.T) {
	prev := httpx.GetAdminPath()
	httpx.SetAdminPath("mypanel")
	t.Cleanup(func() { httpx.SetAdminPath(prev) })

	if isFakeAdminLoginProbe("/mypanel-api/login") {
		t.Fatal("当前真实前缀不应被当作假登录探测")
	}
	if !isFakeAdminLoginProbe("/randompref-api/login") {
		t.Fatal("随机前缀应被当作假登录探测")
	}
	// 旧 /admin-api 前缀在自定义配置下依然是 legacy，必须排除。
	if isFakeAdminLoginProbe("/admin-api/login") {
		t.Fatal("legacy /admin-api 前缀不应被当作假登录探测")
	}
}
