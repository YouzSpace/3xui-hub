package scheduler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// Migrate 2500 人 → 分 3 批（1000 / 1000 / 500）迁完：
// 绑定全搬到目标节点、迁移历史按用户留痕、被迁用户的 updated_at 都变了。
func TestMigrateAllUsersInBatches(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addRegion(t, db, 71, "迁移地区", 1)
	addNode(t, db, 701, 71, -1, true, "online")
	addNode(t, db, 702, 71, -1, true, "online")

	const users = 2500
	addUsers(t, db, 1, users, "2020-01-01 00:00:00")
	bindUsers(t, db, 701, 1, users)

	var batches []int
	s.onMigrateBatch = func(moved int) { batches = append(batches, moved) }

	moved, err := s.Migrate(context.Background(), 701, 702, 0)
	if err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	if moved != users {
		t.Fatalf("应迁 %d 人，实际 %d", users, moved)
	}

	// 分批证据：3 批，1000 / 1000 / 500
	want := []int{1000, 1000, 500}
	if len(batches) != len(want) {
		t.Fatalf("应分 %d 批，实际 %d 批：%v", len(want), len(batches), batches)
	}
	for i := range want {
		if batches[i] != want[i] {
			t.Fatalf("第 %d 批应迁 %d 人，实际 %d（全部批次：%v）", i+1, want[i], batches[i], batches)
		}
	}

	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 701"); n != 0 {
		t.Fatalf("源节点应被搬空，实际还剩 %d 条", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 702"); n != users {
		t.Fatalf("目标节点应有 %d 条绑定，实际 %d", users, n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_node_migrations WHERE reason = 'failover' AND from_node_id = 701 AND to_node_id = 702"); n != users {
		t.Fatalf("迁移历史应有 %d 行，实际 %d", users, n)
	}
	// 关键断言：updated_at 必须跟着变，否则节点不会重拉配置
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM users WHERE updated_at > '2021-01-01 00:00:00'"); n != users {
		t.Fatalf("被迁用户的 updated_at 必须全部更新，实际只更新了 %d / %d 个", n, users)
	}
}

