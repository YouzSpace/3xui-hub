package trafficreport

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"

	_ "github.com/go-sql-driver/mysql"
)

const reportTestDDL = `
CREATE TABLE nodes (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  name varchar(255) NOT NULL DEFAULT '',
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE user_traffic_daily_history (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  user_id bigint unsigned NOT NULL,
  node_id bigint unsigned NOT NULL,
  user_name varchar(255) DEFAULT NULL,
  node_name varchar(255) DEFAULT NULL,
  date date NOT NULL,
  up_delta bigint unsigned NOT NULL DEFAULT 0,
  down_delta bigint unsigned NOT NULL DEFAULT 0,
  weighted_delta bigint unsigned NOT NULL DEFAULT 0,
  created_at timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP,
  updated_at timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY (id),
  UNIQUE KEY uk_user_node_date (user_id,node_id,date)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
`

func reportTestDSN() string {
	if dsn := os.Getenv("TRAFFICREPORT_TEST_DSN"); dsn != "" {
		return dsn
	}
	return "root:@tcp(127.0.0.1:3306)/?timeout=3s"
}

func reportDSNWithSchema(dsn, schema string) string {
	slash := strings.LastIndex(dsn, "/")
	if slash < 0 {
		return dsn
	}
	head := dsn[:slash+1]
	tail := "?charset=utf8mb4&parseTime=true&loc=UTC&timeout=3s"
	if q := strings.Index(dsn[slash:], "?"); q >= 0 {
		tail = dsn[slash+q:]
		if !strings.Contains(tail, "parseTime") {
			tail += "&parseTime=true&loc=UTC"
		}
	}
	return head + schema + tail
}

func newReportTestDB(t *testing.T) *sql.DB {
	t.Helper()
	admin, err := sql.Open("mysql", reportTestDSN())
	if err != nil {
		t.Skipf("打不开 MySQL（%v），跳过流量汇总集成测试", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("连不上 MySQL（%v），跳过流量汇总集成测试", err)
	}
	t.Cleanup(func() { admin.Close() })

	schema := fmt.Sprintf("ch_trafficreport_%d", os.Getpid())
	if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + schema + "`"); err != nil {
		t.Fatalf("清理测试库失败: %v", err)
	}
	if _, err := admin.Exec("CREATE DATABASE `" + schema + "` DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci"); err != nil {
		t.Fatalf("建测试库失败: %v", err)
	}
	t.Cleanup(func() {
		again, err := sql.Open("mysql", reportTestDSN())
		if err != nil {
			return
		}
		defer again.Close()
		_, _ = again.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
	})

	db, err := sql.Open("mysql", reportDSNWithSchema(reportTestDSN(), schema))
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	for _, stmt := range strings.Split(reportTestDDL, ";\n") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("建表失败: %v\nSQL: %s", err, stmt)
		}
	}
	return db
}

func TestLoadIsolatesUserWindowOrdersAndKeepsDeletedNodeName(t *testing.T) {
	db := newReportTestDB(t)
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("执行失败: %v\nSQL: %s", err, q)
		}
	}
	mustExec("INSERT INTO nodes (id, name) VALUES (1, '香港 01'), (2, '日本 01')")
	const ins = `INSERT INTO user_traffic_daily_history
		(user_id,node_id,user_name,node_name,date,up_delta,down_delta,weighted_delta,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,NOW(),NOW())`
	mustExec(ins, 10, 1, "a@example.com", "香港 01", "2026-12-01", 40, 80, 100)
	mustExec(ins, 10, 1, "a@example.com", "香港 01", "2026-12-02", 10, 20, 50)
	mustExec(ins, 10, 2, "a@example.com", "日本 01", "2026-12-01", 20, 30, 50)
	mustExec(ins, 10, 1, "a@example.com", "香港 01", "2026-11-30", 999, 999, 999)
	mustExec(ins, 99, 1, "b@example.com", "香港 01", "2026-12-01", 888, 888, 888)
	mustExec("DELETE FROM nodes WHERE id = 2")

	snap, err := Load(context.Background(), db, Query{UserID: 10, From: "2026-12-01", To: "2026-12-30"})
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if snap.DataStart == nil || *snap.DataStart != "2026-12-01" {
		t.Fatalf("data_start = %v", snap.DataStart)
	}
	if len(snap.Daily) != 2 || snap.Daily[0].Date != "2026-12-01" || snap.Daily[0].WeightedBytes != 150 ||
		snap.Daily[1].WeightedBytes != 50 {
		t.Fatalf("daily 聚合/隔离错误: %+v", snap.Daily)
	}
	if len(snap.Nodes) != 2 || snap.Nodes[0].ID != 1 || snap.Nodes[0].WeightedBytes != 150 || snap.Nodes[0].Deleted {
		t.Fatalf("节点排序/当前节点错误: %+v", snap.Nodes)
	}
	if snap.Nodes[1].ID != 2 || !snap.Nodes[1].Deleted || snap.Nodes[1].Name != "日本 01" {
		t.Fatalf("已删除节点名/标记丢失: %+v", snap.Nodes[1])
	}

	mustExec("DELETE FROM nodes WHERE id = 1")
	snap, err = Load(context.Background(), db, Query{UserID: 10, From: "2026-12-01", To: "2026-12-30"})
	if err != nil {
		t.Fatalf("删除节点后 Load 失败: %v", err)
	}
	if len(snap.Nodes) != 2 || !snap.Nodes[0].Deleted || snap.Nodes[0].Name != "香港 01" {
		t.Fatalf("删除节点后未保留历史名称: %+v", snap.Nodes)
	}
}
