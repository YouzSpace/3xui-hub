package admin

// trafficHistorySQLStore 是 TrafficHistoryStore 的 database/sql 实现。
//
// 时间口径与全仓一致：DSN 已 parseTime=true&loc=UTC，date 列按字符串读（CAST AS CHAR），
// 避免驱动按 DSN 的 loc 把纯日期当成零点时刻再做一次时区平移。

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// NewTrafficHistorySQLStore 用已有连接池构造流量记录查询域 Store。
func NewTrafficHistorySQLStore(db *sql.DB) TrafficHistoryStore {
	return &trafficHistorySQLStore{db: db}
}

type trafficHistorySQLStore struct {
	db *sql.DB
}

// trafficHistoryWhere 按筛选条件拼 WHERE 子句（条件间 AND）。
//
// 只拼代码内白名单列名，值一律走占位符 —— 筛选值来自 query string，不许进 SQL 文本。
func trafficHistoryWhere(f TrafficHistoryFilter) (string, []any) {
	var (
		conds []string
		args  []any
	)
	if f.UserID != nil {
		conds = append(conds, "h.user_id = ?")
		args = append(args, *f.UserID)
	}
	if f.NodeID != nil {
		conds = append(conds, "h.node_id = ?")
		args = append(args, *f.NodeID)
	}
	if f.DateFrom != "" {
		conds = append(conds, "h.date >= ?")
		args = append(args, f.DateFrom)
	}
	if f.DateTo != "" {
		conds = append(conds, "h.date <= ?")
		args = append(args, f.DateTo)
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// HistoryPage 返回当前页流量记录（date DESC, id DESC）与总数。
func (s *trafficHistorySQLStore) HistoryPage(ctx context.Context, f TrafficHistoryFilter, page, perPage int64) ([]TrafficHistoryRow, int64, error) {
	where, args := trafficHistoryWhere(f)

	var total int64
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM user_traffic_daily_history h"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计流量记录失败: %w", err)
	}
	if total == 0 {
		return []TrafficHistoryRow{}, 0, nil
	}
	if page < 1 {
		page = 1
	}
	if perPage < 1 {
		perPage = trafficHistoryPerPage
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT h.id, h.user_id, h.user_name, h.node_id, h.node_name, CAST(h.date AS CHAR),
		        h.up_delta, h.down_delta, h.weighted_delta, h.updated_at
		 FROM user_traffic_daily_history h`+where+
			" ORDER BY h.date DESC, h.id DESC LIMIT ? OFFSET ?",
		append(args, perPage, (page-1)*perPage)...)
	if err != nil {
		return nil, 0, fmt.Errorf("查询流量记录失败: %w", err)
	}
	defer rows.Close()

	out := []TrafficHistoryRow{}
	for rows.Next() {
		var (
			r         TrafficHistoryRow
			userName  sql.NullString
			nodeName  sql.NullString
			updatedAt sql.NullTime
		)
		if err := rows.Scan(&r.ID, &r.UserID, &userName, &r.NodeID, &nodeName, &r.Date,
			&r.UpDelta, &r.DownDelta, &r.WeightedDelta, &updatedAt); err != nil {
			return nil, 0, fmt.Errorf("读取流量记录行失败: %w", err)
		}
		r.UserName = nullStrPtr(userName)
		r.NodeName = nullStrPtr(nodeName)
		r.UpdatedAt = nullTimePtr(updatedAt)
		out = append(out, r)
	}
	return out, total, rows.Err()
}
