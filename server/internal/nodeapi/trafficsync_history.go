package nodeapi

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// accumulateTrafficHistory 在同一事务里写用户端 30 天滚动历史。
//
// 历史表不带外键：节点 / 用户删除不会级联清掉展示记录。节点名与用户名按本次写入时
// 的值保存，节点改名后后续增量会刷新；真正删除后最后一份名称仍留在历史行里。
func accumulateTrafficHistory(ctx context.Context, tx *sql.Tx, nodeID int64, date string, now time.Time, rows map[int64]Delta) error {
	if len(rows) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(rows))
	for id := range rows {
		ids = append(ids, id)
	}
	sortInt64s(ids)

	var nodeName sql.NullString
	if err := tx.QueryRowContext(ctx, "SELECT name FROM nodes WHERE id = ?", nodeID).Scan(&nodeName); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("查询流量历史节点名失败: %w", err)
	}
	writtenAt := now.UTC().Truncate(time.Second)

	for start := 0; start < len(ids); start += snapshotChunkSize {
		end := start + snapshotChunkSize
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		names, err := loadTrafficHistoryUserNames(ctx, tx, chunk)
		if err != nil {
			return err
		}

		var sb strings.Builder
		sb.WriteString("INSERT INTO user_traffic_daily_history " +
			"(user_id, node_id, user_name, node_name, date, up_delta, down_delta, weighted_delta, created_at, updated_at) VALUES ")
		args := make([]any, 0, len(chunk)*10)
		for i, uid := range chunk {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString("(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)")
			d := rows[uid]
			args = append(args, uid, nodeID, names[uid], nodeName, date, d.Up, d.Down, d.Weighted, writtenAt, writtenAt)
		}
		sb.WriteString(" ON DUPLICATE KEY UPDATE user_name = VALUES(user_name), node_name = VALUES(node_name), " +
			"up_delta = up_delta + VALUES(up_delta), down_delta = down_delta + VALUES(down_delta), " +
			"weighted_delta = weighted_delta + VALUES(weighted_delta), updated_at = VALUES(updated_at)")
		if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
			return fmt.Errorf("写入 user_traffic_daily_history 失败: %w", err)
		}
	}
	return nil
}

func loadTrafficHistoryUserNames(ctx context.Context, tx *sql.Tx, ids []int64) (map[int64]sql.NullString, error) {
	out := make(map[int64]sql.NullString, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := tx.QueryContext(ctx,
		"SELECT id, email FROM users WHERE id IN ("+placeholders(len(ids))+")", args...)
	if err != nil {
		return nil, fmt.Errorf("查询流量历史用户名失败: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var email sql.NullString
		if err := rows.Scan(&id, &email); err != nil {
			return nil, fmt.Errorf("读取流量历史用户名失败: %w", err)
		}
		out[id] = email
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历流量历史用户名失败: %w", err)
	}
	return out, nil
}
