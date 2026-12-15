package main

// ensureSchema 的 2FA 脏数据修正：开关开着但密钥为空的老账号升级后必须被关闭 2FA，
// 否则新登录逻辑会把这些账号永久锁在门外。幂等：连跑两次不报错、不动正常账号。

import (
	"testing"
)

func TestEnsureSchemaDisables2FAWithoutSecret(t *testing.T) {
	db := newRegionTestSchema(t, "ch_2fa_dirty_fix")
	if _, err := db.Exec(`CREATE TABLE admins (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		username varchar(255) NOT NULL,
		password varchar(255) NOT NULL,
		google2fa_secret varchar(255) DEFAULT NULL,
		google2fa_enabled tinyint(1) NOT NULL DEFAULT 0,
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`); err != nil {
		t.Fatalf("建 admins 表失败: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO admins (username, password, google2fa_secret, google2fa_enabled) VALUES
		('dirty_null', 'x', NULL, 1),
		('dirty_empty', 'x', '', 1),
		('clean_on', 'x', 'JBSWY3DPEHPK3PXP', 1),
		('clean_off', 'x', NULL, 0)`); err != nil {
		t.Fatalf("插测试数据失败: %v", err)
	}

	for i := 1; i <= 2; i++ {
		if err := ensureSchema(db); err != nil {
			t.Fatalf("第 %d 次 ensureSchema 失败: %v", i, err)
		}
	}

	enabled := func(username string) int {
		var v int
		if err := db.QueryRow("SELECT google2fa_enabled FROM admins WHERE username = ?", username).Scan(&v); err != nil {
			t.Fatalf("查 %s 失败: %v", username, err)
		}
		return v
	}
	if enabled("dirty_null") != 0 || enabled("dirty_empty") != 0 {
		t.Fatalf("密钥为空的脏账号应关闭 2FA，实际 dirty_null=%d dirty_empty=%d",
			enabled("dirty_null"), enabled("dirty_empty"))
	}
	if enabled("clean_on") != 1 {
		t.Fatal("密钥正常的账号不应被改动")
	}
	if enabled("clean_off") != 0 {
		t.Fatal("本就关闭的账号不应被改动")
	}
}
