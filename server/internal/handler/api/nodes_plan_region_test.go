package api

// 用户端节点列表的可见性集成测试：真连 MySQL，独立库 ch_region15_*。
//
// 口径必须与 subscription.SubscribableNodes / 节点注入完全一致（groupdispatch）：
//   - 裸机（region_id NULL）→ 人人可见；
//   - 默认组 → 组内跟随：本组绑过某台就只看那一台，没绑过才看全组；
//   - 旧 plans.region_ids 已不再参与可见性判断（改由 plan_grants 决定严格组）。

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
)

// planRegionSchema 拼独立的测试库名（ch_region15_<用例>_<pid>，自建自删）。
func planRegionSchema(caseName string) string {
	return fmt.Sprintf("ch_region15_%s_%d", caseName, os.Getpid())
}

// addOnlineNode 插一个在线且有 vless 入站的节点；regionID=0 表示 region_id = NULL（老节点）。
func addOnlineNode(t *testing.T, db *sql.DB, id, regionID uint64) {
	t.Helper()
	var region any
	if regionID > 0 {
		region = regionID
	}
	if regionID > 0 {
		// 这里是默认组（strict=0）：组内跟随的「每人 1 台」才成立。
		if _, err := db.Exec(
			`INSERT IGNORE INTO regions (id, name, sort, strict) VALUES (?, ?, 0, 0)`,
			regionID, fmt.Sprintf("组%d", regionID),
		); err != nil {
			t.Fatalf("插入地区 %d 失败: %v", regionID, err)
		}
	}
	if _, err := db.Exec(
		`INSERT INTO nodes (id, name, host, port, enabled, status, driver_type, latency, region_id)
		 VALUES (?, ?, ?, 443, 1, 'online', 'xray', 20, ?)`,
		id, fmt.Sprintf("节点%02d", id), fmt.Sprintf("10.0.0.%d", id), region,
	); err != nil {
		t.Fatalf("插入节点 %d 失败: %v", id, err)
	}
	if _, err := db.Exec(
		`INSERT INTO xray_inbounds (node_id, tag, protocol, port, enabled) VALUES (?, ?, 'vless', 443, 1)`,
		id, fmt.Sprintf("in-%d", id),
	); err != nil {
		t.Fatalf("插入节点 %d 入站失败: %v", id, err)
	}
}

// addPlanUser 建套餐（regionIDs 传 "" 表示 NULL=不限地区）+ 用户（planID=0 表示没套餐）+ 绑定。
func addPlanUser(t *testing.T, db *sql.DB, planID int64, regionIDs string, userID int64, planForUser int64, nodeIDs ...uint64) {
	t.Helper()
	if planID > 0 {
		var raw any
		if regionIDs != "" {
			raw = regionIDs
		}
		if _, err := db.Exec(`INSERT INTO plans (id, name, region_ids) VALUES (?, ?, ?)`,
			planID, fmt.Sprintf("plan-%d", planID), raw); err != nil {
			t.Fatalf("插入套餐 %d 失败: %v", planID, err)
		}
	}
	var planArg any
	if planForUser > 0 {
		planArg = planForUser
	}
	if _, err := db.Exec(`INSERT INTO users (id, plan_id) VALUES (?, ?)`, userID, planArg); err != nil {
		t.Fatalf("插入用户 %d 失败: %v", userID, err)
	}
	for _, nodeID := range nodeIDs {
		if _, err := db.Exec(`INSERT INTO user_nodes (user_id, node_id) VALUES (?, ?)`, userID, nodeID); err != nil {
			t.Fatalf("插入绑定 (%d→%d) 失败: %v", userID, nodeID, err)
		}
	}
}

// TestOnlineNodesDefaultGroupFollowsBinding：默认组「组内跟随 = 每人 1 台」。
//
// 用户 201 在组 1 绑了节点 1、在组 2 绑了节点 2 → 两个组里都只看得到绑的那台；
// 同组里未绑的节点 4（组 1）不可见；裸机节点 3 始终可见。
func TestOnlineNodesDefaultGroupFollowsBinding(t *testing.T) {
	db := newNodesBindingDB(t, planRegionSchema("planregion"))
	addOnlineNode(t, db, 1, 1)
	addOnlineNode(t, db, 2, 2)
	addOnlineNode(t, db, 3, 0)
	addOnlineNode(t, db, 4, 1) // 组 1 的另一台，用户没绑它
	addPlanUser(t, db, 11, "", 201, 11, 1, 2)
	store := NewSQLStore(db)

	nodes, err := store.OnlineNodesForProtocol(context.Background(), "vless", 201)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	// 1（组1已绑）、2（组2已绑）、3（裸机）可见；4（组1未绑，本组已有绑定）不可见。
	assertNodeIDs(t, nodes, []uint64{1, 2, 3})
}

// TestOnlineNodesBareNodesAlwaysVisible：没有套餐/没有勾选的用户，裸机节点全可见。
func TestOnlineNodesBareNodesAlwaysVisible(t *testing.T) {
	db := newNodesBindingDB(t, planRegionSchema("unlimited"))
	addOnlineNode(t, db, 1, 1)
	addOnlineNode(t, db, 2, 2)
	addPlanUser(t, db, 12, "", 202, 12, 1, 2)
	store := NewSQLStore(db)

	nodes, err := store.OnlineNodesForProtocol(context.Background(), "vless", 202)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	// 每个默认组各绑一台 → 各看到一台。
	assertNodeIDs(t, nodes, []uint64{1, 2})
}