// count>0 时只迁这么多个。
func TestMigrateRespectsCount(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addRegion(t, db, 81, "迁移地区", 1)
	addNode(t, db, 801, 81, -1, true, "online")
	addNode(t, db, 802, 81, -1, true, "online")
	addUsers(t, db, 1, 5, "2020-01-01 00:00:00")
	bindUsers(t, db, 801, 1, 5)

	moved, err := s.Migrate(context.Background(), 801, 802, 2)
	if err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	if moved != 2 {
		t.Fatalf("应只迁 2 人，实际 %d", moved)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 801"); n != 3 {
		t.Fatalf("源节点应剩 3 条，实际 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 802"); n != 2 {
		t.Fatalf("目标节点应有 2 条，实际 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_node_migrations WHERE reason = 'failover'"); n != 2 {
		t.Fatalf("迁移历史应有 2 行，实际 %d", n)
	}
}

// 目标容量护栏（真机缺陷 #1）：capacity=3 的节点不能靠迁移被搬成 6/3。
// 已满 → ErrTargetNodeFull 且一行都不写；剩余不足 → 按剩余截断；不限容量照旧。
// 每个子用例自建 Scheduler 与库，互不影响。
func TestMigrateRespectsTargetCapacity(t *testing.T) {
	setup := func(t *testing.T, capacity int64, dstBound int) (*Scheduler, *sql.DB) {
		t.Helper()
		s, db := newTestScheduler(t, nil)
		addRegion(t, db, 95, "容量地区", 1)
		addNode(t, db, 951, 95, -1, true, "online")       // 源：不限容量
		addNode(t, db, 952, 95, capacity, true, "online") // 目标
		addUsers(t, db, 1, 10, "2020-01-01 00:00:00")
		bindUsers(t, db, 951, 1, 10)
		if dstBound > 0 {
			// 目标预占：这些 id 从 901 起，不在源节点上
			addUsers(t, db, 901, dstBound, "2020-01-01 00:00:00")
			bindUsers(t, db, 952, 901, dstBound)
		}
		return s, db
	}

	t.Run("目标已满拒绝且不写库", func(t *testing.T) {
		s, db := setup(t, 3, 3)

		moved, err := s.Migrate(context.Background(), 951, 952, 5)
		if !errors.Is(err, ErrTargetNodeFull) {
			t.Fatalf("目标满容量应返回 ErrTargetNodeFull，实际 err=%v moved=%d", err, moved)
		}
		if moved != 0 {
			t.Fatalf("拒绝时不该搬人，实际 %d", moved)
		}
		if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 952"); n != 3 {
			t.Fatalf("目标节点应保持 3 条，实际 %d", n)
		}
		if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 951"); n != 10 {
			t.Fatalf("源节点应保持 10 条，实际 %d", n)
		}
		if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_node_migrations"); n != 0 {
			t.Fatalf("拒绝时不该写迁移历史，实际 %d 行", n)
		}
	})

	t.Run("剩余容量不足按剩余截断", func(t *testing.T) {
		s, db := setup(t, 3, 2) // 目标 2 条 → 剩余 1

		moved, err := s.Migrate(context.Background(), 951, 952, 5)
		if err != nil {
			t.Fatalf("迁移失败: %v", err)
		}
		if moved != 1 {
			t.Fatalf("剩余 1 个名额时应只迁 1 人，实际 %d", moved)
		}
		if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 952"); n != 3 {
			t.Fatalf("目标节点应正好 3 条（容量上限），实际 %d", n)
		}
		if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_node_migrations"); n != 1 {
			t.Fatalf("迁移历史应有 1 行，实际 %d", n)
		}
	})

	t.Run("count<=0 也受剩余容量约束", func(t *testing.T) {
		s, db := setup(t, 3, 1) // 目标 1 条 → 剩余 2

		moved, err := s.Migrate(context.Background(), 951, 952, 0)
		if err != nil {
			t.Fatalf("迁移失败: %v", err)
		}
		if moved != 2 {
			t.Fatalf("count<=0 时应按剩余 2 个名额截断，实际迁 %d", moved)
		}
		if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 952"); n != 3 {
			t.Fatalf("目标节点应正好 3 条（容量上限），实际 %d", n)
		}
		// 再迁一次：已满，必须拒绝且不动库。
		if _, err := s.Migrate(context.Background(), 951, 952, 0); !errors.Is(err, ErrTargetNodeFull) {
			t.Fatalf("再次迁移应返回 ErrTargetNodeFull，实际 %v", err)
		}
	})

	t.Run("不限容量照旧迁移", func(t *testing.T) {
		s, db := setup(t, -1, 0) // 目标 capacity NULL

		moved, err := s.Migrate(context.Background(), 951, 952, 0)
		if err != nil {
			t.Fatalf("不限容量迁移失败: %v", err)
		}
		if moved != 10 {
			t.Fatalf("不限容量应迁走全部 10 人，实际 %d", moved)
		}
		if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 951"); n != 0 {
			t.Fatalf("源节点应被搬空，实际还剩 %d", n)
		}
		if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 952"); n != 10 {
			t.Fatalf("目标节点应有 10 条，实际 %d", n)
		}
	})
}

// 参数校验：源=目标、节点不存在，都要明确报错且不写库。
func TestMigrateValidatesNodes(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addRegion(t, db, 91, "迁移地区", 1)
	addNode(t, db, 901, 91, -1, true, "online")
	addUsers(t, db, 1, 3, "2020-01-01 00:00:00")
	bindUsers(t, db, 901, 1, 3)

	if _, err := s.Migrate(context.Background(), 901, 901, 0); err == nil || !strings.Contains(err.Error(), "相同") {
		t.Fatalf("源=目标应报错，实际 %v", err)
	}
	if _, err := s.Migrate(context.Background(), 901, 9999, 0); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("目标节点不存在应报错，实际 %v", err)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 901"); n != 3 {
		t.Fatalf("校验失败时不该写库，901 应有 3 条，实际 %d", n)
	}
}

