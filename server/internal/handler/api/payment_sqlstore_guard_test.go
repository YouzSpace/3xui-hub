package api

// 支付订单存储层幂等回归（pay2a）：真连 MySQL，独立库 ch_region04_*，自建自删。
//
//  1. UpdateOrderStatus 只允许从 pending 流转（WHERE status = ?），重复/并发调用不会
//     把已处理订单改回别的状态；变异靶子：去掉 AND status = ?。
//  2. AddResetTraffic 按订单幂等（orders.reset_traffic_applied 条件标记 + 同事务加流量），
//     同一订单重复调用只加一次流量；变异靶子：去掉 AND reset_traffic_applied = 0。

import (
	"context"
	"database/sql"
	"testing"
)

var pay2aAPIDDL = []string{
	`CREATE TABLE orders (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		order_no varchar(32) NOT NULL DEFAULT '',
		user_id bigint unsigned NOT NULL DEFAULT 0,
		order_type varchar(16) NOT NULL DEFAULT 'plan',
		plan_id bigint unsigned DEFAULT NULL,
		amount decimal(10,2) NOT NULL DEFAULT 0.00,
		original_amount decimal(10,2) DEFAULT NULL,
		discount_code_id bigint unsigned DEFAULT NULL,
		discount_amount decimal(10,2) DEFAULT NULL,
		status varchar(16) NOT NULL DEFAULT 'pending',
		payment_config_id bigint unsigned DEFAULT NULL,
		trade_no varchar(64) DEFAULT NULL,
		paid_at timestamp NULL DEFAULT NULL,
		pay_ip varchar(45) DEFAULT NULL,
		pay_url varchar(2048) DEFAULT NULL,
		pay_expires_at datetime DEFAULT NULL,
		reset_traffic_applied int NOT NULL DEFAULT 0,
		created_at timestamp NULL DEFAULT NULL,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE users (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		traffic_limit bigint NOT NULL DEFAULT 0,
		monthly_traffic_used bigint NOT NULL DEFAULT 0,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
}

func newPay2aAPIDB(t *testing.T, caseName string) *sql.DB {
	t.Helper()
	dsn := region04DSN()
	admin, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Skipf("打不开 MySQL（%v），跳过", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("连不上 MySQL（%v），跳过", err)
	}
	t.Cleanup(func() { admin.Close() })

	schema := region04Schema("pay2a_" + caseName)
	if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + schema + "`"); err != nil {
		t.Fatalf("清理旧测试库失败: %v", err)
	}
	if _, err := admin.Exec("CREATE DATABASE `" + schema + "` DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci"); err != nil {
		t.Fatalf("建测试库失败: %v", err)
	}
	t.Cleanup(func() {
		a, err := sql.Open("mysql", dsn)
		if err != nil {
			return
		}
		defer a.Close()
		_, _ = a.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
	})

	db, err := sql.Open("mysql", region04WithSchema(dsn, schema)+"&parseTime=true&loc=UTC")
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Ping(); err != nil {
		t.Fatalf("测试库 ping 失败: %v", err)
	}
	for _, stmt := range pay2aAPIDDL {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("建表失败: %v\nSQL: %s", err, stmt)
		}
	}
	return db
}

