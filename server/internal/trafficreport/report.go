// Package trafficreport 提供用户流量历史的统一聚合口径。
//
// 用户端详情页与后台 AI 巡查共用这里，避免两个入口各写一套 SQL 后口径漂移：
//   - daily / node 排行使用 weighted_delta（已乘倍率，套餐扣费口径）；
//   - up/down 保留面板原始方向字节，供详情说明方向流量；
//   - 查询必须同时带 user_id 与日期窗口。
package trafficreport

import (
	"context"
	"database/sql"
	"fmt"
)

// Query 是一个用户的流量查询条件。UserID 必须来自可信身份，不接受用户输入自由指定。
type Query struct {
	UserID uint64
	From   string
	To     string
}

// Daily 是某个自然日的聚合用量。
type Daily struct {
	Date          string
	UpBytes       int64
	DownBytes     int64
	WeightedBytes int64
}

// Node 是某个节点在窗口内的聚合用量。
type Node struct {
	ID            uint64
	Name          string
	UpBytes       int64
	DownBytes     int64
	WeightedBytes int64
	Deleted       bool
}

// Snapshot 是窗口内的聚合结果。Daily 只包含有记录的日期，由调用方按窗口补零。
type Snapshot struct {
	Daily     []Daily
	Nodes     []Node
	DataStart *string
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Load 从 user_traffic_daily_history 读取一个用户在 [From, To] 内的聚合用量。
func Load(ctx context.Context, db *sql.DB, q Query) (Snapshot, error) {
	out := Snapshot{Daily: []Daily{}, Nodes: []Node{}}
	if db == nil {
		return out, fmt.Errorf("流量历史数据库未初始化")
	}
	if q.UserID == 0 {
		return out, fmt.Errorf("流量历史缺少用户 ID")
	}

	// 三条查询必须来自同一个一致性快照：同步任务会在任意时刻写入今天的数据，
	// 分批读会让 daily / data_start / nodes 来自不同瞬间，出现「合计不等于排行」。
	// MySQL InnoDB 的 REPEATABLE READ 只读事务在首条查询时固定快照。
	tx, err := db.BeginTx(ctx, &sql.TxOptions{
		Isolation: sql.LevelRepeatableRead,
		ReadOnly:  true,
	})
	if err != nil {
		return out, fmt.Errorf("开启流量历史只读事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	daily, err := loadDaily(ctx, tx, q)
	if err != nil {
		return out, err
	}
	out.Daily = daily

	var start sql.NullString
	if err := tx.QueryRowContext(ctx, `
		SELECT DATE_FORMAT(MIN(date), '%Y-%m-%d')
		FROM user_traffic_daily_history
		WHERE user_id = ? AND date >= ? AND date <= ?`, q.UserID, q.From, q.To).Scan(&start); err != nil {
		return out, fmt.Errorf("查询流量历史起始日失败: %w", err)
	}
	if start.Valid && start.String != "" {
		s := start.String
		out.DataStart = &s
	}

	nodes, err := loadNodes(ctx, tx, q)
	if err != nil {
		return out, err
	}
	out.Nodes = nodes
	if err := tx.Commit(); err != nil {
		return Snapshot{Daily: []Daily{}, Nodes: []Node{}}, fmt.Errorf("提交流量历史只读事务失败: %w", err)
	}
	return out, nil
}

func loadDaily(ctx context.Context, qdb queryer, q Query) ([]Daily, error) {
	rows, err := qdb.QueryContext(ctx, `
		SELECT DATE_FORMAT(date, '%Y-%m-%d'),
		       COALESCE(SUM(up_delta), 0),
		       COALESCE(SUM(down_delta), 0),
		       COALESCE(SUM(weighted_delta), 0)
		FROM user_traffic_daily_history
		WHERE user_id = ? AND date >= ? AND date <= ?
		GROUP BY date
		ORDER BY date`, q.UserID, q.From, q.To)
	if err != nil {
		return nil, fmt.Errorf("查询每日流量历史失败: %w", err)
	}
	defer rows.Close()

	out := make([]Daily, 0, 30)
	for rows.Next() {
		var item Daily
		if err := rows.Scan(&item.Date, &item.UpBytes, &item.DownBytes, &item.WeightedBytes); err != nil {
			return nil, fmt.Errorf("读取每日流量历史失败: %w", err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历每日流量历史失败: %w", err)
	}
	return out, nil
}

func loadNodes(ctx context.Context, qdb queryer, q Query) ([]Node, error) {
	rows, err := qdb.QueryContext(ctx, `
		SELECT g.node_id,
		       COALESCE(
		           NULLIF(n.name, ''),
		           NULLIF((
		               SELECT h2.node_name
		               FROM user_traffic_daily_history h2
		               WHERE h2.user_id = g.user_id AND h2.node_id = g.node_id
		                 AND h2.node_name IS NOT NULL AND h2.node_name <> ''
		               ORDER BY h2.updated_at DESC, h2.id DESC
		               LIMIT 1
		           ), ''),
		           CONCAT('节点 #', g.node_id)
		       ),
		       COALESCE(g.up_delta, 0),
		       COALESCE(g.down_delta, 0),
		       COALESCE(g.weighted_delta, 0),
		       CASE WHEN n.id IS NULL THEN 1 ELSE 0 END
		FROM (
			SELECT user_id, node_id,
			       SUM(up_delta) AS up_delta,
			       SUM(down_delta) AS down_delta,
			       SUM(weighted_delta) AS weighted_delta
			FROM user_traffic_daily_history
			WHERE user_id = ? AND date >= ? AND date <= ?
			GROUP BY user_id, node_id
			HAVING COALESCE(SUM(weighted_delta), 0) > 0
		) g
		LEFT JOIN nodes n ON n.id = g.node_id
		ORDER BY g.weighted_delta DESC, g.node_id ASC`, q.UserID, q.From, q.To)
	if err != nil {
		return nil, fmt.Errorf("查询节点流量历史失败: %w", err)
	}
	defer rows.Close()

	out := make([]Node, 0)
	for rows.Next() {
		var item Node
		var deleted int
		if err := rows.Scan(&item.ID, &item.Name, &item.UpBytes, &item.DownBytes,
			&item.WeightedBytes, &deleted); err != nil {
			return nil, fmt.Errorf("读取节点流量历史失败: %w", err)
		}
		item.Deleted = deleted != 0
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历节点流量历史失败: %w", err)
	}
	return out, nil
}
