package admin

// 管理端「协议分布」按节点统计的集成测试（地区功能 #06，实连 MySQL）。
//
// 验证 EligibleProtocolCounts(ctx, nodeID) 的下发过滤口径
// （组级下发模型，与 nodeapi / subscription / api / 对账同口径，见 internal/groupdispatch）：
//   - 裸机（region_id IS NULL）/ 显式 full → 全量；
//   - 默认组（strict=0）→ 组内跟随：本组无绑定 → 全量；本组有绑定 → 只算绑到本节点的用户；
//   - 严格组（strict=1）→ 只算套餐 plan_grants 勾了整组/整台/该入站的用户。
//
// 自建 schema（ch_region06_counts）、跑完 DROP，不碰任何已有库。

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

// countsScopeDDL 只建这条统计 SQL 用到的表与列（users 的筛选列 + user_nodes + nodes 的 region_id）。
const countsScopeDDL = `
CREATE TABLE users (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  protocol varchar(16) NOT NULL DEFAULT '',
  enabled tinyint(1) NOT NULL DEFAULT 1,
  traffic_disabled_at timestamp NULL DEFAULT NULL,
  plan_id bigint unsigned DEFAULT NULL,
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE user_nodes (
  user_id bigint unsigned NOT NULL,
  node_id bigint unsigned NOT NULL,
  PRIMARY KEY (user_id, node_id),
  KEY idx_node (node_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE node_group_legacy (
  node_id bigint unsigned NOT NULL,
  user_id bigint unsigned NOT NULL,
  created_at timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY (node_id, user_id),
  KEY idx_user (user_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE nodes (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  region_id bigint unsigned DEFAULT NULL,
		client_targets json DEFAULT NULL,
  dispatch_mode varchar(16) NOT NULL DEFAULT 'inherit',
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE regions (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  name varchar(64) NOT NULL DEFAULT '',
  sort int NOT NULL DEFAULT 0,
  strict tinyint(1) NOT NULL DEFAULT 0,
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE plans (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  plan_grants json DEFAULT NULL,
  region_ids json DEFAULT NULL,
  include_local tinyint(1) NOT NULL DEFAULT 1,
  PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE xray_inbounds (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  node_id bigint unsigned NOT NULL,
  enabled tinyint(1) NOT NULL DEFAULT 1,
  region_id bigint unsigned DEFAULT NULL,
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
`

// countsTestDSN 连本机 MySQL（root/空密码），可用 REGION06_MYSQL_DSN 覆盖。
func countsTestDSN() string {
	if dsn := os.Getenv("REGION06_MYSQL_DSN"); dsn != "" {
		return dsn
	}
	return "root:@tcp(127.0.0.1:3306)/?timeout=3s&parseTime=true&loc=UTC"
}

// countsSchemaDSN 把 DSN 的默认库换成 schema（DSN 形如 root:@tcp(host:port)/?opt）。
func countsSchemaDSN(dsn, schema string) string {
	slash := strings.LastIndex(dsn, "/")
	if slash < 0 {
		return dsn
	}
	head := dsn[:slash+1]
	tail := ""
	if q := strings.Index(dsn[slash:], "?"); q >= 0 {
		tail = dsn[slash+q:]
	}
	return head + schema + tail
}

