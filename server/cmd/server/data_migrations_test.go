package main

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"
)

// TestRunDataMigrationsRetriesAfterFailureAndRunsOnce 验证数据迁移的两条硬约束：
//  1. 迁移函数失败时不写成功记录，下次启动会重试（允许迁移本身幂等重跑）；
//  2. 成功后只执行一次，重复启动不再跑、也不改首次执行时间。
func TestRunDataMigrationsRetriesAfterFailureAndRunsOnce(t *testing.T) {
	db := newRegionTestSchema(t, fmt.Sprintf("ch_data_mig_once_%d", os.Getpid()))
	if _, err := db.Exec(
		"CREATE TABLE migration_effects (id varchar(64) NOT NULL, PRIMARY KEY (id))",
	); err != nil {
		t.Fatalf("建迁移副作用表失败: %v", err)
	}

	shouldFail := true
	migrations := []dataMigration{{
		name: "20990101_probe",
		run: func(db *sql.DB) error {
			if _, err := db.Exec("INSERT IGNORE INTO migration_effects (id) VALUES ('probe')"); err != nil {
				return err
			}
			if shouldFail {
				return errors.New("simulated crash")
			}
			return nil
		},
	}}

	if err := runDataMigrations(db, migrations); err == nil {
		t.Fatal("迁移函数失败时 runDataMigrations 应返回错误")
	}
	if n := countOf(t, db, "SELECT COUNT(*) FROM data_migrations WHERE name = '20990101_probe'"); n != 0 {
		t.Fatalf("失败的迁移不应写入 data_migrations，实际 %d 行", n)
	}
	if n := countOf(t, db, "SELECT COUNT(*) FROM migration_effects"); n != 1 {
		t.Fatalf("迁移副作用应已尝试执行（用于验证幂等重试），实际 %d 行", n)
	}

	shouldFail = false
	if err := runDataMigrations(db, migrations); err != nil {
		t.Fatalf("重试迁移失败: %v", err)
	}
	appliedAt := scalarString(t, db, "SELECT applied_at FROM data_migrations WHERE name = '20990101_probe'")
	if n := countOf(t, db, "SELECT COUNT(*) FROM migration_effects"); n != 1 {
		t.Fatalf("幂等重试后副作用应仍为 1 行，实际 %d 行", n)
	}

	if err := runDataMigrations(db, migrations); err != nil {
		t.Fatalf("第三次启动失败: %v", err)
	}
	if n := countOf(t, db, "SELECT COUNT(*) FROM migration_effects"); n != 1 {
		t.Fatalf("已成功的迁移不应重复执行，副作用实际 %d 行", n)
	}
	if got := scalarString(t, db, "SELECT applied_at FROM data_migrations WHERE name = '20990101_probe'"); got != appliedAt {
		t.Fatalf("重复启动改写了 applied_at：%q -> %q", appliedAt, got)
	}
}

// TestRunDataMigrationsSkipsLegacyAppliedVersion 验证平滑兼容旧版本：
// 某个迁移在引入 data_migrations 表之前已随 schema_version 20261213 执行过，
// 升级到新代码后只补执行记录，不再重复跑清理逻辑。
func TestRunDataMigrationsSkipsLegacyAppliedVersion(t *testing.T) {
	db := newRegionTestSchema(t, fmt.Sprintf("ch_data_mig_legacy_%d", os.Getpid()))
	if _, err := db.Exec(`CREATE TABLE schema_version (
		version varchar(32) NOT NULL,
		applied_at timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (version)
	)`); err != nil {
		t.Fatalf("建 schema_version 失败: %v", err)
	}
	if _, err := db.Exec(
		"INSERT INTO schema_version (version) VALUES ('20261213')",
	); err != nil {
		t.Fatalf("写历史版本失败: %v", err)
	}

	called := false
	migrations := []dataMigration{{
		name:                   "20261213_cleanup_node_group_legacy",
		appliedIfSchemaVersion: "20261213",
		run: func(db *sql.DB) error {
			called = true
			return nil
		},
	}}
	if err := runDataMigrations(db, migrations); err != nil {
		t.Fatalf("runDataMigrations 失败: %v", err)
	}
	if called {
		t.Fatal("已随旧 schema_version 执行过的迁移不应重跑")
	}
	if n := countOf(t, db, "SELECT COUNT(*) FROM data_migrations WHERE name = '20261213_cleanup_node_group_legacy'"); n != 1 {
		t.Fatalf("跳过的旧迁移也应补执行记录，实际 %d 行", n)
	}
}
