package main

import (
	"database/sql"
	"fmt"
	"os"
	"testing"
)

// TestEnsureSchemaUpgradeAddsTutorialIconAndKeepsData 复现老用户升级到带文档中心
// 版本的过程：旧库已有 tutorials 表和数据但没有 icon 列。启动 ensureSchema 后：
//  1. 自动补 icon 列，旧文档标题 / 分类 / 正文一字不变；
//  2. 一次性数据迁移只记录一次，重复启动不重跑、不改首次执行时间；
//  3. 整个升级过程幂等，无需任何手工 SQL。
func TestEnsureSchemaUpgradeAddsTutorialIconAndKeepsData(t *testing.T) {
	db := newRegionTestSchema(t, fmt.Sprintf("ch_upgrade_tutorial_icon_%d", os.Getpid()))
	if _, err := db.Exec(`CREATE TABLE tutorials (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		title varchar(255) NOT NULL,
		category varchar(255) NOT NULL DEFAULT '默认',
		content longtext NOT NULL,
		sort int NOT NULL DEFAULT 0,
		enabled tinyint(1) NOT NULL DEFAULT 1,
		created_at timestamp NULL DEFAULT NULL,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`); err != nil {
		t.Fatalf("建旧版 tutorials 表失败: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO tutorials (id, title, category, content, sort)
		VALUES (1, '旧文档', '常见问题解答', '# 旧内容', 10)`); err != nil {
		t.Fatalf("写旧文档失败: %v", err)
	}

	if err := ensureSchema(db); err != nil {
		t.Fatalf("第一次 ensureSchema 失败: %v", err)
	}
	firstApplied := scalarString(t, db, "SELECT applied_at FROM data_migrations WHERE name = '20261213_cleanup_node_group_legacy'")
	if err := ensureSchema(db); err != nil {
		t.Fatalf("第二次 ensureSchema 失败（升级不幂等）: %v", err)
	}
	if got := scalarString(t, db, "SELECT applied_at FROM data_migrations WHERE name = '20261213_cleanup_node_group_legacy'"); got != firstApplied {
		t.Fatalf("重复启动改写了数据迁移 applied_at：%q -> %q", firstApplied, got)
	}

	if n := countOf(t, db, "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'tutorials' AND COLUMN_NAME = 'icon'"); n != 1 {
		t.Fatalf("升级后 tutorials.icon 列数量 = %d，期望 1", n)
	}

	var title, category, content string
	var icon sql.NullString
	if err := db.QueryRow(
		"SELECT title, category, content, icon FROM tutorials WHERE id = 1",
	).Scan(&title, &category, &content, &icon); err != nil {
		t.Fatalf("读取升级后的旧文档失败: %v", err)
	}
	if title != "旧文档" || category != "常见问题解答" || content != "# 旧内容" {
		t.Fatalf("旧文档内容被改动：title=%q category=%q content=%q", title, category, content)
	}
	if icon.Valid {
		t.Fatalf("旧文档 icon 应保持 NULL（自动匹配），实际 %q", icon.String)
	}

	wantMigrations := len(builtinDataMigrations())
	if n := countOf(t, db, "SELECT COUNT(*) FROM data_migrations"); n != wantMigrations {
		t.Fatalf("data_migrations 应有 %d 条内置迁移记录，实际 %d 条", wantMigrations, n)
	}
	if n := countOf(t, db, "SELECT COUNT(*) FROM schema_version WHERE version = '"+schemaVersion+"'"); n != 1 {
		t.Fatalf("schema_version 缺少当前版本 %s 的记录", schemaVersion)
	}
}
