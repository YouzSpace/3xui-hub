package task

// 套餐软删除后长周期套餐（如定制 12 个月）的月重置回归。
//
// 软删除只改 plans 的 deleted_at/is_active，用户行上的到期时间与每次重置时间都不动；
// 只要还有用户 plan_id 指向它，套餐行就不会被清理，后续每个月都要照常重置。
// 这个用例用 12 个月套餐连续跑 12 轮月重置，锁死「删了套餐后续月份就不重置」的回归。

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"controlhub-server/internal/collector"
)

func TestStd02MonthlyResetSoftDeletedPeriodPlanStaysStable(t *testing.T) {
	db := newStd02TaskDB(t, "plan_soft_delete_reset")
	ctx := context.Background()

	now := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	c, err := collector.New(collector.Options{
		DB:     db,
		AppKey: make([]byte, 32),
		Now:    func() time.Time { return now },
		Logf:   func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("构造 collector 失败: %v", err)
	}

	const monthlyTraffic = int64(107374182400) // 100G
	firstReset := now.AddDate(0, 0, -1)
	expiredAt := now.AddDate(0, 12, 2)
	mustExecTask(t, db, `INSERT INTO plans (id, name, price, reset_price, type, months, monthly_traffic,
		period_traffic, total_traffic, is_active, include_local, created_at, updated_at, deleted_at)
		VALUES (1, '定制12个月', 120.00, 0.00, 'period', 12, ?, 0, 0, 0, 1, ?, ?, ?)`,
		monthlyTraffic, now, now, now.Add(-time.Hour))
	mustExecTask(t, db, `INSERT INTO users (id, email, token, uuid, protocol, plan_id, traffic_limit, traffic_used,
		monthly_traffic_used, monthly_traffic_limit, next_traffic_reset_at, expired_at, enabled, created_at, updated_at)
		VALUES (1, 'u1@example.com', 't1', '11111111-1111-1111-1111-111111111111', 'vless', 1, ?, 0,
		?, ?, ?, ?, 1, NOW(), NOW())`,
		monthlyTraffic*12, int64(4096), monthlyTraffic, firstReset, expiredAt)

	nextReset := firstReset
	for i := 1; i <= 12; i++ {
		mustExecTask(t, db, `UPDATE users SET monthly_traffic_used = 4096 WHERE id = 1`)

		res, err := c.MonthlyReset(ctx)
		if err != nil {
			t.Fatalf("第 %d 轮月重置失败: %v", i, err)
		}
		if res.Reset != 1 {
			t.Fatalf("第 %d 轮重置用户数 = %d，期望 1", i, res.Reset)
		}
		if res.Errors != 0 {
			t.Fatalf("第 %d 轮重置失败用户数 = %d，期望 0", i, res.Errors)
		}

		var monthlyUsed int64
		var planID sql.NullInt64
		var dbNextReset sql.NullTime
		if err := db.QueryRow(`SELECT monthly_traffic_used, plan_id, next_traffic_reset_at
			FROM users WHERE id = 1`).Scan(&monthlyUsed, &planID, &dbNextReset); err != nil {
			t.Fatal(err)
		}
		if monthlyUsed != 0 {
			t.Fatalf("第 %d 轮月已用 = %d，必须清零", i, monthlyUsed)
		}
		if !planID.Valid || planID.Int64 != 1 {
			t.Fatalf("第 %d 轮用户套餐被改了: %v", i, planID)
		}
		if !dbNextReset.Valid {
			t.Fatalf("第 %d 轮 next_traffic_reset_at 被清空了", i)
		}
		wantNext := nextReset.AddDate(0, 0, 30)
		if !dbNextReset.Time.Equal(wantNext) {
			t.Fatalf("第 %d 轮 next_traffic_reset_at = %v，期望原值 +30 天 = %v", i, dbNextReset.Time, wantNext)
		}

		var planCount int
		if err := db.QueryRow(`SELECT COUNT(*) FROM plans WHERE id = 1 AND deleted_at IS NOT NULL`).
			Scan(&planCount); err != nil {
			t.Fatal(err)
		}
		if planCount != 1 {
			t.Fatalf("第 %d 轮后软删套餐行被清掉了，后续月份将无法重置", i)
		}

		nextReset = dbNextReset.Time
		now = nextReset.Add(time.Second)
	}

	// 12 轮之后用户仍挂着这个套餐（过期不清 plan_id），套餐行仍保留。
	var planID sql.NullInt64
	var expired sql.NullTime
	if err := db.QueryRow("SELECT plan_id, expired_at FROM users WHERE id = 1").Scan(&planID, &expired); err != nil {
		t.Fatal(err)
	}
	if !planID.Valid || planID.Int64 != 1 {
		t.Fatalf("12 轮重置后用户套餐被改了: %v", planID)
	}
	if !expired.Valid || !expired.Time.Equal(expiredAt) {
		t.Fatalf("expired_at 被月重置改动了: %v，期望 %v", expired, expiredAt)
	}
}

// TestStd02ExpirePendingPurgesSoftDeletedPlans：超时订单任务顺带的兜底清理。
// 每小时的订单过期任务会扫一遍软删套餐，把已经没有用户/待支付单引用的物理删掉；
// 仍有用户引用的不能删；--dry-run 不写库。
func TestStd02ExpirePendingPurgesSoftDeletedPlans(t *testing.T) {
	db := newStd02TaskDB(t, "plan_soft_delete_cleanup")
	ctx := context.Background()
	now := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	r := std02Runner(t, db, now, CommandDeps{})
	// pay_url / pay_expires_at 自 2026-12-25 起已写进 schema.sql（与 ensureSchema 对齐）；
	// 保留补列以模拟老库升级，重复列错误忽略。
	if _, err := db.Exec("ALTER TABLE orders ADD COLUMN pay_url varchar(2048) NULL, ADD COLUMN pay_expires_at datetime NULL"); err != nil &&
		!strings.Contains(err.Error(), "Duplicate column name") {
		t.Fatalf("补列失败: %v", err)
	}

	mustExecTask(t, db, `INSERT INTO plans (id, name, price, type, months, monthly_traffic, period_traffic,
		is_active, include_local, created_at, updated_at, deleted_at)
		VALUES (1, '无人引用的软删套餐', 10.00, 'period', 1, 1073741824, 1073741824, 0, 1, ?, ?, ?)`,
		now, now, now)
	mustExecTask(t, db, `INSERT INTO plans (id, name, price, type, months, monthly_traffic, period_traffic,
		is_active, include_local, created_at, updated_at, deleted_at)
		VALUES (2, '仍有用户的软删套餐', 10.00, 'period', 1, 1073741824, 1073741824, 0, 1, ?, ?, ?)`,
		now, now, now)
	mustExecTask(t, db, `INSERT INTO users (id, email, token, uuid, protocol, plan_id, enabled, created_at, updated_at)
		VALUES (1, 'u1@example.com', 'tok_plan_purge', '11111111-1111-1111-1111-111111111111', 'vless', 2, 1, ?, ?)`,
		now, now)

	if err := r.runOrderExpirePending(ctx, nil); err != nil {
		t.Fatalf("order:expire-pending 失败: %v", err)
	}
	if n := countRows(t, db, "SELECT COUNT(*) FROM plans WHERE id = 1"); n != 0 {
		t.Fatalf("无人引用的软删套餐应被清理，实际还剩 %d 行", n)
	}
	if n := countRows(t, db, "SELECT COUNT(*) FROM plans WHERE id = 2"); n != 1 {
		t.Fatal("仍有用户引用的软删套餐被误删了")
	}
	var planID sql.NullInt64
	if err := db.QueryRow("SELECT plan_id FROM users WHERE id = 1").Scan(&planID); err != nil {
		t.Fatal(err)
	}
	if !planID.Valid || planID.Int64 != 2 {
		t.Fatalf("用户套餐被清理任务改动了: %v", planID)
	}

	// dry-run：只预览，不删套餐。
	mustExecTask(t, db, `INSERT INTO plans (id, name, price, type, months, monthly_traffic, period_traffic,
		is_active, include_local, created_at, updated_at, deleted_at)
		VALUES (3, 'dry-run 套餐', 10.00, 'period', 1, 1073741824, 1073741824, 0, 1, ?, ?, ?)`,
		now, now, now)
	if err := r.runOrderExpirePending(ctx, map[string]string{"--dry-run": "1"}); err != nil {
		t.Fatalf("dry-run 失败: %v", err)
	}
	if n := countRows(t, db, "SELECT COUNT(*) FROM plans WHERE id = 3"); n != 1 {
		t.Fatal("dry-run 不该删除套餐")
	}
}