// 迁移同组校验（返工说明 3.2）：源 / 目标必须在同一个组，跨组直接拒绝。
//
// 跨组迁移会让用户的绑定留在旧组、机器在新组，订阅里那台机器直接消失且没有任何提示。
func TestMigrateRejectsCrossGroup(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addRegion(t, db, 71, "香港", 1)
	addRegion(t, db, 72, "日本", 2)
	addNode(t, db, 701, 71, -1, true, "online")
	addNode(t, db, 702, 72, -1, true, "online")
	addUsers(t, db, 1, 3, "2020-01-01 00:00:00")
	bindUsers(t, db, 701, 1, 3)

	_, err := s.Migrate(context.Background(), 701, 702, 0)
	if err == nil {
		t.Fatal("跨组迁移必须被拒绝")
	}
	if !strings.Contains(err.Error(), "不在同一分组") {
		t.Fatalf("错误文案应说明「不在同一分组」，实际：%v", err)
	}
	// 不写库：绑定仍在源节点。
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 701"); n != 3 {
		t.Fatalf("被拒绝的迁移不能改动绑定，源节点应仍为 3 条，实际 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 702"); n != 0 {
		t.Fatalf("被拒绝的迁移不能写目标绑定，实际 %d", n)
	}
}

// 同组的两台裸机（region_id 都是 NULL）也要放行（都 NULL 算同组）。
func TestMigrateAllowsSameNullRegion(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addNode(t, db, 711, 0, -1, true, "online") // region_id = NULL
	addNode(t, db, 712, 0, -1, true, "online")
	addUsers(t, db, 1, 2, "2020-01-01 00:00:00")
	bindUsers(t, db, 711, 1, 2)

	moved, err := s.Migrate(context.Background(), 711, 712, 0)
	if err != nil {
		t.Fatalf("同组（都是裸机）迁移不应被拒绝: %v", err)
	}
	if moved != 2 {
		t.Fatalf("应迁 2 人，实际 %d", moved)
	}
}

// 迁移后 bump（返工说明 3.4）：源 / 目标两台机器的 config_version 都要 +1，
// 否则要等 5 分钟对账才生效，期间「旧机该删没删、新机该加没加」。
func TestMigrateBumpsBothConfigVersions(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addRegion(t, db, 71, "香港", 1)
	addNode(t, db, 701, 71, -1, true, "online")
	addNode(t, db, 702, 71, -1, true, "online")
	addUsers(t, db, 1, 3, "2020-01-01 00:00:00")
	bindUsers(t, db, 701, 1, 3)

	// 两台都先带上 config_version=5。
	seedDriverConfig(t, db, 701, `{"config_version":5}`)
	seedDriverConfig(t, db, 702, `{"config_version":5}`)

	if _, err := s.Migrate(context.Background(), 701, 702, 0); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}

	for _, nodeID := range []int64{701, 702} {
		if got := driverConfigVersion(t, db, nodeID); got != 6 {
			t.Fatalf("节点 %d 的 config_version 应为 6（5+1），实际 %d", nodeID, got)
		}
	}

	// 没迁人（源节点为空）时不该空 bump。
	addNode(t, db, 703, 71, -1, true, "online")
	addNode(t, db, 704, 71, -1, true, "online")
	seedDriverConfig(t, db, 703, `{"config_version":9}`)
	seedDriverConfig(t, db, 704, `{"config_version":9}`)
	if _, err := s.Migrate(context.Background(), 703, 704, 0); err != nil {
		t.Fatalf("空迁移失败: %v", err)
	}
	if got := driverConfigVersion(t, db, 703); got != 9 {
		t.Fatalf("没迁人时不应 bump，节点 703 版本应仍为 9，实际 %d", got)
	}
}

// seedDriverConfig 直接写 nodes.driver_config（测试里造历史 config_version 用）。
func seedDriverConfig(t *testing.T, db *sql.DB, nodeID int64, raw string) {
	t.Helper()
	mustExec(t, db, "UPDATE nodes SET driver_config = ? WHERE id = ?", raw, nodeID)
}

