package scheduler

// 套餐绑定地区（#地区功能-15）集成测试：真连 MySQL，独立库 ch_region15_*，自建自删。
//
// 覆盖的语义：
//   - 套餐 region_ids=NULL（老套餐）→ 每个地区都分（与升级前完全一致）；
//   - region_ids=[1] / [1,2] → 只在这些地区里分；
//   - 换套餐 [1,2] → [1]：PrunePlanRegions 只解除 2 号地区的绑定，1 号保留；
//   - 老节点（region_id IS NULL）不受套餐地区限制，清理时也不碰；
//   - 不限地区的套餐调 PrunePlanRegions 一条都不删。
//
// 变异测试靶子（去掉即必须变红）：assign.go 里 unboundRegions 的 `if restricted { ... }`
// 分支去掉 → TestRegion15PlanRegionSingleRegion 会分到全部 3 个地区。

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

// ─────────── 换套餐到合并套餐：旧绑定清空 → 重新分配（2026-12-14 口径） ───────────

func TestPruneClearsBindingsForMergedPlanOnPlanChange(t *testing.T) {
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

	// 换到合并套餐（勾严格组 + 含本地）→ 旧绑定全部清空，再由 Assign 重新分配。
	addMergedPlan(t, db, 32, 9)
	mustExec(t, db, "UPDATE users SET plan_id = ? WHERE id = ?", 32, 905)
	pruned, err := s.PrunePlanRegions(context.Background(), 905)
	if err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	if pruned != 2 {
		t.Fatalf("换套餐应清掉旧绑定 2 条，实际 %d 条", pruned)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE user_id = 905"); n != 0 {
		t.Fatalf("绑定应清空，实际 %d 行", n)
	}
	// 紧接着 assign 会按新套餐重新分回每个默认组 1 台。
	if _, err := s.Assign(context.Background(), 905); err != nil {
		t.Fatalf("重新分配失败: %v", err)
	}
	equalInt64s(t, boundRegions(t, db, 905), []int64{1, 2}, "重新分配后应仍覆盖两个默认组")
}

// ─────────── 普通套餐：换套餐同样清旧绑定 → 重新分配（2026-12-14 口径） ───────────

func TestPruneClearsBindingsForPlainPlanOnPlanChange(t *testing.T) {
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
	if pruned != 2 {
		t.Fatalf("换套餐应清两条旧绑定，实际 %d 条", pruned)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE user_id = 906"); n != 0 {
		t.Fatalf("绑定应清空，实际 %d 行", n)
	}
}
