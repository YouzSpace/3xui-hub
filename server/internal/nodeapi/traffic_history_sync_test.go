package nodeapi

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

const trafficHistorySyncDDL = `
CREATE TABLE users (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  email varchar(255) DEFAULT NULL,
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE nodes (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  name varchar(255) NOT NULL DEFAULT '',
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE user_traffic_hourly (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  user_id bigint unsigned NOT NULL,
  node_id bigint unsigned NOT NULL,
  hour_start datetime NOT NULL,
  up_delta bigint unsigned NOT NULL DEFAULT 0,
  down_delta bigint unsigned NOT NULL DEFAULT 0,
  weighted_delta bigint unsigned NOT NULL DEFAULT 0,
  created_at timestamp NULL DEFAULT CURRENT_TIMESTAMP,
  updated_at timestamp NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY (id),
  UNIQUE KEY user_traffic_hourly_unique (user_id,node_id,hour_start)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE user_traffic_daily (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  user_id bigint unsigned NOT NULL,
  node_id bigint unsigned NOT NULL,
  date date NOT NULL,
  up_delta bigint unsigned NOT NULL DEFAULT 0,
  down_delta bigint unsigned NOT NULL DEFAULT 0,
  weighted_delta bigint unsigned NOT NULL DEFAULT 0,
  created_at timestamp NULL DEFAULT CURRENT_TIMESTAMP,
  updated_at timestamp NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY (id),
  UNIQUE KEY user_traffic_daily_unique (user_id,node_id,date)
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
  created_at timestamp NOT NULL,
  updated_at timestamp NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_history (user_id,node_id,date)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
`

func newTrafficHistorySyncDB(t *testing.T, caseName string) *sql.DB {
	t.Helper()
	admin, err := sql.Open("mysql", region02TestDSN())
	if err != nil {
		t.Skipf("打不开 MySQL（%v），跳过流量历史落账集成测试", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("连不上 MySQL（%v），跳过流量历史落账集成测试", err)
	}
	t.Cleanup(func() { admin.Close() })

	schema := fmt.Sprintf("ch_history_sync_%s_%d", caseName, os.Getpid())
	if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + schema + "`"); err != nil {
		t.Fatalf("清理测试库失败: %v", err)
	}
	if _, err := admin.Exec("CREATE DATABASE `" + schema + "` DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci"); err != nil {
		t.Fatalf("建测试库失败: %v", err)
	}
	t.Cleanup(func() {
		again, err := sql.Open("mysql", region02TestDSN())
		if err != nil {
			return
		}
		defer again.Close()
		_, _ = again.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
	})
	db, err := sql.Open("mysql", region02WithSchema(region02TestDSN(), schema))
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	for _, stmt := range strings.Split(trafficHistorySyncDDL, ";\n") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("建表失败: %v\nSQL: %s", err, stmt)
		}
	}
	return db
}

func recordTrafficTx(t *testing.T, db *sql.DB, nodeID int64, deltas map[int64]Delta, now time.Time) error {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("开启事务失败: %v", err)
	}
	if err := recordUserTraffic(context.Background(), tx, nodeID, deltas, now); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("提交事务失败: %v", err)
	}
	return nil
}

