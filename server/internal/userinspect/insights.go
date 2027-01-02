package userinspect

import (
	"context"
	"database/sql"
	"fmt"

	"controlhub-server/internal/trafficday"
)

// riskAuditFlags 是 risk_users 可筛选的全部风险标记，与 auditRiskFlags 的产出保持一致。
func riskAuditFlags() []string {
	return []string{
		"soft_deleted",
		"disabled",
		"traffic_disabled",
		"no_plan",
		"plan_missing",
		"third_party_only",
		"expired",
		"monthly_quota_reached",
		"total_quota_reached",
		"negative_balance",
		"expiring_within_72h",
	}
}

func isValidRiskFlag(flag string) bool {
	for _, f := range riskAuditFlags() {
		if f == flag {
			return true
		}
	}
	return false
}

func hasAuditRiskFlag(flags []string, target string) bool {
	for _, flag := range flags {
		if flag == target {
			return true
		}
	}
	return false
}

// RiskUsers 流式遍历用户，返回带指定风险标记的用户 ID 页；只读所需列，不加载流量/订单/节点。
// total 是全局匹配人数，不随 after_id 游标变化。
func (s *Service) RiskUsers(ctx context.Context, query RiskUsersQuery) (RiskUsersPage, error) {
	out := RiskUsersPage{
		Flag:    query.Flag,
		UserIDs: []uint64{},
	}
	if !isValidRiskFlag(query.Flag) {
		return out, fmt.Errorf("未知风险标记: %s", query.Flag)
	}
	limit := normalizeLimit(query.Limit, DefaultRiskLimit, MaxRiskLimit)
	now := s.clock()

	rows, err := s.db.QueryContext(ctx, `
		SELECT `+auditRiskColumns+`
		FROM users u
		LEFT JOIN plans p ON p.id = u.plan_id
		ORDER BY u.id ASC`)
	if err != nil {
		return out, fmt.Errorf("查询风险用户失败: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var item AuditSummary
		if err := scanAuditRiskSummary(rows, &item); err != nil {
			return out, fmt.Errorf("读取风险用户失败: %w", err)
		}
		if !hasAuditRiskFlag(auditRiskFlags(&item, now), query.Flag) {
			continue
		}
		out.Total++
		if item.ID <= query.AfterID {
			continue
		}
		if len(out.UserIDs) < limit {
			out.UserIDs = append(out.UserIDs, item.ID)
		} else {
			out.HasMore = true
		}
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("遍历风险用户失败: %w", err)
	}
	if len(out.UserIDs) > 0 {
		last := out.UserIDs[len(out.UserIDs)-1]
		out.NextCursor = &last
	}
	return out, nil
}

// fillDailyTraffic 按日期升序补零，返回每日列表与窗口总量。
func fillDailyTraffic(dates []string, byDate map[string]int64) (int64, []DailyTrafficBytes) {
	daily := make([]DailyTrafficBytes, 0, len(dates))
	var total int64
	for _, date := range dates {
		bytes := byDate[date]
		total += bytes
		daily = append(daily, DailyTrafficBytes{Date: date, Bytes: bytes})
	}
	return total, daily
}

var trafficRankingTables = map[string]string{
	"user": "user_id",
	"node": "node_id",
}

// TrafficOverview 聚合时间窗口内全站计费流量：每日走势与按用户/节点的排行。
func (s *Service) TrafficOverview(ctx context.Context, query TrafficOverviewQuery) (TrafficOverviewPage, error) {
	groupBy := query.GroupBy
	if groupBy == "" {
		groupBy = DefaultTrafficGroupBy
	}
	idColumn, ok := trafficRankingTables[groupBy]
	if !ok {
		return TrafficOverviewPage{}, fmt.Errorf("group_by 仅支持 user 或 node")
	}
	days := query.Days
	if days <= 0 {
		days = DefaultTrafficDays
	}
	if days > MaxTrafficDays {
		days = MaxTrafficDays
	}
	limit := normalizeLimit(query.Limit, DefaultTrafficRankingSize, MaxTrafficRankingSize)

	loc := s.location()
	now := s.clock()
	from, to, dates := trafficday.Window(now, loc, days)
	out := TrafficOverviewPage{
		Timezone: loc.String(),
		From:     from,
		To:       to,
		Daily:    make([]DailyTrafficBytes, 0, len(dates)),
		GroupBy:  groupBy,
		Ranking:  []TrafficRankItem{},
	}
	byDate := map[string]int64{}

	// 两条聚合 SELECT 来自同一只读快照，保证 daily 合计与 ranking 口径一致。
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return out, fmt.Errorf("开启流量总览只读事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := queryTrafficDaily(ctx, tx, from, to, byDate); err != nil {
		return out, err
	}
	out.TotalBytes, out.Daily = fillDailyTraffic(dates, byDate)
	if err := queryTrafficRanking(ctx, tx, idColumn, from, to, limit, &out.Ranking); err != nil {
		return out, err
	}

	if err := tx.Commit(); err != nil {
		return out, fmt.Errorf("提交流量总览只读事务失败: %w", err)
	}
	return out, nil
}

func queryTrafficDaily(ctx context.Context, tx *sql.Tx, from, to string, byDate map[string]int64) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT DATE_FORMAT(date, '%Y-%m-%d'), COALESCE(SUM(weighted_delta), 0)
		FROM user_traffic_daily_history
		WHERE date >= ? AND date <= ?
		GROUP BY date
		ORDER BY date`, from, to)
	if err != nil {
		return fmt.Errorf("查询全站每日流量失败: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var date string
		var bytes int64
		if err := rows.Scan(&date, &bytes); err != nil {
			return fmt.Errorf("读取全站每日流量失败: %w", err)
		}
		byDate[date] = bytes
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("遍历全站每日流量失败: %w", err)
	}
	return nil
}

func queryTrafficRanking(ctx context.Context, tx *sql.Tx, idColumn, from, to string, limit int, ranking *[]TrafficRankItem) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT `+idColumn+`, COALESCE(SUM(weighted_delta), 0)
		FROM user_traffic_daily_history
		WHERE date >= ? AND date <= ?
		GROUP BY `+idColumn+`
		ORDER BY COALESCE(SUM(weighted_delta), 0) DESC, `+idColumn+` ASC
		LIMIT ?`, from, to, limit)
	if err != nil {
		return fmt.Errorf("查询流量排行失败: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var item TrafficRankItem
		if err := rows.Scan(&item.ID, &item.Bytes); err != nil {
			return fmt.Errorf("读取流量排行失败: %w", err)
		}
		*ranking = append(*ranking, item)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("遍历流量排行失败: %w", err)
	}
	return nil
}
