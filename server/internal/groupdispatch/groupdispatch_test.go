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

// ───────────────────── 2.1 隔离只发隔离 ─────────────────────
//
// 变异测试靶子：把 NodeVisible 里 `if g.AnyGrants` 那段去掉（退回「叠加」语义），
// 下面「裸机 / full / 默认组一律不可见」三条会红。
func TestAnyGrantsIsolatesEverythingElse(t *testing.T) {
	g := scopeWith([]int64{99}, nil, nil) // 只勾严格组 99

	cases := []struct {
		name string
		n    NodeCtx
		want bool
	}{
		{"裸机不可见", NodeCtx{NodeID: 1}, false},
		{"显式 full 不可见", NodeCtx{NodeID: 2, ExplicitFull: true}, false},
		{"默认组不可见", NodeCtx{NodeID: 3, RegionID: int64p(1)}, false},
		{"严格组 99 可见", NodeCtx{NodeID: 4, RegionID: int64p(99), RegionStrict: true}, true},
		{"严格组 98 不可见", NodeCtx{NodeID: 5, RegionID: int64p(98), RegionStrict: true}, false},
	}
	for _, c := range cases {
		if got := g.NodeVisible(c.n, false, false); got != c.want {
			t.Fatalf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

// 套餐不勾任何严格勾选 → 裸机 + full + 默认组可见（回归，不能被 2.1 误伤）。
func TestNoGrantsKeepsBareAndDefault(t *testing.T) {
	g := UnrestrictedScope()
	cases := []struct {
		name   string
		n      NodeCtx
		bt     bool
		legacy bool
		want   bool
	}{
		{"裸机可见", NodeCtx{NodeID: 1}, false, false, true},
		{"显式 full 可见", NodeCtx{NodeID: 2, ExplicitFull: true}, false, false, true},
		{"默认组无绑定→默认不下发", NodeCtx{NodeID: 3, RegionID: int64p(1)}, false, false, false},
		{"默认组绑了别的→不可见", NodeCtx{NodeID: 4, RegionID: int64p(1)}, false, false, false},
		{"默认组绑了这台→可见", NodeCtx{NodeID: 5, RegionID: int64p(1)}, true, false, true},
		{"默认组存量名单→可见", NodeCtx{NodeID: 6, RegionID: int64p(1)}, false, true, true},
		{"严格组未勾→不可见", NodeCtx{NodeID: 7, RegionID: int64p(99), RegionStrict: true}, false, false, false},
	}
	for _, c := range cases {
		if got := g.NodeVisible(c.n, c.bt, c.legacy); got != c.want {
			t.Fatalf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

// 产品硬口径（2026-12-13 最终确认）：均衡组默认不下发，只发绑定用户或存量名单。
//
// 新节点直接建在均衡组 → 绑定和存量都为空 → 0 人可见；新用户建号/换套餐绑定后可见。
func TestDefaultGroupOnlyBoundOrLegacyVisible(t *testing.T) {
	g := UnrestrictedScope()
	nodeA := NodeCtx{NodeID: 1, RegionID: int64p(6)}
	nodeB := NodeCtx{NodeID: 2, RegionID: int64p(6)}

	// 未绑定、不在存量名单：默认不下发。
	for _, n := range []NodeCtx{nodeA, nodeB} {
		if g.NodeVisible(n, false, false) {
			t.Fatalf("未绑定且无存量的用户不应看到默认组节点，node=%d", n.NodeID)
		}
	}
	// 绑定到 nodeA：只看 nodeA，同组其它机器不给。
	if !g.NodeVisible(nodeA, true, false) {
		t.Fatal("已绑定用户应看到自己绑定的节点")
	}
	if g.NodeVisible(nodeB, false, false) {
		t.Fatal("未绑定用户不应看到同组其它节点")
	}
	// 存量名单里的用户：即使 user_nodes=0 也必须继续可见。
	if !g.NodeVisible(nodeA, false, true) {
		t.Fatal("存量名单里的老用户应继续看到该节点")
	}
}

// 「本地节点」开关只砍公共线路，**不砍严格组**（业务口径）。
func TestIncludeLocalDoesNotCoverStrictGroups(t *testing.T) {
	// 普通套餐 + 关掉本地节点 → 裸机 / 默认组 / full 都不发。
	plain := UnrestrictedScope()
	plain.IncludePublic = false
	if plain.NodeVisible(NodeCtx{NodeID: 1}, false, false) {
		t.Fatal("普通套餐关掉本地节点后，裸机不该发")
	}
	if plain.NodeVisible(NodeCtx{NodeID: 2, RegionID: int64p(1)}, false, false) {
		t.Fatal("普通套餐关掉本地节点后，默认组不该发")
	}

	// 隔离套餐 + 关掉本地节点 + 勾了严格组 99 → 严格组照样发。
	iso := scopeWith([]int64{99}, nil, nil)
	iso.IncludePublic = false
	if !iso.NodeVisible(NodeCtx{NodeID: 3, RegionID: int64p(99), RegionStrict: true}, false, false) {
		t.Fatal("严格组不该被「本地节点」开关砍掉")
	}
	// 但公共线路仍然不发。
	if iso.NodeVisible(NodeCtx{NodeID: 4}, false, false) {
		t.Fatal("隔离套餐的裸机不该发")
	}
}

// ───────────────────── 2.2 严格组入站不被默认组绑定挡住 ─────────────────────
//
// 场景：用户在默认组 1 里早有绑定（所以「这台不是他那一台」），但节点上有条入站
// 归到「他勾了的严格组 99」→ 节点必须放行，否则那个入口永远看不到。
func TestStrictInboundRescuesNodeFromDefaultGroupBinding(t *testing.T) {
	g := scopeWith([]int64{99}, nil, nil)
	n := NodeCtx{
		NodeID:               10,
		RegionID:             int64p(1), // 归默认组 1
		RegionStrict:         false,
		InboundIDs:           []int64{100, 101},
		StrictInboundRegions: []int64{99}, // 其中一条入站归严格组 99
	}

	// 该用户在默认组 1 里有别的绑定 → 组内跟随本来会把节点判成不可见。
	if !g.NodeVisible(n, false, true) {
		t.Fatal("节点上有勾选严格组的入站时应放行（2.2）")
	}
	// 对照：入站归的是「没勾的」严格组 98 → 不放行。
	n.StrictInboundRegions = []int64{98}
	if g.NodeVisible(n, false, true) {
		t.Fatal("入站归的是未勾选的严格组，不该放行")
	}
}

// 逐入站过滤：同一台机器上，只有「有效归属命中勾选」的入站可见。
func TestInboundVisible(t *testing.T) {
	strict := map[int64]bool{1: false, 99: true, 98: true}
	g := scopeWith([]int64{99}, nil, []int64{700})

	cases := []struct {
		name    string
		scope   *Scope
		nodeReg *int64
		ibReg   *int64
		ibID    int64
		full    bool
		want    bool
	}{
		// AnyGrants 路径：只放行勾选内容
		{"勾了严格组99→该组入站可见", g, int64p(99), nil, 100, false, true},
		{"勾了严格组99→别的严格组入站不可见", g, int64p(98), nil, 100, false, false},
		{"勾了严格组99→裸机入站不可见", g, nil, nil, 100, false, false},
		{"勾了严格组99→默认组入站不可见", g, int64p(1), nil, 100, false, false},
		{"勾了单入站700→它可见", g, int64p(98), nil, 700, false, true},
		{"入站归属优先于节点", g, int64p(99), int64p(98), 100, false, false},

		// 无勾选路径
		{"无勾选→裸机入站可见", UnrestrictedScope(), nil, nil, 100, false, true},
		{"无勾选→默认组入站可见", UnrestrictedScope(), int64p(1), nil, 100, false, true},
		{"无勾选→严格组入站不可见", UnrestrictedScope(), int64p(99), nil, 100, false, false},
		{"无勾选→full 入站可见", UnrestrictedScope(), int64p(99), nil, 100, true, true},
	}
	for _, c := range cases {
		if got := InboundVisible(c.scope, c.nodeReg, 10, c.ibReg, strict, c.ibID, c.full); got != c.want {
			t.Fatalf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

// ───────────────────── SQL 谓词 ─────────────────────

func TestNodeVisibilityFilter(t *testing.T) {
	strict := map[int64]bool{1: false, 99: true}

	// 有严格勾选：谓词里**不能**出现 full / 裸机 / 默认组（2.1 的变异靶子）。
	g := scopeWith([]int64{99}, nil, nil)
	clause, args := NodeVisibilityFilter(g, strict, 7)
	if strings.Contains(clause, "'full'") || strings.Contains(clause, "IS NULL") {
		t.Fatalf("有严格勾选时不该再有 full/裸机兜底: %s", clause)
	}
	if strings.Contains(clause, "user_nodes") {
		t.Fatalf("有严格勾选时不该再按绑定过滤: %s", clause)
	}
	if !strings.Contains(clause, "n.region_id IN (?)") {
		t.Fatalf("缺少「勾整组」子句: %s", clause)
	}
	// 2.2：还应有「该机器上挂着被勾严格组的入站」子句
	if !strings.Contains(clause, "xray_inbounds xi") {
		t.Fatalf("缺少 2.2 的入站子句: %s", clause)
	}
	if len(args) != 2 { // 两处 IN 各一份参数
		t.Fatalf("参数数量应为 2，实际 %v", args)
	}

	// 无勾选：裸机 + full + 默认组只发绑定用户 / 存量名单。
	clause, args = NodeVisibilityFilter(UnrestrictedScope(), strict, 7)
	if !strings.Contains(clause, "n.dispatch_mode = 'full'") || !strings.Contains(clause, "n.region_id IS NULL") {
		t.Fatalf("无勾选时应有 full/裸机兜底: %s", clause)
	}
	if strings.Contains(clause, "user_nodes un0") {
		t.Fatalf("默认组不应再有「本组没绑过→全组可见」的兜底: %s", clause)
	}
	if !strings.Contains(clause, "user_nodes un WHERE un.user_id = ? AND un.node_id = n.id") {
		t.Fatalf("默认组应只发已绑定本机的用户: %s", clause)
	}
	if !strings.Contains(clause, "node_group_legacy") {
		t.Fatalf("默认组应包含存量名单判定: %s", clause)
	}
	if len(args) != 3 { // 默认组 id + userID ×2（绑定 / 存量各一份）
		t.Fatalf("参数数量应为 3，实际 %v", args)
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
		if len(s.StrictRegions) != c.regions || len(s.StrictNodes) != c.nodes ||
			len(s.StrictInbounds) != c.inbounds || s.AnyGrants != c.anyGrant {
			t.Fatalf("ParseGrants(%q) = regions=%d nodes=%d inbounds=%d any=%v",
				c.in, len(s.StrictRegions), len(s.StrictNodes), len(s.StrictInbounds), s.AnyGrants)
		}
	}
}

// ───────────────────── 端口全归严格组 → 不参与默认组 ─────────────────────
//
// 业务规则：机器上的端口一旦归进严格组，就一律按严格组处理 —— 不参与均衡（不写绑定）、
// 不参与默认用户注册（不注入默认组用户）。若一台机器的端口**全部**被严格组占走，
// 它对默认组用户没有任何可用入口，必须从默认路径摘掉。
func TestStrictOnlyPortsRemoveNodeFromDefaultPath(t *testing.T) {
	plain := UnrestrictedScope() // 普通套餐（无严格勾选）

	// 全部端口归严格组 → 默认组用户看不到（裸机也一样）。
	allStrict := NodeCtx{
		NodeID:               1,
		InboundIDs:           []int64{10, 11},
		StrictInboundRegions: []int64{99},
		HasXrayInbounds:      true,
		DefaultInboundCount:  0,
	}
	if plain.NodeVisible(allStrict, false, false) {
		t.Fatal("端口全部归严格组的机器，不应再出现在默认组路径里")
	}

	// 还留着一个跟随节点的端口 → 仍服务默认组用户。
	mixed := allStrict
	mixed.DefaultInboundCount = 1
	if !plain.NodeVisible(mixed, false, false) {
		t.Fatal("还有普通端口时，机器应继续服务默认组用户")
	}

	// 机器上压根没有 xray 入站（3x-ui 节点 / 刚建还没配）→ 保持老行为，不排除。
	noXray := NodeCtx{NodeID: 2, HasXrayInbounds: false}
	if !plain.NodeVisible(noXray, false, false) {
		t.Fatal("没有 xray 入站的机器不应被排除（3x-ui 节点靠远端入站）")
	}

	// 隔离套餐勾了这个严格组 → 仍然看得到（严格组路径）。
	iso := scopeWith([]int64{99}, nil, nil)
	if !iso.NodeVisible(allStrict, false, false) {
		t.Fatal("勾了该严格组的隔离套餐应能看到这台机器")
	}
}
