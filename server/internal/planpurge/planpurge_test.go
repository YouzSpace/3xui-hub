package planpurge

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"

	_ "github.com/go-sql-driver/mysql"
)

// 套餐清理的集成测试：真连 MySQL，独立库 ch_planpurge_*。
//
// 要证明的是：
//  1. 已软删除且无人引用 → 物理删除套餐行；
//  2. 历史订单保留（plan_id 置空 + 套餐名快照），不会被 ON DELETE CASCADE 带走；
//  3. 过期用户 / 已软删账号只要还挂着 plan_id 也算引用，套餐不能删；
//  4. 没软删除的套餐不删。

var purgeTestDDL = []string{
	`CREATE TABLE plans (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		name varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
		deleted_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE users (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		plan_id bigint unsigned DEFAULT NULL,
		expired_at datetime DEFAULT NULL,
		deleted_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id),
		KEY users_plan_id_foreign (plan_id),
		CONSTRAINT users_plan_id_foreign FOREIGN KEY (plan_id) REFERENCES plans (id) ON DELETE SET NULL
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE orders (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		user_id bigint unsigned NOT NULL,
		plan_id bigint unsigned DEFAULT NULL,
		plan_name_snapshot varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
		status varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'pending',
		PRIMARY KEY (id),
		KEY orders_plan_id_foreign (plan_id),
		CONSTRAINT orders_plan_id_foreign FOREIGN KEY (plan_id) REFERENCES plans (id) ON DELETE CASCADE
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
}

func newPurgeTestDB(t *testing.T, caseName string) *sql.DB {
	t.Helper()
	dsn := os.Getenv("PLANPURGE_MYSQL_DSN")
	if dsn == "" {
		dsn = "root:@tcp(127.0.0.1:3306)/?timeout=3s"
	}
	schema := fmt.Sprintf("ch_planpurge_%s_%d", caseName, os.Getpid())

	admin, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Skipf("打不开 MySQL（%v），跳过套餐清理集成测试", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("连不上 MySQL（%v），跳过套餐清理集成测试", err)
	}
	t.Cleanup(func() { admin.Close() })

	for _, q := range []string{
		"DROP DATABASE IF EXISTS `" + schema + "`",
		"CREATE DATABASE `" + schema + "` DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci",
	} {
		if _, err := admin.Exec(q); err != nil {
			t.Fatalf("准备测试库失败（%q）: %v", q, err)
		}
	}
	t.Cleanup(func() {
		a, err := sql.Open("mysql", dsn)
		if err != nil {
			return
		}
		defer a.Close()
		_, _ = a.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
	})

	slash := strings.LastIndex(dsn, "/")
	dbDSN := dsn[:slash+1] + schema + "?charset=utf8mb4&collation=utf8mb4_unicode_ci&parseTime=true&loc=UTC&timeout=3s"
	db, err := sql.Open("mysql", dbDSN)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	db.SetMaxOpenConns(4)
	t.Cleanup(func() { db.Close() })

	for _, ddl := range purgeTestDDL {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("建表失败: %v\nSQL: %s", err, ddl)
		}
	}
	return db
}

func purgeMustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("执行失败: %v\nSQL: %s", err, query)
	}
}

func TestPurgeIfUnusedDeletesPlanAndSnapshotsOrders(t *testing.T) {
	db := newPurgeTestDB(t, "delete")
	ctx := context.Background()

	purgeMustExec(t, db, `INSERT INTO plans (id, name, deleted_at) VALUES (1, '定制12个月', NOW())`)
	purgeMustExec(t, db, `INSERT INTO orders (id, user_id, plan_id, status) VALUES (1, 9, 1, 'paid')`)

	deleted, err := PurgeIfUnused(ctx, db, 1)
	if err != nil {
		t.Fatalf("PurgeIfUnused 失败: %v", err)
	}
	if !deleted {
		t.Fatal("套餐已软删除且无人引用，应被物理删除")
	}

	var planCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM plans WHERE id = 1").Scan(&planCount); err != nil {
		t.Fatal(err)
	}
	if planCount != 0 {
		t.Fatalf("套餐行仍在，期望 0 行")
	}

	var planID sql.NullInt64
	var snapshot sql.NullString
	if err := db.QueryRow("SELECT plan_id, plan_name_snapshot FROM orders WHERE id = 1").
		Scan(&planID, &snapshot); err != nil {
		t.Fatalf("历史订单被连带删除了: %v", err)
	}
	if planID.Valid {
		t.Fatalf("订单 plan_id 应置空，实际 %d", planID.Int64)
	}
	if !snapshot.Valid || snapshot.String != "定制12个月" {
		t.Fatalf("订单套餐名快照 = %v，期望「定制12个月」", snapshot)
	}

	// 再调一次：套餐已不在，幂等返回未删除。
	deleted, err = PurgeIfUnused(ctx, db, 1)
	if err != nil {
		t.Fatalf("重复 PurgeIfUnused 失败: %v", err)
	}
	if deleted {
		t.Fatal("已经删掉的套餐不该再返回 deleted=true")
	}
}

func TestPurgeIfUnusedKeepsPlanWhileExpiredOrDeletedUsersReference(t *testing.T) {
	db := newPurgeTestDB(t, "refs")
	ctx := context.Background()

	purgeMustExec(t, db, `INSERT INTO plans (id, name, deleted_at) VALUES (1, '定制3个月', NOW())`)
	// 过期用户仍算引用（控制台还要展示「XX 套餐已过期」）。
	purgeMustExec(t, db,
		`INSERT INTO users (id, plan_id, expired_at) VALUES (1, 1, '2026-01-01 00:00:00')`)
	// 已软删账号的 plan_id 也还挂着，同样算引用。
	purgeMustExec(t, db,
		`INSERT INTO users (id, plan_id, deleted_at) VALUES (2, 1, NOW())`)
	purgeMustExec(t, db, `INSERT INTO orders (id, user_id, plan_id, status) VALUES (1, 1, 1, 'paid')`)

	deleted, err := PurgeIfUnused(ctx, db, 1)
	if err != nil {
		t.Fatalf("PurgeIfUnused 失败: %v", err)
	}
	if deleted {
		t.Fatal("还有过期/软删用户引用套餐时，不能删除")
	}
	var planCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM plans WHERE id = 1").Scan(&planCount); err != nil {
		t.Fatal(err)
	}
	if planCount != 1 {
		t.Fatalf("套餐行数 = %d，期望 1", planCount)
	}
	var orderPlanID sql.NullInt64
	var snapshot sql.NullString
	if err := db.QueryRow("SELECT plan_id, plan_name_snapshot FROM orders WHERE id = 1").
		Scan(&orderPlanID, &snapshot); err != nil {
		t.Fatal(err)
	}
	if !orderPlanID.Valid || orderPlanID.Int64 != 1 || snapshot.Valid {
		t.Fatalf("套餐未删除时订单不该被改动：plan_id=%v snapshot=%v", orderPlanID, snapshot)
	}

	// 全部用户都切换/解绑后，再清理就应删除。
	purgeMustExec(t, db, `UPDATE users SET plan_id = NULL`)
	deleted, err = PurgeIfUnused(ctx, db, 1)
	if err != nil {
		t.Fatalf("无人引用后 PurgeIfUnused 失败: %v", err)
	}
	if !deleted {
		t.Fatal("最后一个用户离开后应物理删除套餐")
	}
	if err := db.QueryRow("SELECT plan_id, plan_name_snapshot FROM orders WHERE id = 1").
		Scan(&orderPlanID, &snapshot); err != nil {
		t.Fatalf("历史订单应保留: %v", err)
	}
	if orderPlanID.Valid || !snapshot.Valid || snapshot.String != "定制3个月" {
		t.Fatalf("删除后订单应有快照且 plan_id 为空：plan_id=%v snapshot=%v", orderPlanID, snapshot)
	}
}

func TestPurgeIfUnusedIgnoresNotDeletedPlan(t *testing.T) {
	db := newPurgeTestDB(t, "active")
	ctx := context.Background()

	purgeMustExec(t, db, `INSERT INTO plans (id, name, deleted_at) VALUES (1, '在售套餐', NULL)`)
	deleted, err := PurgeIfUnused(ctx, db, 1)
	if err != nil {
		t.Fatalf("PurgeIfUnused 失败: %v", err)
	}
	if deleted {
		t.Fatal("未软删除的套餐不能被清理")
	}
	var planCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM plans WHERE id = 1").Scan(&planCount); err != nil {
		t.Fatal(err)
	}
	if planCount != 1 {
		t.Fatalf("未软删除套餐被删了，剩余 %d 行", planCount)
	}

	purgeMustExec(t, db, `UPDATE plans SET deleted_at = NOW() WHERE id = 1`)
	deleted, err = PurgeIfUnused(ctx, db, 1)
	if err != nil {
		t.Fatalf("软删后 PurgeIfUnused 失败: %v", err)
	}
	if !deleted {
		t.Fatal("软删除且无人引用后应清理")
	}
}

func TestPurgeIfUnusedWaitsForPendingOrders(t *testing.T) {
	db := newPurgeTestDB(t, "pending")
	ctx := context.Background()

	purgeMustExec(t, db, `INSERT INTO plans (id, name, deleted_at) VALUES (1, '待支付套餐', NOW())`)
	purgeMustExec(t, db,
		`INSERT INTO orders (id, user_id, plan_id, status) VALUES (1, 9, 1, 'pending')`)

	deleted, err := PurgeIfUnused(ctx, db, 1)
	if err != nil {
		t.Fatalf("PurgeIfUnused 失败: %v", err)
	}
	if deleted {
		t.Fatal("还有 pending 订单引用时不能删套餐（否则支付后无法开通）")
	}

	// 订单过期后：不再算引用，可以删；订单保留并写入快照。
	purgeMustExec(t, db, `UPDATE orders SET status = 'expired' WHERE id = 1`)
	deleted, err = PurgeIfUnused(ctx, db, 1)
	if err != nil {
		t.Fatalf("pending 订单过期后 PurgeIfUnused 失败: %v", err)
	}
	if !deleted {
		t.Fatal("pending 订单过期后应清理已软删除且无人引用的套餐")
	}
	var orderPlanID sql.NullInt64
	var snapshot sql.NullString
	if err := db.QueryRow("SELECT plan_id, plan_name_snapshot FROM orders WHERE id = 1").
		Scan(&orderPlanID, &snapshot); err != nil {
		t.Fatalf("历史订单应保留: %v", err)
	}
	if orderPlanID.Valid || !snapshot.Valid || snapshot.String != "待支付套餐" {
		t.Fatalf("订单快照不对：plan_id=%v snapshot=%v", orderPlanID, snapshot)
	}
}
