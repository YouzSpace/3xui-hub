package main

import (
	"database/sql"
	"fmt"
	"time"

	"controlhub-server/internal/trafficday"
)

// backfillTrafficHistory 把现有实时日流水中的最近 30 个业务日幂等复制到产品历史表。
//
// 只读 user_traffic_daily，不碰旧审计归档 user_traffic_daily_archive：旧归档夹有
// 小时折叠行，直接求和可能翻倍，不适合作为用户展示口径。
func backfillTrafficHistory(db *sql.DB, now time.Time, loc *time.Location, days int) error {
	exists, err := tableExists(db, "user_traffic_daily")
	if err != nil {
		return fmt.Errorf("检查 user_traffic_daily 失败: %w", err)
	}
	if !exists {
		return nil
	}
	from, to, _ := trafficday.Window(now, loc, days)
	_, err = db.Exec(`
		INSERT INTO user_traffic_daily_history
			(user_id, node_id, user_name, node_name, date,
			 up_delta, down_delta, weighted_delta, created_at, updated_at)
		SELECT d.user_id, d.node_id, u.email, n.name, d.date,
		       d.up_delta, d.down_delta, d.weighted_delta,
		       COALESCE(d.created_at, UTC_TIMESTAMP()), COALESCE(d.updated_at, UTC_TIMESTAMP())
		FROM user_traffic_daily d
		LEFT JOIN users u ON u.id = d.user_id
		LEFT JOIN nodes n ON n.id = d.node_id
		WHERE d.date >= ? AND d.date <= ?
		ON DUPLICATE KEY UPDATE
			user_name = COALESCE(VALUES(user_name), user_name),
			node_name = COALESCE(VALUES(node_name), node_name),
			up_delta = VALUES(up_delta),
			down_delta = VALUES(down_delta),
			weighted_delta = VALUES(weighted_delta),
			created_at = VALUES(created_at),
			updated_at = VALUES(updated_at)`, from, to)
	if err != nil {
		return fmt.Errorf("回填用户流量历史失败: %w", err)
	}
	return nil
}
