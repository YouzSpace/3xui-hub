package scheduler

// 套餐分组与默认组绑定集成测试：真连 MySQL，独立库 ch_region15_*，自建自删。
//
// 覆盖的语义：
//   - 普通/合并套餐照常给每个默认组分配 1 台；
//   - 纯严格套餐不分配；换到纯严格套餐会清空默认组绑定；
//   - 含本地节点的套餐换套餐保留仍有效的原节点绑定，不因废弃 region_ids 误删；
//   - 严格组、缺节点上的无效绑定会被清理。

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
)

// newPlanRegionScheduler 建一个 ch_region15_* 独立测试库，表结构复用 testSchemaDDL。
func newPlanRegionScheduler(t *testing.T, caseName string) (*Scheduler, *sql.DB) {
	t.Helper()

	schema := fmt.Sprintf("ch_region15_%s_%d", caseName, os.Getpid())
	admin, err := sql.Open("mysql", testDSN())
	if err != nil {
		t.Skipf("打不开 MySQL（%v），跳过套餐地区集成测试", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("连不上 MySQL（%v），跳过套餐地区集成测试", err)
	}
	t.Cleanup(func() { admin.Close() })

	mustExec(t, admin, "DROP DATABASE IF EXISTS `"+schema+"`")
	mustExec(t, admin, "CREATE DATABASE `"+schema+"` DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci")
	t.Cleanup(func() {
		a, err := sql.Open("mysql", testDSN())
		if err != nil {
			return
		}
		defer a.Close()
		a.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
	})

	db, err := sql.Open("mysql", withSchema(testDSN(), schema))
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	for _, stmt := range testSchemaDDL {
		mustExec(t, db, stmt)
	}
	return New(db, &fakeLocker{}), db
}

// addPlan 建一个普通套餐（plan_grants = NULL）：默认组靠分配，严格组不发。
func addPlan(t *testing.T, db *sql.DB, id int64) {
	t.Helper()
	mustExec(t, db, "INSERT INTO plans (id, name, plan_grants) VALUES (?, ?, NULL)",
		id, fmt.Sprintf("plan-%d", id))
}

// addIsolatedPlan 建一个**纯严格**套餐（勾了严格组 + 不含本地节点）：不发公共线路、
// 不参与默认组分配 / 回填。
func addIsolatedPlan(t *testing.T, db *sql.DB, id int64, strictRegionID int64) {
	t.Helper()
	mustExec(t, db, "INSERT INTO plans (id, name, plan_grants, include_local) VALUES (?, ?, ?, 0)",
		id, fmt.Sprintf("plan-%d", id), fmt.Sprintf(`{"regions":[%d]}`, strictRegionID))
}

// addMergedPlan 建一个合并套餐（勾严格组 + 含本地节点）：严格内容 + 公共线路一起下发，
// 默认组照常分配（2026-12-14 附加语义）。
func addMergedPlan(t *testing.T, db *sql.DB, id int64, strictRegionID int64) {
	t.Helper()
	mustExec(t, db, "INSERT INTO plans (id, name, plan_grants, include_local) VALUES (?, ?, ?, 1)",
		id, fmt.Sprintf("plan-%d", id), fmt.Sprintf(`{"regions":[%d]}`, strictRegionID))
}

// addUserWithPlan 建一个用户并挂上套餐；planID=0 表示没有套餐（users.plan_id = NULL）。
func addUserWithPlan(t *testing.T, db *sql.DB, userID uint64, planID int64) {
	t.Helper()
	var raw any
	if planID > 0 {
		raw = planID
	}
	mustExec(t, db, "INSERT INTO users (id, token, uuid, plan_id) VALUES (?, ?, ?, ?)",
		userID, fmt.Sprintf("token-%d", userID), fmt.Sprintf("00000000-0000-0000-0000-%012d", userID), raw)
}

// assignedRegions 把分配结果压成地区 id 序列（顺序即分配顺序）。
func assignedRegions(as []Assignment) []int64 {
	out := make([]int64, 0, len(as))
	for _, a := range as {
		out = append(out, a.RegionID)
	}
	return out
}

// equalInt64s 断言两个 id 序列完全相同。
func equalInt64s(t *testing.T, got, want []int64, label string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s：期望 %v，实际 %v", label, want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s：期望 %v，实际 %v", label, want, got)
		}
	}
}