// driverConfigVersion 读 nodes.driver_config.config_version。
func driverConfigVersion(t *testing.T, db *sql.DB, nodeID int64) int64 {
	t.Helper()
	var raw sql.NullString
	if err := db.QueryRow("SELECT driver_config FROM nodes WHERE id = ?", nodeID).Scan(&raw); err != nil {
		t.Fatalf("读节点 %d driver_config 失败: %v", nodeID, err)
	}
	if !raw.Valid || raw.String == "" {
		return 0
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(raw.String), &cfg); err != nil {
		t.Fatalf("解析节点 %d driver_config 失败: %v（%s）", nodeID, err, raw.String)
	}
	if v, ok := cfg["config_version"].(float64); ok {
		return int64(v)
	}
	return 0
}

// 换服务器（整机退役）：源节点 user_nodes 全部搬空后，默认组的存量名单必须随迁到目标机，
// 否则老用户（只有存量名单、没有 user_nodes）换机后永远看不到新机。
func TestMigrateMovesLegacyMembersOnRetire(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addRegion(t, db, 78, "香港", 1)
	addNode(t, db, 780, 78, -1, true, "online")
	addNode(t, db, 781, 78, -1, true, "online")
	for _, uid := range []int64{1, 2, 3} {
		mustExec(t, db, "INSERT INTO node_group_legacy (node_id, user_id) VALUES (780, ?)", uid)
	}
	// 用户 4 已经绑在同组另一台（781）上：不该再写存量（与 LegacyUserSet 同口径）。
	mustExec(t, db, "INSERT INTO node_group_legacy (node_id, user_id) VALUES (780, 4)")
	mustExec(t, db, "INSERT INTO user_nodes (user_id, node_id) VALUES (4, 781)")
	seedDriverConfig(t, db, 780, `{"config_version":5}`)
	seedDriverConfig(t, db, 781, `{"config_version":5}`)

	moved, err := s.Migrate(context.Background(), 780, 781, 0)
	if err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	if moved != 0 {
		t.Fatalf("源节点没有 user_nodes，应搬 0 个绑定用户，实际 %d", moved)
	}

	if n := scalarInt(t, db, "SELECT COUNT(*) FROM node_group_legacy WHERE node_id = 780"); n != 0 {
		t.Fatalf("源节点存量名单应清空，实际剩 %d 行", n)
	}
	for _, uid := range []int64{1, 2, 3} {
		if n := scalarInt(t, db,
			"SELECT COUNT(*) FROM node_group_legacy WHERE node_id = 781 AND user_id = ?", uid); n != 1 {
			t.Fatalf("老用户 %d 的存量名单应迁到 781，实际 %d 行", uid, n)
		}
	}
	if n := scalarInt(t, db,
		"SELECT COUNT(*) FROM node_group_legacy WHERE node_id = 781 AND user_id = 4"); n != 0 {
		t.Fatalf("已在同组绑定的用户 4 不该写存量，实际 %d 行", n)
	}
	// 存量名单变了（下发名单也跟着变）→ 两台都要 bump，让节点立刻重拉。
	for _, nodeID := range []int64{780, 781} {
		if got := driverConfigVersion(t, db, nodeID); got != 6 {
			t.Fatalf("迁移存量后节点 %d 的 config_version 应为 6（5+1），实际 %d", nodeID, got)
		}
	}
}

