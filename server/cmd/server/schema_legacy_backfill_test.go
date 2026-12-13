package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"

	"controlhub-server/internal/groupdispatch"
)

// legacyExec 是 cmd/server 存量名单用例里的建数据小工具。
func legacyExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("执行失败: %v\nSQL: %s", err, query)
	}
}

// legacyCount 跑一个单列整数查询。
func legacyCount(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("查询失败: %v\nSQL: %s", err, query)
	}
	return n
}

// TestBackfillNodeGroupLegacyOnlyUsableUnbound 验证升级回填只写「还能正常使用且
// 本组没有绑定」的老用户：无套餐、到期、禁用、总量超限、月量超限、已绑同组其它机器
// 的用户都不进存量名单；重复回填不重复写。
func TestBackfillNodeGroupLegacyOnlyUsableUnbound(t *testing.T) {
	db := newRegionTestSchema(t, fmt.Sprintf("ch_legacy_backfill_%d", os.Getpid()))
	if err := ensureSchema(db); err != nil {
		t.Fatalf("ensureSchema 失败: %v", err)
	}

	legacyExec(t, db, "INSERT INTO regions (id, name, sort, strict) VALUES (1, '默认组', 0, 0)")
	legacyExec(t, db, "INSERT INTO nodes (id, name, host, region_id) VALUES (10, 'node-10', '10.0.0.10', 1), (11, 'node-11', '10.0.0.11', 1)")

	// 1 正常；2 无套餐；3 到期；4 禁用；5 总量超限；6 月量超限；7 正常但已绑 node-10；8 正常未绑定。
	users := []struct {
		id      int
		planID  any
		enabled int
		expired string
		total   int
		used    int
		monthly int
		monUsed int
	}{
		{1, 1, 1, "", 100, 10, 100, 10},
		{2, nil, 1, "", 100, 10, 100, 10},
		{3, 1, 1, "2020-01-01 00:00:00", 100, 10, 100, 10},
		{4, 1, 0, "", 100, 10, 100, 10},
		{5, 1, 1, "", 100, 100, 100, 10},
		{6, 1, 1, "", 100, 10, 100, 100},
		{7, 1, 1, "", 100, 10, 100, 10},
		{8, 1, 1, "", 100, 10, 100, 10},
	}
	for _, u := range users {
		legacyExec(t, db, `INSERT INTO users
			(id, email, plan_id, enabled, traffic_limit, traffic_used,
			 monthly_traffic_limit, monthly_traffic_used, expired_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''))`,
			u.id, fmt.Sprintf("u%d@example.com", u.id), u.planID, u.enabled,
			u.total, u.used, u.monthly, u.monUsed, u.expired)
	}
	legacyExec(t, db, "INSERT INTO user_nodes (user_id, node_id) VALUES (7, 10)")

	if err := backfillNodeGroupLegacy(db); err != nil {
		t.Fatalf("回填失败: %v", err)
	}
	// 每个节点只应有 1、8 两行；7 已绑在 node-10，不应再有存量行。
	var rows int
	if err := db.QueryRow("SELECT COUNT(*) FROM node_group_legacy").Scan(&rows); err != nil {
		t.Fatalf("统计存量行失败: %v", err)
	}
	if rows != 4 {
		t.Fatalf("回填行数 = %d，期望 4（2 个可用未绑用户 × 2 个节点）", rows)
	}
	var bad int
	if err := db.QueryRow(`SELECT COUNT(*) FROM node_group_legacy
		WHERE user_id NOT IN (1, 8)`).Scan(&bad); err != nil {
		t.Fatalf("检查无效用户失败: %v", err)
	}
	if bad != 0 {
		t.Fatalf("回填写入了不该存在的用户 %d 行", bad)
	}

	// 幂等：再跑一次不应增加行数。
	if err := backfillNodeGroupLegacy(db); err != nil {
		t.Fatalf("第二次回填失败: %v", err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM node_group_legacy").Scan(&rows); err != nil {
		t.Fatalf("第二次统计失败: %v", err)
	}
	if rows != 4 {
		t.Fatalf("第二次回填后行数 = %d，期望仍为 4", rows)
	}
}

// TestCleanupNodeGroupLegacyRemovesUnusableAndBound 验证存量清理会把无套餐、到期、
// 禁用、超量、孤儿节点、已绑同组其它机器的行删掉，只留下可用且未绑定的用户。
func TestCleanupNodeGroupLegacyRemovesUnusableAndBound(t *testing.T) {
	db := newRegionTestSchema(t, fmt.Sprintf("ch_legacy_cleanup_%d", os.Getpid()))
	if err := ensureSchema(db); err != nil {
		t.Fatalf("ensureSchema 失败: %v", err)
	}

	legacyExec(t, db, "INSERT INTO regions (id, name, sort, strict) VALUES (1, '默认组', 0, 0)")
	legacyExec(t, db, "INSERT INTO nodes (id, name, host, region_id) VALUES (10, 'node-10', '10.0.0.10', 1)")

	// 1 正常；2 无套餐；3 到期；4 禁用；5 总量超限；6 月量超限；7 正常但已绑同组。
	users := []struct {
		id      int
		planID  any
		enabled int
		expired string
		total   int
		used    int
		monthly int
		monUsed int
	}{
		{1, 1, 1, "", 100, 10, 100, 10},
		{2, nil, 1, "", 100, 10, 100, 10},
		{3, 1, 1, "2020-01-01 00:00:00", 100, 10, 100, 10},
		{4, 1, 0, "", 100, 10, 100, 10},
		{5, 1, 1, "", 100, 100, 100, 10},
		{6, 1, 1, "", 100, 10, 100, 100},
		{7, 1, 1, "", 100, 10, 100, 10},
	}
	for _, u := range users {
		legacyExec(t, db, `INSERT INTO users
			(id, email, plan_id, enabled, traffic_limit, traffic_used,
			 monthly_traffic_limit, monthly_traffic_used, expired_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''))`,
			u.id, fmt.Sprintf("u%d@example.com", u.id), u.planID, u.enabled,
			u.total, u.used, u.monthly, u.monUsed, u.expired)
	}
	legacyExec(t, db, "INSERT INTO user_nodes (user_id, node_id) VALUES (7, 10)")
	for _, uid := range []int{1, 2, 3, 4, 5, 6, 7} {
		legacyExec(t, db, "INSERT INTO node_group_legacy (node_id, user_id) VALUES (10, ?)", uid)
	}
	// 孤儿节点行（node 999 不存在）也应清掉。
	legacyExec(t, db, "INSERT INTO node_group_legacy (node_id, user_id) VALUES (999, 1)")

	if err := cleanupNodeGroupLegacy(db); err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	var rows, bad int
	if err := db.QueryRow("SELECT COUNT(*) FROM node_group_legacy").Scan(&rows); err != nil {
		t.Fatalf("统计失败: %v", err)
	}
	if rows != 1 {
		t.Fatalf("清理后剩 %d 行，期望 1（仅用户 1 未绑定可用）", rows)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM node_group_legacy WHERE node_id <> 10 OR user_id <> 1").Scan(&bad); err != nil {
		t.Fatalf("检查残留失败: %v", err)
	}
	if bad != 0 {
		t.Fatalf("清理后仍有 %d 行不该保留的记录", bad)
	}
}

// TestSnapshotNodeViewersOnlyUsableAndUnboundInTargetRegion 验证节点进入默认组时：
// 只快照可正常使用、且没有在该组绑过其它机器的用户。
func TestSnapshotNodeViewersOnlyUsableAndUnboundInTargetRegion(t *testing.T) {
	db := newRegionTestSchema(t, fmt.Sprintf("ch_legacy_snapshot_%d", os.Getpid()))
	if err := ensureSchema(db); err != nil {
		t.Fatalf("ensureSchema 失败: %v", err)
	}

	legacyExec(t, db, "INSERT INTO regions (id, name, sort, strict) VALUES (1, '默认组', 0, 0)")
	legacyExec(t, db, "INSERT INTO nodes (id, name, host) VALUES (10, 'node-10', '10.0.0.10'), (11, 'node-11', '10.0.0.11')")
	legacyExec(t, db, "UPDATE nodes SET region_id = 1 WHERE id = 11")

	// 1 正常未绑；2 正常但已绑同组 node-11；3 到期；4 无套餐。
	legacyExec(t, db, `INSERT INTO users
		(id, email, plan_id, enabled, traffic_limit, traffic_used,
		 monthly_traffic_limit, monthly_traffic_used, expired_at)
		VALUES (1, 'u1@example.com', 1, 1, 100, 10, 100, 10, NULL),
		       (2, 'u2@example.com', 1, 1, 100, 10, 100, 10, NULL),
		       (3, 'u3@example.com', 1, 1, 100, 10, 100, 10, '2020-01-01 00:00:00'),
		       (4, 'u4@example.com', NULL, 1, 100, 10, 100, 10, NULL)`)
	legacyExec(t, db, "INSERT INTO user_nodes (user_id, node_id) VALUES (2, 11)")

	n, err := groupdispatch.SnapshotNodeViewers(context.Background(), db, 10, 1)
	if err != nil {
		t.Fatalf("快照失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("快照人数 = %d，期望 1（仅用户 1）", n)
	}
	if got := legacyCount(t, db, "SELECT COUNT(*) FROM node_group_legacy WHERE node_id = 10 AND user_id = 1"); got != 1 {
		t.Fatalf("用户 1 应写入存量名单，实际 %d", got)
	}
	if got := legacyCount(t, db, "SELECT COUNT(*) FROM node_group_legacy WHERE user_id IN (2,3,4)"); got != 0 {
		t.Fatalf("不应写入用户 2/3/4，实际 %d 行", got)
	}
}