// boundRegions 返回该用户当前绑定的地区 id 序列（按地区 id 排序；region_id NULL 的绑定不计）。
func boundRegions(t *testing.T, db *sql.DB, userID uint64) []int64 {
	t.Helper()
	rows, err := db.Query(`
		SELECT DISTINCT n.region_id
		FROM user_nodes un
		JOIN nodes n ON n.id = un.node_id
		WHERE un.user_id = ? AND n.region_id IS NOT NULL
		ORDER BY n.region_id`, userID)
	if err != nil {
		t.Fatalf("查询绑定地区失败: %v", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("读取绑定地区失败: %v", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("遍历绑定地区失败: %v", err)
	}
	return out
}

// ─────────── 普通套餐：所有默认组各分一台（组内跟随 = 每人 1 台） ───────────

func TestAssignPlainPlanFillsEveryDefaultGroup(t *testing.T) {
	s, db := newPlanRegionScheduler(t, "plain")

	addRegion(t, db, 1, "香港", 1)
	addRegion(t, db, 2, "日本", 2)
	addRegion(t, db, 3, "美国", 3)
	addNode(t, db, 101, 1, 100, true, "online")
	addNode(t, db, 201, 2, 100, true, "online")
	addNode(t, db, 301, 3, 100, true, "online")
	addPlan(t, db, 11)
	addUserWithPlan(t, db, 900, 11)

	assigned, err := s.Assign(context.Background(), 900)
	if err != nil {
		t.Fatalf("分配失败: %v", err)
	}
	equalInt64s(t, assignedRegions(assigned), []int64{1, 2, 3}, "普通套餐应分到全部默认组")
	equalInt64s(t, boundRegions(t, db, 900), []int64{1, 2, 3}, "绑定地区")
}

// ─────────── 用户没有套餐 → 同样按普通套餐处理 ───────────

func TestAssignUserWithoutPlanFillsEveryDefaultGroup(t *testing.T) {
	s, db := newPlanRegionScheduler(t, "noplan")

	addRegion(t, db, 1, "香港", 1)
	addRegion(t, db, 2, "日本", 2)
	addNode(t, db, 101, 1, 100, true, "online")
	addNode(t, db, 201, 2, 100, true, "online")
	addUserWithPlan(t, db, 901, 0)

	assigned, err := s.Assign(context.Background(), 901)
	if err != nil {
		t.Fatalf("分配失败: %v", err)
	}
	equalInt64s(t, assignedRegions(assigned), []int64{1, 2}, "没套餐的用户应分到全部默认组")
}

// ─────────── 纯严格套餐：一个默认组都不分、不写绑定 ───────────

func TestAssignIsolatedPlanSkipsDefaultGroups(t *testing.T) {
	s, db := newPlanRegionScheduler(t, "isolated")

	addRegion(t, db, 1, "香港", 1)
	addRegion(t, db, 2, "日本", 2)
	addRegion(t, db, 9, "美国静态", 9)
	// 把美国静态设成严格组。
	mustExec(t, db, "UPDATE regions SET strict = 1 WHERE id = 9")
	addNode(t, db, 101, 1, 100, true, "online")
	addNode(t, db, 201, 2, 100, true, "online")
	addIsolatedPlan(t, db, 12, 9)
	addUserWithPlan(t, db, 902, 12)

	assigned, err := s.Assign(context.Background(), 902)
	if err != nil {
		t.Fatalf("分配失败: %v", err)
	}
	if len(assigned) != 0 {
		t.Fatalf("纯严格套餐不该分配任何默认组，实际 %v", assigned)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE user_id = 902"); n != 0 {
		t.Fatalf("纯严格套餐不该写 user_nodes，实际 %d 行", n)
	}
}

// ─────────── 合并套餐（勾严格组 + 含本地）：默认组照常分配 ───────────

func TestAssignMergedPlanFillsDefaultGroups(t *testing.T) {
	s, db := newPlanRegionScheduler(t, "merged")

	addRegion(t, db, 1, "香港", 1)
	addRegion(t, db, 2, "日本", 2)
	addRegion(t, db, 9, "美国静态", 9)
	mustExec(t, db, "UPDATE regions SET strict = 1 WHERE id = 9")
	addNode(t, db, 101, 1, 100, true, "online")
	addNode(t, db, 201, 2, 100, true, "online")
	addMergedPlan(t, db, 13, 9)
	addUserWithPlan(t, db, 903, 13)

	assigned, err := s.Assign(context.Background(), 903)
	if err != nil {
		t.Fatalf("分配失败: %v", err)
	}
	equalInt64s(t, assignedRegions(assigned), []int64{1, 2}, "合并套餐应照常分配全部默认组")
	equalInt64s(t, boundRegions(t, db, 903), []int64{1, 2}, "合并套餐应写绑定")
}

// ─────────── 换套餐到纯严格套餐：旧绑定全部解除（它不占容量） ───────────

func TestPruneClearsBindingsForIsolatedPlan(t *testing.T) {
	s, db := newPlanRegionScheduler(t, "todisolated")

	addRegion(t, db, 1, "香港", 1)
	addRegion(t, db, 2, "日本", 2)
	addRegion(t, db, 9, "美国静态", 9)
	mustExec(t, db, "UPDATE regions SET strict = 1 WHERE id = 9")
	addNode(t, db, 101, 1, 100, true, "online")
	addNode(t, db, 201, 2, 100, true, "online")
	addPlan(t, db, 21)
	addUserWithPlan(t, db, 904, 21)

	if _, err := s.Assign(context.Background(), 904); err != nil {
		t.Fatalf("分配失败: %v", err)
	}
	equalInt64s(t, boundRegions(t, db, 904), []int64{1, 2}, "换套餐前的绑定")

	// 换到纯严格套餐（不含本地）→ 旧绑定全部解除。
	addIsolatedPlan(t, db, 22, 9)
	mustExec(t, db, "UPDATE users SET plan_id = ? WHERE id = ?", 22, 904)
	pruned, err := s.PrunePlanRegions(context.Background(), 904)
	if err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	if pruned != 2 {
		t.Fatalf("纯严格套餐应解除全部 2 条绑定，实际 %d 条", pruned)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE user_id = 904"); n != 0 {
		t.Fatalf("绑定应清空，实际剩 %d 行", n)
	}
	// 再分配也不会补回来（纯严格套餐不分配）。
	assigned, err := s.Assign(context.Background(), 904)
	if err != nil {
		t.Fatalf("再次分配失败: %v", err)
	}
	if len(assigned) != 0 {
		t.Fatalf("纯严格套餐不应再分配，实际 %v", assigned)
	}
}

// ─────────── 换套餐到合并套餐：仍有效的默认组绑定保留，不换机 ───────────

func TestPrunePreservesBindingsForMergedPlanOnPlanChange(t *testing.T) {
	s, db := newPlanRegionScheduler(t, "tomerged")

	addRegion(t, db, 1, "香港", 1)
	addRegion(t, db, 2, "日本", 2)
	addRegion(t, db, 9, "美国静态", 9)
	mustExec(t, db, "UPDATE regions SET strict = 1 WHERE id = 9")
	addNode(t, db, 101, 1, 100, true, "online")
	addNode(t, db, 201, 2, 100, true, "online")
	addPlan(t, db, 31)
	addUserWithPlan(t, db, 905, 31)

	if _, err := s.Assign(context.Background(), 905); err != nil {
		t.Fatalf("分配失败: %v", err)
	}
	equalInt64s(t, boundRegions(t, db, 905), []int64{1, 2}, "换套餐前的绑定")

	// 换到合并套餐（勾严格组 + 含本地）→ 默认组范围不变，绑定原样保留。
	addMergedPlan(t, db, 32, 9)
	mustExec(t, db, "UPDATE users SET plan_id = ? WHERE id = ?", 32, 905)
	pruned, err := s.PrunePlanRegions(context.Background(), 905)
	if err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	if pruned != 0 {
		t.Fatalf("同默认组换套餐不应清绑定，实际清理 %d 条", pruned)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE user_id = 905 AND node_id IN (101, 201)"); n != 2 {
		t.Fatalf("原节点绑定应保留，实际 %d 行", n)
	}
	// 紧接着 assign 不会为已绑定地区重复分配，也不会换到同组其它机器。
	if _, err := s.Assign(context.Background(), 905); err != nil {
		t.Fatalf("再次分配失败: %v", err)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE user_id = 905 AND node_id IN (101, 201)"); n != 2 {
		t.Fatalf("再次分配后仍应保留原节点，实际 %d 行", n)
	}
}

// ─────────── 普通套餐：不限地区且含本地，旧绑定全部保留 ───────────

func TestPrunePreservesBindingsForPlainPlanOnPlanChange(t *testing.T) {
	s, db := newPlanRegionScheduler(t, "plainprune")

	addRegion(t, db, 1, "香港", 1)
	addRegion(t, db, 2, "日本", 2)
	addNode(t, db, 101, 1, 100, true, "online")
	addNode(t, db, 201, 2, 100, true, "online")
	addPlan(t, db, 41)
	addUserWithPlan(t, db, 906, 41)
	mustExec(t, db, "INSERT INTO user_nodes (user_id, node_id) VALUES (?, ?), (?, ?)", 906, 101, 906, 201)

	pruned, err := s.PrunePlanRegions(context.Background(), 906)
	if err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	if pruned != 0 {
		t.Fatalf("普通套餐仍允许原地区，不应清绑定，实际 %d 条", pruned)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE user_id = 906"); n != 2 {
		t.Fatalf("绑定应原样保留，实际 %d 行", n)
	}
}

func TestPruneIgnoresLegacyRegionIDsAndKeepsOriginalNodes(t *testing.T) {
	s, db := newPlanRegionScheduler(t, "keepallowednode")

	addRegion(t, db, 1, "香港", 1)
	addRegion(t, db, 2, "日本", 2)
	addNode(t, db, 101, 1, 100, true, "online")
	addNode(t, db, 102, 1, 100, true, "online")
	addNode(t, db, 201, 2, 100, true, "online")
	addPlan(t, db, 51)
	mustExec(t, db, "UPDATE plans SET region_ids = '[1]' WHERE id = 51")
	addUserWithPlan(t, db, 907, 51)
	mustExec(t, db, "INSERT INTO user_nodes (user_id, node_id) VALUES (907, 102), (907, 201)")
	mustExec(t, db, "INSERT INTO node_group_legacy (node_id, user_id) VALUES (102, 907), (201, 907)")

	pruned, err := s.PrunePlanRegions(context.Background(), 907)
	if err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	if pruned != 0 {
		t.Fatalf("废弃 region_ids 不应误删有效绑定，实际删除 %d 条", pruned)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE user_id = 907 AND node_id = 102"); n != 1 {
		t.Fatalf("原地区 1 的节点 102 必须保留，实际 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM node_group_legacy WHERE user_id = 907 AND node_id = 102"); n != 1 {
		t.Fatalf("允许地区的存量名单应保留，实际 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE user_id = 907 AND node_id = 201"); n != 1 {
		t.Fatalf("原地区 2 的节点 201 必须保留，实际 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM node_group_legacy WHERE user_id = 907 AND node_id = 201"); n != 1 {
		t.Fatalf("原地区 2 的存量名单必须保留，实际 %d", n)
	}

	if _, err := s.Assign(context.Background(), 907); err != nil {
		t.Fatalf("再次分配失败: %v", err)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE user_id = 907 AND node_id = 102"); n != 1 {
		t.Fatalf("再次分配后不能把原节点 102 换成 101，实际 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE user_id = 907"); n != 2 {
		t.Fatalf("最终应保留原来的两条绑定，实际 %d", n)
	}
}

func TestPruneDropsStrictAndMissingNodeBindings(t *testing.T) {
	s, db := newPlanRegionScheduler(t, "dropstrict")

	addRegion(t, db, 1, "香港", 1)
	addRegion(t, db, 9, "美国静态", 9)
	mustExec(t, db, "UPDATE regions SET strict = 1 WHERE id = 9")
	addNode(t, db, 101, 1, 100, true, "online")
	addNode(t, db, 901, 9, 100, true, "online")
	addPlan(t, db, 61)
	addUserWithPlan(t, db, 909, 61)
	mustExec(t, db, "INSERT INTO user_nodes (user_id, node_id) VALUES (909, 101), (909, 901), (909, 999)")
	mustExec(t, db, "INSERT INTO node_group_legacy (node_id, user_id) VALUES (101, 909), (901, 909), (999, 909)")

	pruned, err := s.PrunePlanRegions(context.Background(), 909)
	if err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	if pruned != 2 {
		t.Fatalf("应只删除严格组与缺节点绑定，实际删除 %d 条", pruned)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE user_id = 909 AND node_id = 101"); n != 1 {
		t.Fatalf("默认组节点绑定应保留，实际 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE user_id = 909 AND node_id <> 101"); n != 0 {
		t.Fatalf("严格组与缺节点绑定应清掉，实际剩 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM node_group_legacy WHERE user_id = 909 AND node_id = 101"); n != 1 {
		t.Fatalf("默认组存量名单应保留，实际 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM node_group_legacy WHERE user_id = 909 AND node_id <> 101"); n != 0 {
		t.Fatalf("严格组与缺节点的存量名单应清掉，实际剩 %d", n)
	}
}

func TestPruneClearsBindingsWhenUserHasNoPlan(t *testing.T) {
	s, db := newPlanRegionScheduler(t, "noplanprune")

	addRegion(t, db, 1, "香港", 1)
	addNode(t, db, 101, 1, 100, true, "online")
	addUserWithPlan(t, db, 908, 0)
	mustExec(t, db, "INSERT INTO user_nodes (user_id, node_id) VALUES (908, 101)")
	mustExec(t, db, "INSERT INTO node_group_legacy (node_id, user_id) VALUES (101, 908)")

	pruned, err := s.PrunePlanRegions(context.Background(), 908)
	if err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("无套餐应清掉 1 条绑定，实际 %d 条", pruned)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM node_group_legacy WHERE user_id = 908"); n != 0 {
		t.Fatalf("无套餐应清空存量名单，实际 %d", n)
	}
}

func TestPruneClearsBindingsWhenPlanExcludesLocal(t *testing.T) {
	s, db := newPlanRegionScheduler(t, "nolocalprune")

	addRegion(t, db, 1, "香港", 1)
	addNode(t, db, 101, 1, 100, true, "online")
	addPlan(t, db, 62)
	mustExec(t, db, "UPDATE plans SET include_local = 0 WHERE id = 62")
	addUserWithPlan(t, db, 910, 62)
	mustExec(t, db, "INSERT INTO user_nodes (user_id, node_id) VALUES (910, 101)")
	mustExec(t, db, "INSERT INTO node_group_legacy (node_id, user_id) VALUES (101, 910)")

	pruned, err := s.PrunePlanRegions(context.Background(), 910)
	if err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("不含本地节点应清掉 1 条绑定，实际 %d 条", pruned)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE user_id = 910"); n != 0 {
		t.Fatalf("默认组绑定应清空，实际剩 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM node_group_legacy WHERE user_id = 910"); n != 0 {
		t.Fatalf("存量名单应清空，实际剩 %d", n)
	}
}

func TestBindingPrunePolicyKeepsOnlyEffectiveDefaultBindings(t *testing.T) {
	missingNode := sql.NullInt64{}
	node := sql.NullInt64{Int64: 101, Valid: true}

	cases := []struct {
		name         string
		node         sql.NullInt64
		regionStrict bool
		want         bool
	}{
		{"缺节点", missingNode, false, false},
		{"严格组不靠绑定", node, true, false},
		{"默认组保留", node, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := defaultBindingAllowed(tc.node, tc.regionStrict); got != tc.want {
				t.Fatalf("defaultBindingAllowed=%v，期望 %v", got, tc.want)
			}
		})
	}
}