// TestUpdateOrderStatusOnlyFromPending：pending→expired 生效；之后再来一次流转不得
// 把 expired 改成别的状态（旧状态条件把它挡在门外，RowsAffected=0 视为幂等成功）。
func TestUpdateOrderStatusOnlyFromPending(t *testing.T) {
	db := newPay2aAPIDB(t, "order_status")
	if _, err := db.Exec(`INSERT INTO orders (id, status, pay_url) VALUES (1, 'pending', 'https://pay.example/1')`); err != nil {
		t.Fatalf("造订单失败: %v", err)
	}
	store := NewPaymentSQLStore(db)

	if err := store.UpdateOrderStatus(context.Background(), 1, "expired"); err != nil {
		t.Fatalf("pending→expired 失败: %v", err)
	}
	var status string
	var payURL sql.NullString
	if err := db.QueryRow("SELECT status, pay_url FROM orders WHERE id = 1").Scan(&status, &payURL); err != nil {
		t.Fatalf("查订单失败: %v", err)
	}
	if status != "expired" || payURL.Valid {
		t.Fatalf("过期后应 status=expired 且 pay_url 清空，实际 status=%s pay_url=%v", status, payURL)
	}

	// 已 expired 的订单不能被再次流转（旧代码无状态条件会把状态改回 failed）。
	if err := store.UpdateOrderStatus(context.Background(), 1, "failed"); err != nil {
		t.Fatalf("对已处理订单重复流转应幂等返回 nil，实际: %v", err)
	}
	if err := db.QueryRow("SELECT status FROM orders WHERE id = 1").Scan(&status); err != nil {
		t.Fatalf("查订单失败: %v", err)
	}
	if status != "expired" {
		t.Fatalf("已 expired 的订单被改成了 %s（状态条件没生效）", status)
	}

	// paid 订单同样不可被流转成 expired。
	if _, err := db.Exec(`INSERT INTO orders (id, status, pay_url) VALUES (2, 'paid', 'https://pay.example/2')`); err != nil {
		t.Fatalf("造已支付订单失败: %v", err)
	}
	if err := store.UpdateOrderStatus(context.Background(), 2, "expired"); err != nil {
		t.Fatalf("对 paid 订单流转应幂等返回 nil，实际: %v", err)
	}
	if err := db.QueryRow("SELECT status FROM orders WHERE id = 2").Scan(&status); err != nil {
		t.Fatalf("查订单失败: %v", err)
	}
	if status != "paid" {
		t.Fatalf("已支付订单被改成了 %s（状态条件没生效）", status)
	}
}

// TestAddResetTrafficIdempotentPerOrder：同一重置订单重复/并发调用只加一次流量，
// 第二次为无副作用成功的空操作。
func TestAddResetTrafficIdempotentPerOrder(t *testing.T) {
	db := newPay2aAPIDB(t, "reset_traffic")
	if _, err := db.Exec(`INSERT INTO users (id, traffic_limit, monthly_traffic_used) VALUES (7, 100, 55)`); err != nil {
		t.Fatalf("造用户失败: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO orders (id, user_id, order_no, status) VALUES (10, 7, 'RST1', 'paid')`); err != nil {
		t.Fatalf("造重置订单失败: %v", err)
	}
	store := NewPaymentSQLStore(db)

	if err := store.AddResetTraffic(context.Background(), 10, 7, 50); err != nil {
		t.Fatalf("第一次加流量失败: %v", err)
	}
	if err := store.AddResetTraffic(context.Background(), 10, 7, 50); err != nil {
		t.Fatalf("重复调用应幂等返回 nil，实际: %v", err)
	}

	var limit, used, applied int64
	if err := db.QueryRow("SELECT traffic_limit, monthly_traffic_used FROM users WHERE id = 7").
		Scan(&limit, &used); err != nil {
		t.Fatalf("查用户失败: %v", err)
	}
	if err := db.QueryRow("SELECT reset_traffic_applied FROM orders WHERE id = 10").Scan(&applied); err != nil {
		t.Fatalf("查订单标记失败: %v", err)
	}
	if limit != 150 {
		t.Fatalf("同一订单加两次流量后 traffic_limit = %d，期望 150（只该加一次）", limit)
	}
	if used != 0 {
		t.Fatalf("月用量应清零，实际 %d", used)
	}
	if applied != 1 {
		t.Fatalf("reset_traffic_applied = %d，期望 1", applied)
	}

	// 另一笔重置订单是独立的一次加流量，不受上一单标记影响。
	if _, err := db.Exec(`INSERT INTO orders (id, user_id, order_no, status) VALUES (11, 7, 'RST2', 'paid')`); err != nil {
		t.Fatalf("造第二笔重置订单失败: %v", err)
	}
	if err := store.AddResetTraffic(context.Background(), 11, 7, 50); err != nil {
		t.Fatalf("第二笔订单加流量失败: %v", err)
	}
	if err := db.QueryRow("SELECT traffic_limit FROM users WHERE id = 7").Scan(&limit); err != nil {
		t.Fatalf("查用户失败: %v", err)
	}
	if limit != 200 {
		t.Fatalf("另一笔订单应能正常加流量，traffic_limit = %d，期望 200", limit)
	}
}