func TestRecordUserTrafficHistoryCrossDayAccumulatesAndSurvivesNodeDelete(t *testing.T) {
	t.Setenv("PANEL_BUSINESS_TIMEZONE", "")
	db := newTrafficHistorySyncDB(t, "roll")
	if _, err := db.Exec("INSERT INTO users (id,email) VALUES (10,'u10@example.com')"); err != nil {
		t.Fatalf("造用户失败: %v", err)
	}
	if _, err := db.Exec("INSERT INTO nodes (id,name) VALUES (21,'HK-01')"); err != nil {
		t.Fatalf("造节点失败: %v", err)
	}
	deltas := map[int64]Delta{10: {Up: 10, Down: 20, Weighted: 25}}
	beforeMidnight := time.Date(2026, 12, 30, 15, 59, 59, 0, time.UTC)
	afterMidnight := time.Date(2026, 12, 30, 16, 0, 0, 0, time.UTC)
	if err := recordTrafficTx(t, db, 21, deltas, beforeMidnight); err != nil {
		t.Fatalf("跨日前写入失败: %v", err)
	}
	if err := recordTrafficTx(t, db, 21, map[int64]Delta{10: {Up: 1, Down: 2, Weighted: 3}}, afterMidnight); err != nil {
		t.Fatalf("跨日后写入失败: %v", err)
	}
	if err := recordTrafficTx(t, db, 21, map[int64]Delta{10: {Up: 4, Down: 5, Weighted: 6}}, afterMidnight.Add(5*time.Minute)); err != nil {
		t.Fatalf("同日累加写入失败: %v", err)
	}

	rows, err := db.Query(`SELECT DATE_FORMAT(date,'%Y-%m-%d'), up_delta, down_delta, weighted_delta,
		user_name, node_name FROM user_traffic_daily_history ORDER BY date`)
	if err != nil {
		t.Fatalf("查询历史失败: %v", err)
	}
	defer rows.Close()
	type row struct {
		date               string
		up, down, weighted int64
		userName, nodeName string
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.date, &r.up, &r.down, &r.weighted, &r.userName, &r.nodeName); err != nil {
			t.Fatalf("扫描历史失败: %v", err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("遍历历史失败: %v", err)
	}
	if len(got) != 2 || got[0].date != "2026-12-30" || got[1].date != "2026-12-31" {
		t.Fatalf("北京时间跨日错误: %+v", got)
	}
	if got[0].up != 10 || got[0].down != 20 || got[0].weighted != 25 {
		t.Fatalf("12-30 增量错误: %+v", got[0])
	}
	if got[1].up != 5 || got[1].down != 7 || got[1].weighted != 9 {
		t.Fatalf("12-31 同日累加错误: %+v", got[1])
	}
	if got[0].userName != "u10@example.com" || got[0].nodeName != "HK-01" {
		t.Fatalf("名称快照错误: %+v", got[0])
	}

	if _, err := db.Exec("DELETE FROM nodes WHERE id=21"); err != nil {
		t.Fatalf("删除节点失败: %v", err)
	}
	var count int
	var nodeName string
	if err := db.QueryRow("SELECT COUNT(*), MAX(node_name) FROM user_traffic_daily_history WHERE user_id=10").Scan(&count, &nodeName); err != nil {
		t.Fatalf("删节点后查询历史失败: %v", err)
	}
	if count != 2 || nodeName != "HK-01" {
		t.Fatalf("删节点后历史应保留旧节点名: count=%d name=%q", count, nodeName)
	}
}

func TestRecordUserTrafficRollsBackAllTablesWhenHistoryWriteFails(t *testing.T) {
	t.Setenv("PANEL_BUSINESS_TIMEZONE", "")
	db := newTrafficHistorySyncDB(t, "rollback")
	if _, err := db.Exec("INSERT INTO users (id,email) VALUES (10,'u10@example.com')"); err != nil {
		t.Fatalf("造用户失败: %v", err)
	}
	if _, err := db.Exec("INSERT INTO nodes (id,name) VALUES (21,'HK-01')"); err != nil {
		t.Fatalf("造节点失败: %v", err)
	}
	if _, err := db.Exec("DROP TABLE user_traffic_daily_history"); err != nil {
		t.Fatalf("移除历史表失败: %v", err)
	}
	err := recordTrafficTx(t, db, 21, map[int64]Delta{10: {Up: 1, Down: 2, Weighted: 3}},
		time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	if err == nil {
		t.Fatal("历史表不可写时记录应失败并回滚")
	}
	for _, table := range []string{"user_traffic_hourly", "user_traffic_daily"} {
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
			t.Fatalf("查询 %s 失败: %v", table, err)
		}
		if n != 0 {
			t.Fatalf("历史写入失败后 %s 仍有 %d 行，事务未整体回滚", table, n)
		}
	}
}