// newCountsSchema 建一个干净的测试库 + 给定 DDL，返回连到该库的连接；用完自动 DROP。
func newCountsSchema(t *testing.T, schema, ddl string) *sql.DB {
	t.Helper()

	admin, err := sql.Open("mysql", countsTestDSN())
	if err != nil {
		t.Skipf("打不开 MySQL（%v），跳过协议分布集成测试", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("连不上 MySQL（%v），跳过协议分布集成测试", err)
	}
	t.Cleanup(func() { admin.Close() })

	if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + schema + "`"); err != nil {
		t.Fatalf("清理旧测试库失败: %v", err)
	}
	// 本机可能有多个 agent 同时跑 go test（共用一个 MySQL），建库/建表偶发瞬时错误
	// （锁等待、连接被挤掉）。只重试一次，并把首次错误写进失败信息，避免用例假红。
	if _, err := admin.Exec("CREATE DATABASE `" + schema + "` DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci"); err != nil {
		time.Sleep(300 * time.Millisecond)
		if _, err2 := admin.Exec("CREATE DATABASE `" + schema + "` DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci"); err2 != nil {
			t.Fatalf("建测试库失败: %v（重试后: %v）", err, err2)
		}
	}
	t.Cleanup(func() {
		admin2, err := sql.Open("mysql", countsTestDSN())
		if err != nil {
			return
		}
		defer admin2.Close()
		admin2.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
	})

	db, err := sql.Open("mysql", countsSchemaDSN(countsTestDSN(), schema))
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	for _, stmt := range strings.Split(ddl, ";") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := db.Exec(stmt); err != nil {
			time.Sleep(300 * time.Millisecond)
			if _, err2 := db.Exec(stmt); err2 != nil {
				t.Fatalf("建表失败: %v（重试后: %v）\nSQL: %s", err, err2, stmt)
			}
		}
	}
	return db
}

