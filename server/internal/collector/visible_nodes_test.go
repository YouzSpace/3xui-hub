package collector

import (
	"bytes"
	"context"
	"testing"
	"time"
)

const visibleNodesDDL = `
CREATE TABLE plans (
  id bigint unsigned NOT NULL,
  type varchar(16) NOT NULL DEFAULT 'period',
  plan_grants json DEFAULT NULL,
  region_ids json DEFAULT NULL,
  include_local tinyint(1) NOT NULL DEFAULT 1,
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE users (
  id bigint unsigned NOT NULL,
  uuid varchar(64) NOT NULL DEFAULT '',
  protocol varchar(16) NOT NULL DEFAULT 'vless',
  enabled tinyint(1) NOT NULL DEFAULT 1,
  traffic_disabled_at timestamp NULL DEFAULT NULL,
  expired_at timestamp NULL DEFAULT NULL,
  traffic_limit bigint NOT NULL DEFAULT 0,
  traffic_used bigint NOT NULL DEFAULT 0,
  monthly_traffic_used bigint NOT NULL DEFAULT 0,
  monthly_traffic_limit bigint NOT NULL DEFAULT 0,
  plan_id bigint unsigned DEFAULT NULL,
  email varchar(255) NOT NULL DEFAULT '',
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE regions (
  id bigint unsigned NOT NULL,
  strict tinyint(1) NOT NULL DEFAULT 0,
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE nodes (
  id bigint unsigned NOT NULL,
  region_id bigint unsigned DEFAULT NULL,
  dispatch_mode varchar(16) NOT NULL DEFAULT 'inherit',
  enabled tinyint(1) NOT NULL DEFAULT 1,
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE xray_inbounds (
  id bigint unsigned NOT NULL,
  node_id bigint unsigned NOT NULL,
  region_id bigint unsigned DEFAULT NULL,
  enabled tinyint(1) NOT NULL DEFAULT 1,
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE user_nodes (
  user_id bigint unsigned NOT NULL,
  node_id bigint unsigned NOT NULL,
  PRIMARY KEY (user_id, node_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE node_group_legacy (
  node_id bigint unsigned NOT NULL,
  user_id bigint unsigned NOT NULL,
  PRIMARY KEY (node_id, user_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
`

func TestPlanAndTargetInboundIDsRespectLifecycleAndMissingPlan(t *testing.T) {
	db := newRegion06Schema(t, "ch_region06_visible_nodes", visibleNodesDDL)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	col, err := New(Options{
		DB:     db,
		AppKey: bytes.Repeat([]byte("v"), 32),
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("构造 Collector 失败: %v", err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatalf("准备数据失败: %v\nSQL: %s", err, query)
		}
	}
	exec("INSERT INTO plans (id, type, include_local) VALUES (10, 'period', 1)")
	exec("INSERT INTO regions (id, strict) VALUES (1, 0)")
	exec("INSERT INTO nodes (id, region_id, dispatch_mode, enabled) VALUES (101, 1, 'inherit', 1), (102, 1, 'inherit', 0)")
	exec("INSERT INTO xray_inbounds (id, node_id, enabled) VALUES (201, 101, 1), (202, 102, 1)")
	exec(`INSERT INTO users
		(id, uuid, enabled, traffic_limit, traffic_used, monthly_traffic_used, monthly_traffic_limit, plan_id)
		VALUES (7, 'uuid-7', 1, 100, 0, 0, 0, 10)`)
	exec("INSERT INTO user_nodes (user_id, node_id) VALUES (7, 101), (7, 102)")

	ctx := context.Background()
	scopes := func() (plan, target map[int64]map[int64]bool) {
		t.Helper()
		p, err := col.PlanInboundIDs(ctx, 7)
		if err != nil {
			t.Fatalf("PlanInboundIDs: %v", err)
		}
		tg, err := col.TargetInboundIDs(ctx, 7)
		if err != nil {
			t.Fatalf("TargetInboundIDs: %v", err)
		}
		return p, tg
	}

	plan, target := scopes()
	if !plan[101][201] || !target[101][201] {
		t.Fatalf("正常用户应可见 101/201：plan=%v target=%v", plan, target)
	}
	if !plan[102][202] || target[102][202] {
		t.Fatalf("停用节点应进入旧范围但不进入目标：plan=%v target=%v", plan, target)
	}

	exec("UPDATE users SET expired_at = '2026-12-18 11:00:00' WHERE id = 7")
	plan, target = scopes()
	if !plan[101][201] || !plan[102][202] {
		t.Fatalf("抓旧范围不能因到期清空：plan=%v", plan)
	}
	if len(target) != 0 {
		t.Fatalf("到期用户目标必须为空：target=%v", target)
	}

	exec("UPDATE users SET expired_at = NULL, monthly_traffic_limit = 100, monthly_traffic_used = 100 WHERE id = 7")
	plan, target = scopes()
	if !plan[101][201] || !plan[102][202] || len(target) != 0 {
		t.Fatalf("超量用户应保留旧范围但清空目标：plan=%v target=%v", plan, target)
	}

	exec("UPDATE users SET monthly_traffic_used = 0, enabled = 0 WHERE id = 7")
	plan, target = scopes()
	if !plan[101][201] || !plan[102][202] || len(target) != 0 {
		t.Fatalf("停用用户应保留旧范围但清空目标：plan=%v target=%v", plan, target)
	}

	exec("UPDATE users SET enabled = 1, plan_id = 999 WHERE id = 7")
	plan, target = scopes()
	if len(plan) != 0 || len(target) != 0 {
		t.Fatalf("悬空套餐不能退化成不限节点：plan=%v target=%v", plan, target)
	}
}
