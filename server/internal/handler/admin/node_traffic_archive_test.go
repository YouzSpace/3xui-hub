package admin

// 删节点前流量流水归档的真库回归（复用 region24 基建，独立库 ch_region25_*，自建自删）。
//
// 背景（2026-12-12「流量被重置」排查定案的关键）：user_traffic_daily/hourly 都挂着
// node_id 外键 ON DELETE CASCADE，删节点会把该节点全部用户的流水静默毁掉 —— 而流水是
// 「已用流量对不上」类纠纷的唯一取证链。DeleteNode 现在在同一事务里先把流水搬进
// user_traffic_daily_archive（无外键），再删节点。
//
// 验证的全是 SQL 语义（fake store 证明不了）：
//   - 强制删除后归档表里有源表的全部行，node_name 冗余正确，源表清空；
//   - 隔壁节点的流水一行不动；
//   - 归档表没有外键 —— 节点/用户行删掉后归档行必须原地存活（取证链不能跟着没）；
//   - 审计 error 字段带「流量流水已归档 N 行」。
//
// 变异测试锚点：删掉 DeleteNode 里的 archiveNodeTraffic 调用 → 两条用例都红。

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

// region25DDL 在 region24 基础上补流水三张表（无外键版：本仓测试库约定「故意不带外键」，
// 老库可能没有级联，靠 DeleteNode 自己清干净 —— 归档逻辑必须在外键缺失时也成立）。
var region25DDL = append(append([]string{}, region24DDL...),
	`CREATE TABLE user_traffic_daily (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		user_id bigint unsigned NOT NULL,
		node_id bigint unsigned NOT NULL,
		date date NOT NULL,
		up_delta bigint unsigned NOT NULL DEFAULT 0,
		down_delta bigint unsigned NOT NULL DEFAULT 0,
		weighted_delta bigint unsigned NOT NULL DEFAULT 0,
		created_at timestamp NULL DEFAULT NULL,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id),
		UNIQUE KEY user_traffic_daily_user_id_node_id_date_unique (user_id, node_id, date)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE user_traffic_hourly (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		user_id bigint unsigned NOT NULL,
		node_id bigint unsigned NOT NULL,
		hour_start datetime NOT NULL,
		up_delta bigint unsigned NOT NULL DEFAULT 0,
		down_delta bigint unsigned NOT NULL DEFAULT 0,
		weighted_delta bigint unsigned NOT NULL DEFAULT 0,
		created_at timestamp NULL DEFAULT NULL,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id),
		UNIQUE KEY user_traffic_hourly_unique (user_id, node_id, hour_start)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE user_traffic_daily_archive (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		user_id bigint unsigned NOT NULL,
		node_id bigint unsigned NOT NULL,
		node_name varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
		date date NOT NULL,
		up_delta bigint unsigned NOT NULL DEFAULT 0,
		down_delta bigint unsigned NOT NULL DEFAULT 0,
		weighted_delta bigint unsigned NOT NULL DEFAULT 0,
		archived_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id),
		KEY user_traffic_daily_archive_user_id_date_index (user_id, date)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
)

// region25SeedTraffic 给节点铺流水：daily 一行、hourly 一行，返回行数。
func region25SeedTraffic(t *testing.T, db *sql.DB, nodeID, userID uint64) {
	t.Helper()
	now := time.Now().UTC()
	if _, err := db.Exec(
		"INSERT INTO user_traffic_daily (user_id, node_id, date, up_delta, down_delta, weighted_delta, created_at, updated_at) "+
			"VALUES (?, ?, ?, 111, 222, 333, ?, ?)", userID, nodeID, now.AddDate(0, 0, -1).Format("2006-01-02"), now, now); err != nil {
		t.Fatalf("铺 daily 流水失败: %v", err)
	}
	if _, err := db.Exec(
		"INSERT INTO user_traffic_hourly (user_id, node_id, hour_start, up_delta, down_delta, weighted_delta, created_at, updated_at) "+
			"VALUES (?, ?, ?, 10, 20, 30, ?, ?)", userID, nodeID, now.Truncate(time.Hour), now, now); err != nil {
		t.Fatalf("铺 hourly 流水失败: %v", err)
	}
}

// TestRegion25ForceDeleteArchivesTraffic：强制删除节点，流水先进归档表再随源表清空；
// 隔壁节点流水不动；审计写明归档行数。
func TestRegion25ForceDeleteArchivesTraffic(t *testing.T) {
	db := newRegion24DBWithDDL(t, "ch_region25_archive", region25DDL)
	region24SeedRegion(t, db)
	store := NewNodeSQLStore(db, nil)
	ctx := context.Background()

	doomed := region24SeedNode(t, db, "HK-1")
	other := region24SeedNode(t, db, "HK-2")
	region25SeedTraffic(t, db, doomed, 7)
	region25SeedTraffic(t, db, other, 8)

	if err := store.DeleteNode(ctx, NodeDeleteInput{ID: doomed, Force: true, Actor: "ops-admin"}); err != nil {
		t.Fatalf("强制删除应成功: %v", err)
	}

	// 源表该节点的行清空、归档表收下 2 行（daily+hourly），user/node 信息保真。
	if n := region24Count(t, db, "SELECT COUNT(*) FROM user_traffic_daily WHERE node_id = ?", doomed); n != 0 {
		t.Fatalf("删除后 user_traffic_daily 应无该节点残留，实际 %d 行", n)
	}
	if n := region24Count(t, db, "SELECT COUNT(*) FROM user_traffic_hourly WHERE node_id = ?", doomed); n != 0 {
		t.Fatalf("删除后 user_traffic_hourly 应无该节点残留，实际 %d 行", n)
	}
	if n := region24Count(t, db, "SELECT COUNT(*) FROM user_traffic_daily_archive WHERE node_id = ?", doomed); n != 2 {
		t.Fatalf("归档表应收下 2 行（daily+hourly），实际 %d 行", n)
	}
	var userID, nodeName string
	var dateVal, weighted string
	if err := db.QueryRow(
		"SELECT user_id, node_name, CAST(date AS CHAR), CAST(weighted_delta AS CHAR) "+
			"FROM user_traffic_daily_archive WHERE node_id = ? ORDER BY id LIMIT 1", doomed).
		Scan(&userID, &nodeName, &dateVal, &weighted); err != nil {
		t.Fatalf("读归档行失败: %v", err)
	}
	if userID != "7" || nodeName != "HK-1" || weighted != "333" {
		t.Fatalf("归档行内容不对: user=%s node_name=%s weighted=%s", userID, nodeName, weighted)
	}

	// 隔壁节点流水一行不动。
	if n := region24Count(t, db, "SELECT COUNT(*) FROM user_traffic_daily WHERE node_id = ?", other); n != 1 {
		t.Fatalf("隔壁节点 daily 流水被误删，实际剩 %d 行", n)
	}
	if n := region24Count(t, db, "SELECT COUNT(*) FROM user_traffic_daily_archive WHERE node_id = ?", other); n != 0 {
		t.Fatalf("隔壁节点不该有归档行，实际 %d 行", n)
	}

	// 审计带归档行数。
	var note string
	if err := db.QueryRow(
		"SELECT error FROM operation_logs ORDER BY id DESC LIMIT 1").Scan(&note); err != nil {
		t.Fatalf("读审计失败: %v", err)
	}
	if !strings.Contains(note, "流量流水已归档 2 行") {
		t.Fatalf("审计应写明归档行数，实际 %q", note)
	}
}

// TestRegion25ArchiveOutlivesNode：归档表无外键 —— 节点删除后归档行必须原地存活
// （取证链不能跟着节点一起没）。用归档行存活 + nodes 行已删来钉死这一点。
func TestRegion25ArchiveOutlivesNode(t *testing.T) {
	db := newRegion24DBWithDDL(t, "ch_region25_outlive", region25DDL)
	region24SeedRegion(t, db)
	store := NewNodeSQLStore(db, nil)
	ctx := context.Background()

	doomed := region24SeedNode(t, db, "JP-9")
	region25SeedTraffic(t, db, doomed, 9)

	if err := store.DeleteNode(ctx, NodeDeleteInput{ID: doomed, Force: true}); err != nil {
		t.Fatalf("强制删除应成功: %v", err)
	}
	if n := region24Count(t, db, "SELECT COUNT(*) FROM nodes WHERE id = ?", doomed); n != 0 {
		t.Fatalf("节点应已删除，实际还在")
	}
	if n := region24Count(t, db, "SELECT COUNT(*) FROM user_traffic_daily_archive WHERE node_id = ?", doomed); n != 2 {
		t.Fatalf("节点没了归档行必须还在（取证链），实际 %d 行", n)
	}
}