// TestEligibleProtocolCountsByNodeScope 是 #06 的验收用例（组级下发模型）：
//   - 裸机/显式 full → 全量 vless:3；
//   - 默认组本组有绑定 → 只算绑到本节点的用户；
//   - 默认组本组无绑定 → 全量；
//   - 严格组 → 只算套餐勾了该组的用户；
//   - nodeID=0 → 不过滤（全局面板口径）。
func TestEligibleProtocolCountsByNodeScope(t *testing.T) {
	db := newCountsSchema(t, "ch_region06_counts", countsScopeDDL)
	store := NewNodeSQLStore(db, nil)
	ctx := context.Background()

	const (
		nodeA int64 = 201 // 默认组 7：绑了 user 1 → 只算 user 1
		nodeB int64 = 202 // 裸机 + 旧 dispatch_mode='full' → 全量
		nodeC int64 = 203 // 裸机（无地区）→ 全量
		nodeE int64 = 205 // 默认组 8：本组有绑定(在 D 上)，但本节点没绑人 → 0 人
		nodeF int64 = 206 // 严格组 9：只有勾了组 9 的套餐用户可见
	)

	mustExec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatalf("准备数据失败: %v\nSQL: %s", err, query)
		}
	}
	// 地区：7/8 默认组，9 严格组。
	mustExec("INSERT INTO regions (id, name, strict) VALUES (7, '默认组A', 0), (8, '默认组B', 0), (9, '严格组', 1)")
	// 套餐 10 = 合并（勾严格组 9 + 含本地）；套餐 11 没有任何严格勾选；套餐 12 = 纯严格（勾 9 + 不含本地）。
	mustExec(`INSERT INTO plans (id, plan_grants, include_local) VALUES (10, '{"regions":[9]}', 1), (11, NULL, 1), (12, '{"regions":[9]}', 0)`)

	// 用户：1/2 用 plan 11（只拿裸机+默认组），3 用 plan 10（合并），4 用 plan 12（纯严格）。
	mustExec("INSERT INTO users (id, protocol, enabled, plan_id) VALUES (1,'vless',1,11),(2,'vless',1,11),(3,'vless',1,10),(4,'vless',1,12)")

	mustExec("INSERT INTO nodes (id, region_id, dispatch_mode) VALUES (?, 7, 'inherit')", nodeA)
	mustExec("INSERT INTO nodes (id, region_id, dispatch_mode) VALUES (?, NULL, 'full')", nodeB)
	mustExec("INSERT INTO nodes (id, region_id, dispatch_mode) VALUES (?, NULL, 'inherit')", nodeC)
	mustExec("INSERT INTO nodes (id, region_id, dispatch_mode) VALUES (?, 8, 'inherit')", nodeE)
	mustExec("INSERT INTO nodes (id, region_id, dispatch_mode) VALUES (?, 9, 'inherit')", nodeF)

	// 默认组 7 里绑 user1 → nodeA；默认组 8 里绑 user2 → 另一台（用 nodeA 之外的节点不现实，
	// 这里直接把 user2 绑到 nodeE，再另建 nodeG 演示「本组有绑定但本节点没绑」）。
	const nodeG int64 = 207
	mustExec("INSERT INTO nodes (id, region_id, dispatch_mode) VALUES (?, 8, 'inherit')", nodeG)
	// 默认组是「每人 1 台」：要让某台机器的可见人数为 1，**同组的其他用户也必须各有绑定**
	// （否则「本组没绑过 → 全组可见」会让他们也算进来）。
	//
	// 用户 1 在组 7 绑 nodeA、在组 8 绑 nodeG；用户 2/3 在组 7 绑 nodeH、在组 8 绑 nodeG。
	const nodeH int64 = 208
	mustExec("INSERT INTO nodes (id, region_id, dispatch_mode) VALUES (?, 7, 'inherit')", nodeH)
	mustExec("INSERT INTO user_nodes (user_id, node_id) VALUES (1, ?)", nodeA)
	mustExec("INSERT INTO user_nodes (user_id, node_id) VALUES (2, ?)", nodeH)
	mustExec("INSERT INTO user_nodes (user_id, node_id) VALUES (3, ?)", nodeH)
	for _, uid := range []int64{1, 2, 3} {
		mustExec("INSERT INTO user_nodes (user_id, node_id) VALUES (?, ?)", uid, nodeG)
	}

	// ① 节点 A（默认组 7，本组只绑了 user1）→ 只算 user1。
	gotA, err := store.EligibleProtocolCounts(ctx, nodeA)
	if err != nil {
		t.Fatalf("EligibleProtocolCounts(A) 报错: %v", err)
	}
	if gotA["vless"] != 1 || len(gotA) != 1 {
		t.Fatalf("节点 A 期望 vless:1，实际 %v", gotA)
	}

	// ② nodeID = 0：不过滤（全局面板口径）→ 4 个用户。
	gotAll, err := store.EligibleProtocolCounts(ctx, 0)
	if err != nil {
		t.Fatalf("EligibleProtocolCounts(0) 报错: %v", err)
	}
	if gotAll["vless"] != 4 || len(gotAll) != 1 {
		t.Fatalf("nodeID=0 期望 vless:4，实际 %v", gotAll)
	}

	// ③ 节点 B（裸机 + 旧 full）：合并套餐用户 3 照算；纯严格套餐用户 4 不算 → 3。
	gotB, err := store.EligibleProtocolCounts(ctx, nodeB)
	if err != nil {
		t.Fatalf("EligibleProtocolCounts(B) 报错: %v", err)
	}
	if gotB["vless"] != 3 || len(gotB) != 1 {
		t.Fatalf("节点 B（裸机/full）期望 vless:3（用户 3 合并照算、用户 4 纯严格不算），实际 %v", gotB)
	}

	// ④ 节点 C（裸机、无地区）：同 ③ → 3。
	gotC, err := store.EligibleProtocolCounts(ctx, nodeC)
	if err != nil {
		t.Fatalf("EligibleProtocolCounts(C) 报错: %v", err)
	}
	if gotC["vless"] != 3 || len(gotC) != 1 {
		t.Fatalf("节点 C（裸机）期望 vless:3，实际 %v", gotC)
	}

	// ⑤ 节点 E（默认组 8，本组有绑定但在 G 上，本节点没绑人）→ 0 人。
	gotE, err := store.EligibleProtocolCounts(ctx, nodeE)
	if err != nil {
		t.Fatalf("EligibleProtocolCounts(E) 报错: %v", err)
	}
	if len(gotE) != 0 {
		t.Fatalf("节点 E（组内跟随、本节点无绑定）期望 0 人，实际 %v", gotE)
	}

	// ⑥ 节点 F（严格组 9）：勾了组 9 的 user3（合并）与 user4（纯严格）都可见 → vless:2。
	gotF, err := store.EligibleProtocolCounts(ctx, nodeF)
	if err != nil {
		t.Fatalf("EligibleProtocolCounts(F) 报错: %v", err)
	}
	if gotF["vless"] != 2 || len(gotF) != 1 {
		t.Fatalf("节点 F（严格组、勾选用户=合并1+纯严格1）期望 vless:2，实际 %v", gotF)
	}
}
