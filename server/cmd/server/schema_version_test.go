package main

// schema_version 的建表/写版本用例：验证「老用户升级」这条唯一入口。
//
// 只记版本、不做迁移：表结构是 version 主键 + applied_at，ensureSchema 末尾
// 幂等写一行当前版本；重复启动不报错、不新增行、不改 applied_at。

import (
	"database/sql"
	"testing"
)

// TestEnsureSchemaWritesSchemaVersion 连跑两次 ensureSchema：
// schema_version 建出来、结构符合约定、只留一行当前版本、applied_at 不被重写。
func TestEnsureSchemaWritesSchemaVersion(t *testing.T) {
	db := newRegionTestSchema(t, "ch_schema_version")

	if err := ensureSchema(db); err != nil {
		t.Fatalf("第一次 ensureSchema 失败: %v", err)
	}
	firstApplied := scalarString(t, db, "SELECT applied_at FROM schema_version WHERE version = ?", schemaVersion)

	// 第二次升级必须幂等：不报错、不多行、不覆盖首次落库时间。
	if err := ensureSchema(db); err != nil {
		t.Fatalf("第二次 ensureSchema 失败（不幂等）: %v", err)
	}
	secondApplied := scalarString(t, db, "SELECT applied_at FROM schema_version WHERE version = ?", schemaVersion)
	if firstApplied != secondApplied {
		t.Fatalf("重复执行改写了 applied_at：%q -> %q", firstApplied, secondApplied)
	}

	// 表结构：version 主键 + applied_at，没有多余列。
	got := tableColumns(t, db, "schema_version")
	for _, column := range []string{"version", "applied_at"} {
		if !got[column] {
			t.Fatalf("schema_version 缺列 %s（实际列: %v）", column, got)
		}
	}
	if len(got) != 2 {
		t.Fatalf("schema_version 只应有 version/applied_at 两列，实际: %v", got)
	}
	var pk string
	if err := db.QueryRow(
		"SELECT COLUMN_NAME FROM information_schema.KEY_COLUMN_USAGE " +
			"WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME='schema_version' AND CONSTRAINT_NAME='PRIMARY'",
	).Scan(&pk); err != nil {
		t.Fatalf("schema_version 没有主键: %v", err)
	}
	if pk != "version" {
		t.Fatalf("schema_version 主键列 = %q，期望 version", pk)
	}

	// 只写当前版本一行，不塞历史/默认数据。
	if n := countOf(t, db, "SELECT COUNT(*) FROM schema_version"); n != 1 {
		t.Fatalf("schema_version 应有且只有 1 行，实际 %d 行", n)
	}
	if n := countOf(t, db, "SELECT COUNT(*) FROM schema_version WHERE version = '"+schemaVersion+"'"); n != 1 {
		t.Fatalf("schema_version 缺少当前版本 %s 的记录", schemaVersion)
	}
}

// TestEnsureSchemaVersionKeepsHistory 新版本落库时不能动旧版本的行：
// 旧行保留就是升级历史，这正是不上迁移框架的前提下需要的可追溯性。
func TestEnsureSchemaVersionKeepsHistory(t *testing.T) {
	db := newRegionTestSchema(t, "ch_schema_version_history")

	if _, err := db.Exec(`CREATE TABLE schema_version (
		version varchar(32) NOT NULL,
		applied_at timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (version)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`); err != nil {
		t.Fatalf("造旧版本表失败: %v", err)
	}
	if _, err := db.Exec(
		"INSERT INTO schema_version (version, applied_at) VALUES ('20250101', '2025-01-01 00:00:00')"); err != nil {
		t.Fatalf("造旧版本行失败: %v", err)
	}

	if err := ensureSchema(db); err != nil {
		t.Fatalf("ensureSchema 失败: %v", err)
	}

	if n := countOf(t, db, "SELECT COUNT(*) FROM schema_version"); n != 2 {
		t.Fatalf("升级后应有旧版本 + 当前版本 2 行，实际 %d 行", n)
	}
	if got := scalarString(t, db, "SELECT applied_at FROM schema_version WHERE version = '20250101'"); got != "2025-01-01 00:00:00" {
		t.Fatalf("升级改动了旧版本的 applied_at：%q", got)
	}
	if n := countOf(t, db, "SELECT COUNT(*) FROM schema_version WHERE version = '"+schemaVersion+"'"); n != 1 {
		t.Fatalf("升级后缺少当前版本 %s 的记录", schemaVersion)
	}
}

// scalarString 取单值字符串（行不存在直接失败）。
func scalarString(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	var s string
	if err := db.QueryRow(query, args...).Scan(&s); err != nil {
		t.Fatalf("查单值失败（%s）: %v", query, err)
	}
	return s
}
