package nodeapi

// 节点上报流量的归属过滤：有 user_nodes 绑定的用户只能由绑定节点上报；
// 无绑定的老数据沿用旧行为放行。

import (
	"errors"
	"testing"
)

func TestNodeAllowsUser(t *testing.T) {
	bindings := map[int64]map[int64]bool{
		1: {10: true},
		2: {10: true, 11: true},
	}
	cases := []struct {
		user, node int64
		want       bool
	}{
		{1, 10, true},
		{1, 11, false},
		{2, 10, true},
		{2, 11, true},
		{3, 10, true}, // 无绑定：老数据/管理员建号，沿用旧行为
	}
	for _, tc := range cases {
		if got := nodeAllowsUser(bindings, tc.user, tc.node); got != tc.want {
			t.Fatalf("nodeAllowsUser(user=%d, node=%d) = %v, want %v", tc.user, tc.node, got, tc.want)
		}
	}
}

func TestIsMissingTableErr(t *testing.T) {
	if !isMissingTableErr(errors.New("Error 1146 (42S02): Table 'x.user_nodes' doesn't exist")) {
		t.Fatal("1146 应识别为缺表")
	}
	if isMissingTableErr(errors.New("Error 1045: Access denied")) {
		t.Fatal("权限错误不应被当成缺表")
	}
	if isMissingTableErr(nil) {
		t.Fatal("nil 不应被当成缺表")
	}
}