// 部分迁移（源节点还有绑定用户）不能动存量名单：源机还在继续服务。
func TestMigrateKeepsLegacyWhenSourceStillBound(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addRegion(t, db, 79, "香港", 1)
	addNode(t, db, 790, 79, -1, true, "online")
	addNode(t, db, 791, 79, -1, true, "online")
	addUsers(t, db, 1, 2, "2020-01-01 00:00:00")
	bindUsers(t, db, 790, 1, 2)
	mustExec(t, db, "INSERT INTO node_group_legacy (node_id, user_id) VALUES (790, 3)")

	moved, err := s.Migrate(context.Background(), 790, 791, 1)
	if err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	if moved != 1 {
		t.Fatalf("应只迁 1 个绑定用户，实际 %d", moved)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM node_group_legacy WHERE node_id = 790 AND user_id = 3"); n != 1 {
		t.Fatalf("部分迁移时源节点存量名单应原样保留，实际 %d 行", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM node_group_legacy WHERE node_id = 791"); n != 0 {
		t.Fatalf("部分迁移时目标节点不应写存量名单，实际 %d 行", n)
	}
}

// 严格组不使用存量名单：源节点搬空也不要把存量行搬过去。
func TestMigrateDoesNotMoveLegacyForStrictGroup(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addRegion(t, db, 80, "严格组", 1)
	mustExec(t, db, "UPDATE regions SET strict = 1 WHERE id = 80")
	addNode(t, db, 800, 80, -1, true, "online")
	addNode(t, db, 801, 80, -1, true, "online")
	mustExec(t, db, "INSERT INTO node_group_legacy (node_id, user_id) VALUES (800, 1)")

	if _, err := s.Migrate(context.Background(), 800, 801, 0); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM node_group_legacy WHERE node_id = 800"); n != 1 {
		t.Fatalf("严格组的存量名单不应被搬动，实际源节点剩 %d 行", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM node_group_legacy WHERE node_id = 801"); n != 0 {
		t.Fatalf("严格组目标节点不应写存量名单，实际 %d 行", n)
	}
}

func TestMigrateHookDispatchesUsersWithoutBump(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addRegion(t, db, 82, "迁移定向", 1)
	addNode(t, db, 821, 82, -1, true, "online")
	addNode(t, db, 822, 82, -1, true, "online")
	addUsers(t, db, 1, 3, "2020-01-01 00:00:00")
	bindUsers(t, db, 821, 1, 3)
	mustExec(t, db, "INSERT INTO node_group_legacy (node_id, user_id) VALUES (821, 1), (821, 2), (821, 3)")
	seedDriverConfig(t, db, 821, `{"config_version":5}`)
	seedDriverConfig(t, db, 822, `{"config_version":5}`)

	hook := &recordingMoveHook{}
	s.SetMoveHook(hook)
	moved, err := s.Migrate(context.Background(), 821, 822, 0)
	if err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	if moved != 3 || len(hook.calls) != 3 {
		t.Fatalf("应迁并定向下发 3 人，实际 moved=%d calls=%d", moved, len(hook.calls))
	}
	for i, call := range hook.calls {
		wantUser := uint64(i + 1)
		if call.UserID != wantUser || call.From != 821 || call.To != 822 {
			t.Fatalf("第 %d 个 hook 参数错误: %+v", i, call)
		}
	}
	for _, nodeID := range []int64{821, 822} {
		if got := driverConfigVersion(t, db, nodeID); got != 5 {
			t.Fatalf("定向下发成功不应 bump 节点 %d，实际 version=%d", nodeID, got)
		}
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM node_group_legacy WHERE node_id = 821"); n != 0 {
		t.Fatalf("已迁用户必须清掉源节点存量名单，实际剩 %d 行", n)
	}
}

func TestMigrateHookFailureFallsBackToBump(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addRegion(t, db, 83, "迁移失败兜底", 1)
	addNode(t, db, 831, 83, -1, true, "online")
	addNode(t, db, 832, 83, -1, true, "online")
	addUsers(t, db, 1, 2, "2020-01-01 00:00:00")
	bindUsers(t, db, 831, 1, 2)
	seedDriverConfig(t, db, 831, `{"config_version":5}`)
	seedDriverConfig(t, db, 832, `{"config_version":5}`)

	hookErr := errors.New("dispatch failed")
	s.SetMoveHook(&recordingMoveHook{err: hookErr})
	moved, err := s.Migrate(context.Background(), 831, 832, 0)
	if moved != 2 || !errors.Is(err, hookErr) {
		t.Fatalf("hook 失败应保留迁移并返回错误，实际 moved=%d err=%v", moved, err)
	}
	for _, nodeID := range []int64{831, 832} {
		if got := driverConfigVersion(t, db, nodeID); got != 6 {
			t.Fatalf("hook 失败后节点 %d 应 bump 到 6，实际 %d", nodeID, got)
		}
	}
}
