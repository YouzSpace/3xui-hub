package main

import (
	"database/sql"
	"fmt"
	"time"

	"controlhub-server/internal/trafficday"
)

// dataMigration 描述一次「升级启动时自动执行」的数据迁移。
//
// 与 ensureSchema 里的幂等建表 / 补列（DDL）分开：
//   - 结构变更继续走 ensureSchema，每次启动检查、缺什么补什么；
//   - 需要搬数据 / 修旧脏数据的一次性动作放这里，成功后写入 data_migrations，
//     之后启动不再重复执行，也不受 schemaVersion 单纯加列升级的影响。
//
// 约定：
//   - name 唯一且不可变（建议 yyyymmdd_用途）；
//   - run 必须幂等：可能中途失败或进程退出，下次启动会重跑；
//   - appliedIfSchemaVersion 用于兼容旧代码：某些迁移在引入本机制前是跟着某个
//     schema_version 跑的，如果库里已有该历史版本，就只补记一条记录、不再执行。
type dataMigration struct {
	name                   string
	appliedIfSchemaVersion string
	run                    func(*sql.DB) error
}

// builtinDataMigrations 是所有随版本发布的一次性数据迁移，按声明顺序执行。
// 新增数据迁移时只追加，不修改已发布迁移的 name；回填 / 修正逻辑要保证可重试。
func builtinDataMigrations() []dataMigration {
	return []dataMigration{
		{
			name:                   "20261213_cleanup_node_group_legacy",
			appliedIfSchemaVersion: "20261213",
			run:                    cleanupNodeGroupLegacy,
		},
		{
			name: "20261230_backfill_user_traffic_daily_history",
			run: func(db *sql.DB) error {
				return backfillTrafficHistory(db, time.Now(), trafficday.Location(), trafficday.WindowDays)
			},
		},
	}
}

// runDataMigrations 逐个执行尚未记录在 data_migrations 里的数据迁移。
//
// 记录表用 name 主键做幂等闸门；失败时不写记录，下次启动自动重试。
// 不要求每个迁移自己开事务：大批量回填更看重幂等和可重试，写记录发生在成功后。
func runDataMigrations(db *sql.DB, migrations []dataMigration) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS data_migrations (
		name varchar(128) COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '数据迁移 ID',
		applied_at timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP COMMENT '首次成功执行时间',
		PRIMARY KEY (name)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='一次性数据迁移执行记录'`); err != nil {
		return fmt.Errorf("建数据迁移记录表失败: %w", err)
	}

	for _, migration := range migrations {
		if migration.name == "" {
			return fmt.Errorf("数据迁移缺少 name")
		}
		var applied int
		if err := db.QueryRow(
			"SELECT COUNT(*) FROM data_migrations WHERE name = ?", migration.name,
		).Scan(&applied); err != nil {
			return fmt.Errorf("检查数据迁移 %s 失败: %w", migration.name, err)
		}
		if applied > 0 {
			continue
		}

		legacyApplied := false
		if migration.appliedIfSchemaVersion != "" {
			var n int
			if err := db.QueryRow(
				"SELECT COUNT(*) FROM schema_version WHERE version = ?", migration.appliedIfSchemaVersion,
			).Scan(&n); err != nil {
				return fmt.Errorf("检查历史结构版本 %s 失败: %w", migration.appliedIfSchemaVersion, err)
			}
			legacyApplied = n > 0
		}
		if !legacyApplied && migration.run != nil {
			if err := migration.run(db); err != nil {
				return fmt.Errorf("数据迁移 %s 失败: %w", migration.name, err)
			}
		}
		if _, err := db.Exec(
			"INSERT IGNORE INTO data_migrations (name) VALUES (?)", migration.name,
		); err != nil {
			return fmt.Errorf("记录数据迁移 %s 失败: %w", migration.name, err)
		}
	}
	return nil
}
