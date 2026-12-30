package main

import (
	"fmt"
	"os"
	"testing"
	"time"
)

func TestBackfillTrafficHistoryIsIdempotentAndWindowed(t *testing.T) {
	t.Setenv("PANEL_BUSINESS_TIMEZONE", "")
	db := newRegionTestSchema(t, fmt.Sprintf("ch_traffic_history_backfill_%d", os.Getpid()))
	for _, stmt := range []string{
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
			UNIQUE KEY uk_daily (user_id,node_id,date)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		`CREATE TABLE user_traffic_daily_history (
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
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("建表失败: %v", err)
		}
	}
	if _, err := db.Exec("INSERT INTO users (id,email,enabled) VALUES (7,'u7@example.com',1)"); err != nil {
		t.Fatalf("造用户失败: %v", err)
	}
	if _, err := db.Exec("INSERT INTO nodes (id,name,host) VALUES (8,'HK-01','127.0.0.1')"); err != nil {
		t.Fatalf("造节点失败: %v", err)
	}
	const ins = `INSERT INTO user_traffic_daily
		(user_id,node_id,date,up_delta,down_delta,weighted_delta,created_at,updated_at)
		VALUES (?,?,?,?,?,?,NOW(),NOW())`
	if _, err := db.Exec(ins, 7, 8, "2026-12-01", 10, 20, 30); err != nil {
		t.Fatalf("造窗口内流水失败: %v", err)
	}
	if _, err := db.Exec(ins, 7, 8, "2026-11-30", 99, 99, 99); err != nil {
		t.Fatalf("造窗口外流水失败: %v", err)
	}

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	loc := time.FixedZone("CST", 8*3600)
	for i := 0; i < 2; i++ {
		if err := backfillTrafficHistory(db, now, loc, 30); err != nil {
			t.Fatalf("第 %d 次回填失败: %v", i+1, err)
		}
	}
	var count int
	var up, down, weighted int64
	var userName, nodeName string
	if err := db.QueryRow(`SELECT COUNT(*), SUM(up_delta), SUM(down_delta), SUM(weighted_delta),
		MAX(user_name), MAX(node_name) FROM user_traffic_daily_history`).
		Scan(&count, &up, &down, &weighted, &userName, &nodeName); err != nil {
		t.Fatalf("读回填结果失败: %v", err)
	}
	if count != 1 || up != 10 || down != 20 || weighted != 30 {
		t.Fatalf("回填结果 count=%d up=%d down=%d weighted=%d，期望 1/10/20/30", count, up, down, weighted)
	}
	if userName != "u7@example.com" || nodeName != "HK-01" {
		t.Fatalf("名称快照错误: user=%q node=%q", userName, nodeName)
	}

	// 节点删除后重试迁移不能用 NULL 覆盖已有名称；源值变化时应覆盖为源值而不是累加。
	if _, err := db.Exec("UPDATE user_traffic_daily SET weighted_delta=40 WHERE user_id=7 AND date='2026-12-01'"); err != nil {
		t.Fatalf("更新源流水失败: %v", err)
	}
	if _, err := db.Exec("DELETE FROM nodes WHERE id=8"); err != nil {
		t.Fatalf("删除节点失败: %v", err)
	}
	if err := backfillTrafficHistory(db, now, loc, 30); err != nil {
		t.Fatalf("节点删除后重试回填失败: %v", err)
	}
	var historyCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM user_traffic_daily_history`).Scan(&historyCount); err != nil {
		t.Fatalf("重试后计数失败: %v", err)
	}
	if historyCount != 1 {
		t.Fatalf("重试后应仍为 1 行，实际 %d", historyCount)
	}
	if err := db.QueryRow(`SELECT weighted_delta, node_name FROM user_traffic_daily_history`).Scan(&weighted, &nodeName); err != nil {
		t.Fatalf("重试后读取失败: %v", err)
	}
	if weighted != 40 || nodeName != "HK-01" {
		t.Fatalf("重试覆盖错误: weighted=%d node_name=%q，期望 40/HK-01", weighted, nodeName)
	}
}
