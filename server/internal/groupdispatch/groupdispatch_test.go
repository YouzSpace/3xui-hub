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

func TestNodeAllowed(t *testing.T) {
	cases := []struct {
		name         string
		scope        *Scope
		regionID     *int64
		regionStrict bool
		nodeID       int64
		full         bool
		want         bool
	}{
		{"裸机全量", UnrestrictedScope(), nil, false, 1, false, true},
		{"默认组自动可用", UnrestrictedScope(), int64p(6), false, 1, false, true},
		{"严格组未勾-整台不可见", UnrestrictedScope(), int64p(7), true, 1, false, false},
		{"严格组勾整组-可见", scopeWith([]int64{7}, nil, nil), int64p(7), true, 1, false, true},
		{"严格组勾整台-可见", scopeWith(nil, []int64{1}, nil), int64p(7), true, 1, false, true},
		{"严格组只勾入站-整台不可见", scopeWith(nil, nil, []int64{100}), int64p(7), true, 1, false, false},
		{"显式full兜底-可见", UnrestrictedScope(), int64p(7), true, 1, true, true},
	}
	for _, c := range cases {
		got := c.scope.NodeAllowed(c.regionID, c.regionStrict, c.nodeID, c.full)
		if got != c.want {
			t.Fatalf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestInboundAllowed(t *testing.T) {
	cases := []struct {
		name         string
		scope        *Scope
		nodeRegion   *int64
		nodeStrict   bool
		nodeID       int64
		ibRegion     *int64
		ibStrict     bool
		ibID         int64
		full         bool
		want         bool
	}{
		{"裸机全量", UnrestrictedScope(), nil, false, 1, nil, false, 100, false, true},
		{"默认组可见", UnrestrictedScope(), int64p(6), false, 1, nil, false, 100, false, true},
		{"严格组未勾", UnrestrictedScope(), int64p(7), true, 1, nil, false, 100, false, false},
		{"严格组勾整组", scopeWith([]int64{7}, nil, nil), int64p(7), true, 1, nil, false, 100, false, true},
		{"严格组只勾该入站-放行", scopeWith(nil, nil, []int64{100}), int64p(7), true, 1, nil, false, 100, false, true},
		{"严格组只勾另一入站-不放行", scopeWith(nil, nil, []int64{101}), int64p(7), true, 1, nil, false, 100, false, false},
		// 入站优先：节点是默认组，但入站自己归严格组 B，用户没勾 B → 不放行。
		{"入站组优先-未勾B", UnrestrictedScope(), int64p(6), false, 1, int64p(8), true, 100, false, false},
		// 入站优先：节点严格组 A（未勾），但入站归默认组 C → 放行。
		{"入站归默认组-放行", UnrestrictedScope(), int64p(7), true, 1, int64p(9), false, 100, false, true},
		{"显式full兜底", UnrestrictedScope(), int64p(7), true, 1, nil, false, 100, true, true},
	}
	for _, c := range cases {
		got := c.scope.InboundAllowed(c.nodeRegion, c.nodeStrict, c.nodeID, c.ibRegion, c.ibStrict, c.ibID, c.full)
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
	// 不受限范围：只有 显式full / 裸机 / 默认组 三条，且默认组 id 来自 strictRegions 里 strict=false 的。
	strict := map[int64]bool{6: false, 7: true}
	clause, args := NodeVisibilityFilter(UnrestrictedScope(), strict)
	if !strings.Contains(clause, "n.dispatch_mode = 'full'") || !strings.Contains(clause, "n.region_id IS NULL") {
		t.Fatalf("缺少 full/裸机兜底: %s", clause)
	}
	if !strings.Contains(clause, "n.region_id IN (?)") || len(args) != 1 || args[0].(int64) != 6 {
		t.Fatalf("默认组应只含 6：clause=%s args=%v", clause, args)
	}
	if strings.Contains(clause, "xray_inbounds") {
		t.Fatalf("不受限范围不该出现入站子查询: %s", clause)
	}

	// 勾了整组 7 + 整台 37 + 入站 100/101：应出现三段 IN 与一段 EXISTS。
	s := scopeWith([]int64{7}, []int64{37}, []int64{100, 101})
	clause, _ = NodeVisibilityFilter(s, strict)
	for _, want := range []string{"n.region_id IN (?)", "n.id IN (?)", "EXISTS (SELECT 1 FROM xray_inbounds xi"} {
		if !strings.Contains(clause, want) {
			t.Fatalf("缺少片段 %q: %s", want, clause)
		}
	}
}
