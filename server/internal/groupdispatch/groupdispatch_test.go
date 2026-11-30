package groupdispatch

import (
	"strings"
	"testing"
)

func int64p(v int64) *int64 { return &v }

func scopeWith(regionIDs, nodeIDs, inboundIDs []int64) *Scope {
	s := newScope()
	for _, id := range regionIDs {
		s.grant(KindRegion, id)
	}
	for _, id := range nodeIDs {
		s.grant(KindNode, id)
	}
	for _, id := range inboundIDs {
		s.grant(KindInbound, id)
	}
	return s
}

func TestUserSeesNode(t *testing.T) {	cases := []struct {
		name    string
		scope   *Scope
		region  *int64
		strict  bool
		nodeID  int64
		ibIDs   []int64
		full    bool
		bound   bool
		boundGrp bool
		want    bool
	}{
		{"裸机", UnrestrictedScope(), nil, false, 1, []int64{100}, false, false, false, true},
		{"默认组未绑-全组注入", UnrestrictedScope(), int64p(6), false, 1, []int64{100}, false, false, false, true},
		{"默认组本组已绑别的-不注入", UnrestrictedScope(), int64p(6), false, 1, []int64{100}, false, false, true, false},
		{"默认组绑了这台-注入", UnrestrictedScope(), int64p(6), false, 1, []int64{100}, false, true, true, true},
		{"严格组未勾", UnrestrictedScope(), int64p(7), true, 1, []int64{100}, false, false, false, false},
		{"严格组勾整组", scopeWith([]int64{7}, nil, nil), int64p(7), true, 1, []int64{100}, false, false, false, true},
		{"严格组勾整台", scopeWith(nil, []int64{1}, nil), int64p(7), true, 1, []int64{100}, false, false, false, true},
		{"严格组勾本机某入站", scopeWith(nil, nil, []int64{100}), int64p(7), true, 1, []int64{100, 101}, false, false, false, true},
		{"严格组勾的是别的机器入站", scopeWith(nil, nil, []int64{999}), int64p(7), true, 1, []int64{100}, false, false, false, false},
		{"显式full", UnrestrictedScope(), int64p(7), true, 1, []int64{100}, true, false, false, true},
	}
	for _, c := range cases {
		got := UserSeesNode(c.scope, c.region, c.strict, c.nodeID, c.ibIDs, c.full, c.bound, c.boundGrp)
		if got != c.want {
			t.Fatalf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestInboundVisible(t *testing.T) {
	strict := map[int64]bool{6: false, 7: true, 8: true, 9: false}
	cases := []struct {
		name       string
		scope      *Scope
		nodeRegion *int64
		nodeID     int64
		ibRegion   *int64
		ibID       int64
		full       bool
		want       bool
	}{
		{"裸机-可见", UnrestrictedScope(), nil, 1, nil, 100, false, true},
		{"默认组-可见", UnrestrictedScope(), int64p(6), 1, nil, 100, false, true},
		{"严格组未勾-不可见", UnrestrictedScope(), int64p(7), 1, nil, 100, false, false},
		{"严格组勾整组-可见", scopeWith([]int64{7}, nil, nil), int64p(7), 1, nil, 100, false, true},
		{"严格组勾整台-可见", scopeWith(nil, []int64{1}, nil), int64p(7), 1, nil, 100, false, true},
		{"严格组只勾该入站-放行", scopeWith(nil, nil, []int64{100}), int64p(7), 1, nil, 100, false, true},
		{"严格组只勾别的入站-不放行", scopeWith(nil, nil, []int64{101}), int64p(7), 1, nil, 100, false, false},
		// 入站优先：节点在默认组，但入站自己归严格组 8 且用户没勾 8 → 不放行。
		{"入站归严格组8未勾-不放行", UnrestrictedScope(), int64p(6), 1, int64p(8), 100, false, false},
		// 入站优先：节点在严格组 7（未勾），但入站归默认组 9 → 放行。
		{"入站归默认组-放行", UnrestrictedScope(), int64p(7), 1, int64p(9), 100, false, true},
		{"显式full兜底-可见", UnrestrictedScope(), int64p(7), 1, nil, 100, true, true},
	}
	for _, c := range cases {
		got := InboundVisible(c.scope, c.nodeRegion, c.nodeID, c.ibRegion, strict, c.ibID, c.full)
		if got != c.want {
			t.Fatalf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestParseGrants(t *testing.T) {
	cases := []struct {
		in       string
		regions  int
		nodes    int
		inbounds int
		anyGrant bool
	}{
		{"", 0, 0, 0, false},
		{"null", 0, 0, 0, false},
		{`{"regions":[],"nodes":[],"inbounds":[]}`, 0, 0, 0, false},
		{`{"regions":[6],"nodes":[37],"inbounds":[100,101]}`, 1, 1, 2, true},
		{`not-json`, 0, 0, 0, false}, // 脏数据按不受限
	}
	for _, c := range cases {
		s, err := ParseGrants(c.in)
		if err != nil {
			t.Fatalf("ParseGrants(%q) err: %v", c.in, err)
		}
		if len(s.StrictRegions) != c.regions || len(s.StrictNodes) != c.nodes || len(s.StrictInbounds) != c.inbounds || s.AnyGrants != c.anyGrant {
			t.Fatalf("ParseGrants(%q) = regions=%d nodes=%d inbounds=%d any=%v, want %d/%d/%d %v",
				c.in, len(s.StrictRegions), len(s.StrictNodes), len(s.StrictInbounds), s.AnyGrants,
				c.regions, c.nodes, c.inbounds, c.anyGrant)
		}
	}
}

func TestNodeVisibilityFilter(t *testing.T) {
	// 不受限范围：full / 裸机 / 默认组（组内跟随）三条，默认组只含 strict=false 的 6。
	strict := map[int64]bool{6: false, 7: true}
	clause, args := NodeVisibilityFilter(UnrestrictedScope(), strict, 999)
	if !strings.Contains(clause, "n.dispatch_mode = 'full'") || !strings.Contains(clause, "n.region_id IS NULL") {
		t.Fatalf("缺少 full/裸机兜底: %s", clause)
	}
	if !strings.Contains(clause, "n.region_id IN (?)") {
		t.Fatalf("缺少默认组 IN: %s", clause)
	}
	// 默认组子句带「组内跟随」子查询。
	if !strings.Contains(clause, "user_nodes un0") || !strings.Contains(clause, "user_nodes un ") {
		t.Fatalf("默认组缺少组内跟随子查询: %s", clause)
	}
	// 参数：默认组 [6] + userID ×2。
	if len(args) != 3 || args[0].(int64) != 6 || args[1].(int64) != 999 || args[2].(int64) != 999 {
		t.Fatalf("默认组参数不对: %v", args)
	}
	if strings.Contains(clause, "xray_inbounds") {
		t.Fatalf("不受限范围不该出现入站子查询: %s", clause)
	}

	// 勾了整组 7 + 整台 37 + 入站 100/101：应出现对应三段。
	s := scopeWith([]int64{7}, []int64{37}, []int64{100, 101})
	clause, _ = NodeVisibilityFilter(s, strict, 999)
	for _, want := range []string{"n.region_id IN (?)", "n.id IN (?)", "EXISTS (SELECT 1 FROM xray_inbounds xi"} {
		if !strings.Contains(clause, want) {
			t.Fatalf("缺少片段 %q: %s", want, clause)
		}
	}
}
