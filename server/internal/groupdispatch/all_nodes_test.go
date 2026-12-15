package groupdispatch

// 「全节点下发」调试开关（users.dispatch_all）单元测试。
//
// 语义：后台用户编辑里打开「全节点下发」后，该用户无视组级均衡与严格勾选，
// 所有节点 / 所有入站都可见（测试与排障用）。默认关闭时行为不变。
//
// 变异测试靶子：去掉 NodeVisible / InboundVisible / NodeVisibilityFilter 顶部的
// `if ... AllNodes` 分支，下面的断言会红。

import "testing"

func TestAllNodesOverridesEverything(t *testing.T) {
	g := UnrestrictedScope()
	g.AllNodes = true

	// 默认组绑了别的机器、严格组没勾、裸机……全部可见。
	cases := []struct {
		name string
		n    NodeCtx
		bt   bool // 绑到本节点
		big  bool // 在存量名单
	}{
		{"裸机可见", NodeCtx{NodeID: 1}, false, false},
		{"默认组绑了别的也可见", NodeCtx{NodeID: 2, RegionID: int64p(1)}, false, true},
		{"严格组未勾也可见", NodeCtx{NodeID: 3, RegionID: int64p(99), RegionStrict: true}, false, false},
		{"端口全归严格组也可见", NodeCtx{NodeID: 4, RegionID: int64p(5), HasXrayInbounds: true, DefaultInboundCount: 0}, false, false},
	}
	for _, c := range cases {
		if !g.NodeVisible(c.n, c.bt, c.big) {
			t.Fatalf("%s: AllNodes 应为 true", c.name)
		}
	}
}

func TestAllNodesBeatsIsolation(t *testing.T) {
	// 即使套餐是隔离套餐（AnyGrants），AllNodes 仍全开（后台显式调试开关优先）。
	g := scopeWith([]int64{99}, nil, nil)
	g.AllNodes = true
	if !g.NodeVisible(NodeCtx{NodeID: 1}, false, false) {
		t.Fatal("AllNodes 打开时裸机也必须可见（隔离套餐也不例外）")
	}
}

func TestAllNodesVisibilityFilterIsTautology(t *testing.T) {
	g := UnrestrictedScope()
	g.AllNodes = true
	clause, args := NodeVisibilityFilter(g, map[int64]bool{}, 7)
	if clause != "(1 = 1)" {
		t.Fatalf("AllNodes 的可见性谓词应为 (1 = 1)，实际 %q", clause)
	}
	if len(args) != 0 {
		t.Fatalf("AllNodes 的可见性谓词不应带参数，实际 %v", args)
	}
}

func TestAllNodesInboundVisible(t *testing.T) {
	g := UnrestrictedScope()
	g.AllNodes = true
	// 入站归属严格组 99、套餐没勾它 —— AllNodes 下仍可见。
	if !InboundVisible(g, int64p(99), 1, int64p(99), map[int64]bool{99: true}, 500, false, false) {
		t.Fatal("AllNodes 打开时任意入站都应可见")
	}
}
