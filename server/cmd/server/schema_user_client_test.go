package main

// H1/H2 的结构修复用例：
//   - 历史 API 订单只来自唯一对接方时，回填 users.api_client_id；
//     同一邮箱被多个对接方下过单（旧漏洞痕迹）时保持 0，双方都不放行。
//   - 仍在使用默认 admin123 哈希的管理员被标记 must_change_password。
//
// 与其它 schema 集成测试一样，MySQL 不可用时 Skip。

import (
	"fmt"
	"os"
	"testing"
)

func TestBackfillUserAPIClientOnlyUnambiguous(t *testing.T) {
	db := newRegionTestSchema(t, fmt.Sprintf("ch_user_client_%d", os.Getpid()))
	if err := ensureSchema(db); err != nil {
		t.Fatalf("ensureSchema 失败: %v", err)
	}

	// 1：只有对接方 7 的订单 → 回填 7
	// 2：对接方 7、8 都下过单 → 保持 0（不猜归属）
	// 3：没有 API 订单 → 保持 0
	legacyExec(t, db, "INSERT INTO users (id, email) VALUES (1, 'u1@example.com'), (2, 'u2@example.com'), (3, 'u3@example.com')")
	legacyExec(t, db, `INSERT INTO orders (order_no, user_id, api_client_id, amount, status)
		VALUES ('o1', 1, 7, 10.00, 'paid'),
		       ('o2', 2, 7, 10.00, 'paid'),
		       ('o3', 2, 8, 10.00, 'paid')`)

	if err := backfillUserAPIClient(db); err != nil {
		t.Fatalf("回填失败: %v", err)
	}

	if got := legacyCount(t, db, "SELECT api_client_id FROM users WHERE id = 1"); got != 7 {
		t.Fatalf("user 1 归属 = %d，期望 7", got)
	}
	if got := legacyCount(t, db, "SELECT api_client_id FROM users WHERE id = 2"); got != 0 {
		t.Fatalf("user 2 被多个对接方下过单，归属应保持 0，实际 %d", got)
	}
	if got := legacyCount(t, db, "SELECT api_client_id FROM users WHERE id = 3"); got != 0 {
		t.Fatalf("user 3 没有 API 订单，归属应保持 0，实际 %d", got)
	}

	// 幂等：再跑一次不改已有归属。
	if err := backfillUserAPIClient(db); err != nil {
		t.Fatalf("第二次回填失败: %v", err)
	}
	if got := legacyCount(t, db, "SELECT api_client_id FROM users WHERE id = 1"); got != 7 {
		t.Fatalf("第二次回填后 user 1 归属 = %d，期望仍为 7", got)
	}
}

func TestForceDefaultAdminPasswordChange(t *testing.T) {
	db := newRegionTestSchema(t, fmt.Sprintf("ch_admin_default_%d", os.Getpid()))
	if err := ensureSchema(db); err != nil {
		t.Fatalf("ensureSchema 失败: %v", err)
	}
	legacyExec(t, db, `CREATE TABLE admins (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		username varchar(255) NOT NULL,
		password varchar(255) NOT NULL,
		must_change_password tinyint(1) NOT NULL DEFAULT 0,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)
	legacyExec(t, db, `INSERT INTO admins (id, username, password) VALUES
		(1, 'admin', ?), (2, 'changed', '$2y$12$abcdefghijklmnopqrstuv')`, defaultAdminPasswordHash)

	if err := forceDefaultAdminPasswordChange(db); err != nil {
		t.Fatalf("标记默认管理员失败: %v", err)
	}
	if got := legacyCount(t, db, "SELECT must_change_password FROM admins WHERE id = 1"); got != 1 {
		t.Fatalf("默认口令管理员应被标记必须改密，实际 %d", got)
	}
	if got := legacyCount(t, db, "SELECT must_change_password FROM admins WHERE id = 2"); got != 0 {
		t.Fatalf("已改密管理员不应被标记，实际 %d", got)
	}
}
