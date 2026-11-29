package admin

// 管理端「协议分布」按节点统计的集成测试（地区功能 #06，实连 MySQL）。
//
// 验证 EligibleProtocolCounts(ctx, nodeID) 的下发过滤口径（按 nodes.dispatch_mode）：
//   - group 的节点 A 绑了 1 个 vless 用户 → A = vless:1（按绑定切片）；
//   - nodeID = 0 → 不过滤（全局面板口径）→ vless:3；
//   - full 的节点 B，即使有旧绑定 → 全量（全量下发不看绑定）；
//   - inherit（默认）无绑定 → 全量；inherit 有绑定 → 只算绑定用户。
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

CREATE TABLE nodes (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  region_id bigint unsigned DEFAULT NULL,
		client_targets json DEFAULT NULL,
  dispatch_mode varchar(16) NOT NULL DEFAULT 'inherit',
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

// TestEligibleProtocolCountsByNodeScope 是 #06 的验收用例：
// 节点 A（group）绑 1 个 vless 用户 → A = vless:1，nodeID=0 = vless:3；
// 节点 B（full）有旧绑定 → 全量 vless:3；节点 C（inherit 无绑定）→ 全量；
// 节点 D（inherit 有绑定）→ 只算绑定用户 vless:1。
func TestEligibleProtocolCountsByNodeScope(t *testing.T) {
	db := newCountsSchema(t, "ch_region06_counts", countsScopeDDL)
	store := NewNodeSQLStore(db, nil)
	ctx := context.Background()

	const (
		nodeA int64 = 201 // group：绑了 user 1
		nodeB int64 = 202 // full：绑了 user 1（旧绑定保留）→ 仍全量
		nodeC int64 = 203 // inherit：无绑定 → 全量
		nodeD int64 = 204 // inherit：绑了 user 1 → 只算 user 1
	)

	mustExec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatalf("准备数据失败: %v\nSQL: %s", err, query)
		}
	}
	for id := 1; id <= 3; id++ {
		mustExec("INSERT INTO users (id, protocol, enabled, plan_id) VALUES (?, 'vless', 1, 9)", id)
	}
	// A=group、B=full、C=inherit 无绑定、D=inherit 有绑定。
	mustExec("INSERT INTO nodes (id, region_id, dispatch_mode) VALUES (?, 7, 'group')", nodeA)
	mustExec("INSERT INTO nodes (id, region_id, dispatch_mode) VALUES (?, NULL, 'full')", nodeB)
	mustExec("INSERT INTO nodes (id, region_id, dispatch_mode) VALUES (?, NULL, 'inherit')", nodeC)
	mustExec("INSERT INTO nodes (id, region_id, dispatch_mode) VALUES (?, NULL, 'inherit')", nodeD)
	mustExec("INSERT INTO user_nodes (user_id, node_id) VALUES (1, ?)", nodeA)
	mustExec("INSERT INTO user_nodes (user_id, node_id) VALUES (1, ?)", nodeB)
	mustExec("INSERT INTO user_nodes (user_id, node_id) VALUES (1, ?)", nodeD)

	// ① 节点 A（group）：只算绑给它的 1 个 vless。
	gotA, err := store.EligibleProtocolCounts(ctx, nodeA)
	if err != nil {
		t.Fatalf("EligibleProtocolCounts(A) 报错: %v", err)
	}
	if gotA["vless"] != 1 || len(gotA) != 1 {
		t.Fatalf("节点 A 期望 vless:1 且只有 vless，实际 %v", gotA)
	}

	// ② nodeID = 0：不过滤（全局面板口径）。
	gotAll, err := store.EligibleProtocolCounts(ctx, 0)
	if err != nil {
		t.Fatalf("EligibleProtocolCounts(0) 报错: %v", err)
	}
	if gotAll["vless"] != 3 || len(gotAll) != 1 {
		t.Fatalf("nodeID=0 期望 vless:3 且只有 vless，实际 %v", gotAll)
	}

	// ③ 节点 B（full，有旧绑定）：全量 vless:3 —— 全量下发不看绑定。
	gotB, err := store.EligibleProtocolCounts(ctx, nodeB)
	if err != nil {
		t.Fatalf("EligibleProtocolCounts(B) 报错: %v", err)
	}
	if gotB["vless"] != 3 || len(gotB) != 1 {
		t.Fatalf("节点 B（full）期望全量 vless:3（旧绑定不应切片），实际 %v", gotB)
	}

	// ④ 节点 C（inherit、无绑定）：全量 vless:3（老用户升级后行为不变）。
	gotC, err := store.EligibleProtocolCounts(ctx, nodeC)
	if err != nil {
		t.Fatalf("EligibleProtocolCounts(C) 报错: %v", err)
	}
	if gotC["vless"] != 3 || len(gotC) != 1 {
		t.Fatalf("节点 C（inherit、无绑定）期望全量 vless:3，实际 %v", gotC)
	}

	// ⑤ 节点 D（inherit、有绑定）：只算绑定的 1 个 vless（老用户升级后行为不变）。
	gotD, err := store.EligibleProtocolCounts(ctx, nodeD)
	if err != nil {
		t.Fatalf("EligibleProtocolCounts(D) 报错: %v", err)
	}
	if gotD["vless"] != 1 || len(gotD) != 1 {
		t.Fatalf("节点 D（inherit、绑 1 人）期望 vless:1，实际 %v", gotD)
	}
}
