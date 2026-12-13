package httpx

// 首次登录强制改密的放行白名单：只允许完成改密流程所需的三类请求，
// 其它管理接口（包括 GET 列表）必须拒绝。

import "testing"

func TestAllowBeforePasswordChange(t *testing.T) {
	cases := []struct {
		method, path string
		want         bool
	}{
		{"GET", "/admin-api/settings", true},
		{"GET", "/admin-api/admin-path", true},
		{"POST", "/admin-api/change-password", true},
		{"POST", "/admin-api/logout", true},
		{"POST", "/admin-api/logout-all", true},
		{"GET", "/admin-api/users", false},
		{"POST", "/admin-api/users", false},
		{"PUT", "/admin-api/users/1", false},
		{"GET", "/admin-api/change-password", false},
		{"POST", "/admin-api/settings", false},
		{"GET", "/admin-api/settings-x", false},
	}
	for _, tc := range cases {
		if got := allowBeforePasswordChange(tc.method, tc.path); got != tc.want {
			t.Fatalf("allowBeforePasswordChange(%s %s) = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}
