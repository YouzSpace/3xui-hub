package admin

// trafficArchiveSQLStore 是 TrafficArchiveStore 的 database/sql 实现。
//
// 时间口径与全仓一致（data-contract §4）：DSN 已 parseTime=true&loc=UTC，
// 这里只读 UTC 字面量、不做时区换算。date 列按字符串读（CAST AS CHAR），
// 避免驱动按 DSN 的 loc 把纯日期当成零点时刻再做一次时区平移。

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// NewTrafficArchiveSQLStore 用已有连接池构造归档查询域 Store。
func NewTrafficArchiveSQLStore(db *sql.DB) TrafficArchiveStore {
	return &trafficArchiveSQLStore{db: db}
}

type trafficArchiveSQLStore struct {
	db *sql.DB
}

// trafficArchiveWhere 按筛选条件拼 WHERE 子句（条件间 AND）。
//
// 只拼代码内白名单列名，值一律走占位符 —— 筛选值来自 query string，不许进 SQL 文本。
func trafficArchiveWhere(f TrafficArchiveFilter) (string, []any) {
	var (
		conds []string
		args  []any
	)
	if f.UserID != nil {
		conds = append(conds, "a.user_id = ?")
		args = append(args, *f.UserID)
	}
	if f.NodeID != nil {
		conds = append(conds, "a.node_id = ?")
		args = append(args, *f.NodeID)
	}
	if f.DateFrom != "" {
		conds = append(conds, "a.date >= ?")
		args = append(args, f.DateFrom)
	}
	if f.DateTo != "" {
		conds = append(conds, "a.date <= ?")
		args = append(args, f.DateTo)
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// ArchivePage 返回当前页归档行（date DESC, id DESC）与总数。
func (s *trafficArchiveSQLStore) ArchivePage(ctx context.Context, f TrafficArchiveFilter, page, perPage int64) ([]TrafficArchiveRow, int64, error) {
	where, args := trafficArchiveWhere(f)

	var total int64
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM user_traffic_daily_archive a"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计流量归档失败: %w", err)
	}
	if total == 0 {
		return []TrafficArchiveRow{}, 0, nil
	}
	if page < 1 {
		page = 1
	}
	if perPage < 1 {
		perPage = trafficArchivePerPage
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT a.id, a.user_id, a.user_name, a.node_id, a.node_name, CAST(a.date AS CHAR),
		        a.up_delta, a.down_delta, a.weighted_delta, a.archived_at
		 FROM user_traffic_daily_archive a`+where+
			" ORDER BY a.date DESC, a.id DESC LIMIT ? OFFSET ?",
		append(args, perPage, (page-1)*perPage)...)
	if err != nil {
		return nil, 0, fmt.Errorf("查询流量归档失败: %w", err)
	}
	defer rows.Close()

	out := []TrafficArchiveRow{}
	for rows.Next() {
		var (
			r          TrafficArchiveRow
			userName   sql.NullString
			nodeName   sql.NullString
			archivedAt sql.NullTime
		)
		if err := rows.Scan(&r.ID, &r.UserID, &userName, &r.NodeID, &nodeName, &r.Date,
			&r.UpDelta, &r.DownDelta, &r.WeightedDelta, &archivedAt); err != nil {
			return nil, 0, fmt.Errorf("读取流量归档行失败: %w", err)
		}
		r.UserName = nullStrPtr(userName)
		r.NodeName = nullStrPtr(nodeName)
		r.ArchivedAt = nullTimePtr(archivedAt)
		out = append(out, r)
	}
	return out, total, rows.Err()
}
