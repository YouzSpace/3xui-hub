package userinspect

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"controlhub-server/internal/trafficday"
)

// Reader 是 CLI 与 MCP 共用的只读巡查接口，便于单测替换。
type Reader interface {
	ListUsers(ctx context.Context, filter UserFilter) (UserPage, error)
	GetUser(ctx context.Context, ref string, days int) (Dossier, error)
	AuditUsers(ctx context.Context, query AuditQuery) (AuditPage, error)
	RiskUsers(ctx context.Context, query RiskUsersQuery) (RiskUsersPage, error)
	TrafficOverview(ctx context.Context, query TrafficOverviewQuery) (TrafficOverviewPage, error)
}

// Service 是只读 SQL 巡查实现。
type Service struct {
	db  *sql.DB
	now func() time.Time
	loc *time.Location
}

var _ Reader = (*Service)(nil)

// NewService 构造用户巡查服务。
func NewService(db *sql.DB) *Service {
	return &Service{db: db, now: time.Now, loc: trafficday.Location()}
}

func (s *Service) clock() time.Time {
	if s.now == nil {
		return time.Now()
	}
	return s.now()
}

func (s *Service) location() *time.Location {
	if s.loc != nil {
		return s.loc
	}
	return trafficday.Location()
}

// ListUsers 按用户 ID 倒序搜索/分页。
func (s *Service) ListUsers(ctx context.Context, filter UserFilter) (UserPage, error) {
	out := UserPage{Limit: normalizeLimit(filter.Limit, DefaultListLimit, MaxListLimit), Offset: filter.Offset}
	if out.Offset < 0 {
		out.Offset = 0
	}
	where := ""
	args := []any{}
	q := strings.TrimSpace(filter.Query)
	if q != "" {
		where = " WHERE (CAST(u.id AS CHAR) = ? OR COALESCE(u.email, '') LIKE ?)"
		args = append(args, q, "%"+q+"%")
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users u"+where, args...).Scan(&out.Total); err != nil {
		return out, fmt.Errorf("统计用户失败: %w", err)
	}

	selectArgs := append(append([]any{}, args...), out.Limit, out.Offset)
	rows, err := s.db.QueryContext(ctx, `
		SELECT u.id, COALESCE(u.email, ''), u.enabled, u.deleted_at, u.plan_id,
		       COALESCE(p.name, ''), COALESCE(p.type, ''),
		       u.traffic_used, u.traffic_limit, u.monthly_traffic_used, u.monthly_traffic_limit,
		       u.balance, u.expired_at, u.traffic_disabled_at
		FROM users u
		LEFT JOIN plans p ON p.id = u.plan_id`+where+`
		ORDER BY u.id DESC LIMIT ? OFFSET ?`, selectArgs...)
	if err != nil {
		return out, fmt.Errorf("查询用户列表失败: %w", err)
	}
	defer rows.Close()

	out.Users = make([]UserSummary, 0, out.Limit)
	for rows.Next() {
		var item UserSummary
		var enabled int
		var deletedAt, expiredAt, disabledAt sql.NullTime
		var planID sql.NullInt64
		if err := rows.Scan(&item.ID, &item.Email, &enabled, &deletedAt, &planID,
			&item.PlanName, &item.PlanType, &item.TrafficUsedBytes, &item.TrafficLimitBytes,
			&item.MonthlyUsedBytes, &item.MonthlyLimitBytes, &item.BalanceCents,
			&expiredAt, &disabledAt); err != nil {
			return out, fmt.Errorf("读取用户列表失败: %w", err)
		}
		item.Enabled = enabled != 0
		item.Deleted = deletedAt.Valid
		item.ExpiredAt = timePtr(expiredAt)
		item.TrafficDisabledAt = timePtr(disabledAt)
		item.PlanID = uint64Ptr(planID)
		out.Users = append(out.Users, item)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("遍历用户列表失败: %w", err)
	}
	return out, nil
}

const auditRiskColumns = `u.id, u.enabled, u.deleted_at, u.plan_id,
	COALESCE(p.name, ''), COALESCE(p.type, ''), COALESCE(p.include_local, 1),
	u.traffic_used, u.traffic_limit, u.monthly_traffic_used, u.monthly_traffic_limit,
	u.balance, u.expired_at, u.traffic_disabled_at`

func scanAuditRiskSummary(rows *sql.Rows, item *AuditSummary, extra ...any) error {
	var enabled, includeLocal int
	var deletedAt, expiredAt, disabledAt sql.NullTime
	var planID sql.NullInt64
	dest := []any{
		&item.ID, &enabled, &deletedAt, &planID,
		&item.PlanName, &item.PlanType, &includeLocal,
		&item.TrafficUsedBytes, &item.TrafficLimitBytes,
		&item.MonthlyUsedBytes, &item.MonthlyLimitBytes,
		&item.BalanceCents, &expiredAt, &disabledAt,
	}
	dest = append(dest, extra...)
	if err := rows.Scan(dest...); err != nil {
		return err
	}
	item.Enabled = enabled != 0
	item.Deleted = deletedAt.Valid
	item.IncludeLocal = includeLocal != 0
	item.PlanID = uint64Ptr(planID)
	item.ExpiredAt = timePtr(expiredAt)
	item.TrafficDisabledAt = timePtr(disabledAt)
	return nil
}

// AuditUsers 按 ID 游标全量扫描用户，带近 30 天流量、订单、节点绑定与风险标记。
func (s *Service) AuditUsers(ctx context.Context, query AuditQuery) (AuditPage, error) {
	limit := normalizeLimit(query.Limit, DefaultAuditLimit, MaxAuditLimit)
	loc := s.location()
	now := s.clock()
	from, to, _ := trafficday.Window(now, loc, trafficday.WindowDays)
	out := AuditPage{Returned: 0, Timezone: loc.String(), From: from, To: to}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&out.TotalUsers); err != nil {
		return out, fmt.Errorf("统计全量用户失败: %w", err)
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT `+auditRiskColumns+`, COALESCE(u.email, '')
		FROM users u
		LEFT JOIN plans p ON p.id = u.plan_id
		WHERE u.id > ?
		ORDER BY u.id ASC LIMIT ?`, query.AfterID, limit+1)
	if err != nil {
		return out, fmt.Errorf("查询全量用户失败: %w", err)
	}
	defer rows.Close()

	page := make([]AuditSummary, 0, limit)
	for rows.Next() {
		var item AuditSummary
		var email string
		if err := scanAuditRiskSummary(rows, &item, &email); err != nil {
			return out, fmt.Errorf("读取全量用户失败: %w", err)
		}
		item.Email = email
		item.RiskFlags = []string{}
		page = append(page, item)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("遍历全量用户失败: %w", err)
	}

	hasMore := len(page) > limit
	if hasMore {
		page = page[:limit]
	}
	if len(page) > 0 {
		if err := s.enrichAudit(ctx, page, from, to); err != nil {
			return out, err
		}
		for i := range page {
			page[i].RiskFlags = auditRiskFlags(&page[i], now)
		}
		out.NextCursor = &page[len(page)-1].ID
	}
	out.HasMore = hasMore
	out.Returned = len(page)
	out.Users = page
	return out, nil
}

func (s *Service) enrichAudit(ctx context.Context, page []AuditSummary, from, to string) error {
	ids := make([]any, len(page))
	for i := range page {
		ids[i] = page[i].ID
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")

	orderRows, err := s.db.QueryContext(ctx, `
		SELECT user_id, COUNT(*),
		       CAST(COALESCE(SUM(CASE WHEN status = 'paid' THEN amount ELSE 0 END), 0) AS CHAR)
		FROM orders WHERE user_id IN (`+placeholders+`) GROUP BY user_id`, ids...)
	if err != nil {
		return fmt.Errorf("查询审查订单统计失败: %w", err)
	}
	orderCount := map[uint64]int64{}
	paidAmount := map[uint64]string{}
	for orderRows.Next() {
		var uid uint64
		var count int64
		var amount string
		if err := orderRows.Scan(&uid, &count, &amount); err != nil {
			orderRows.Close()
			return fmt.Errorf("读取审查订单统计失败: %w", err)
		}
		orderCount[uid] = count
		paidAmount[uid] = amount
	}
	if err := orderRows.Err(); err != nil {
		orderRows.Close()
		return fmt.Errorf("遍历审查订单统计失败: %w", err)
	}
	if err := orderRows.Close(); err != nil {
		return fmt.Errorf("关闭审查订单统计失败: %w", err)
	}

	nodeRows, err := s.db.QueryContext(ctx, `
		SELECT user_id, COUNT(*) FROM user_nodes
		WHERE user_id IN (`+placeholders+`) GROUP BY user_id`, ids...)
	if err != nil {
		return fmt.Errorf("查询审查节点绑定失败: %w", err)
	}
	nodeCount := map[uint64]int64{}
	for nodeRows.Next() {
		var uid, count uint64
		if err := nodeRows.Scan(&uid, &count); err != nil {
			nodeRows.Close()
			return fmt.Errorf("读取审查节点绑定失败: %w", err)
		}
		nodeCount[uid] = int64(count)
	}
	if err := nodeRows.Err(); err != nil {
		nodeRows.Close()
		return fmt.Errorf("遍历审查节点绑定失败: %w", err)
	}
	if err := nodeRows.Close(); err != nil {
		return fmt.Errorf("关闭审查节点绑定失败: %w", err)
	}

	historyArgs := append(append([]any{}, ids...), from, to)
	historyRows, err := s.db.QueryContext(ctx, `
		SELECT user_id, COUNT(DISTINCT date), COALESCE(SUM(weighted_delta), 0),
		       DATE_FORMAT(MAX(date), '%Y-%m-%d')
		FROM user_traffic_daily_history
		WHERE user_id IN (`+placeholders+`) AND date >= ? AND date <= ?
		GROUP BY user_id`, historyArgs...)
	if err != nil {
		return fmt.Errorf("查询审查流量统计失败: %w", err)
	}
	type hist struct {
		days  int64
		bytes int64
		last  sql.NullString
	}
	history := map[uint64]hist{}
	for historyRows.Next() {
		var uid uint64
		var h hist
		if err := historyRows.Scan(&uid, &h.days, &h.bytes, &h.last); err != nil {
			historyRows.Close()
			return fmt.Errorf("读取审查流量统计失败: %w", err)
		}
		history[uid] = h
	}
	if err := historyRows.Err(); err != nil {
		historyRows.Close()
		return fmt.Errorf("遍历审查流量统计失败: %w", err)
	}
	if err := historyRows.Close(); err != nil {
		return fmt.Errorf("关闭审查流量统计失败: %w", err)
	}

	for i := range page {
		uid := page[i].ID
		page[i].OrderCount = orderCount[uid]
		page[i].PaidAmount = paidAmount[uid]
		page[i].BoundNodeCount = nodeCount[uid]
		h := history[uid]
		page[i].HistoryDays = h.days
		page[i].HistoryBytes = h.bytes
		if h.last.Valid && h.last.String != "" {
			last := h.last.String
			page[i].LastTrafficDate = &last
		}
	}
	return nil
}

func auditRiskFlags(item *AuditSummary, now time.Time) []string {
	flags := []string{}
	if item.Deleted {
		flags = append(flags, "soft_deleted")
	}
	if !item.Enabled {
		flags = append(flags, "disabled")
	}
	if item.TrafficDisabledAt != nil {
		flags = append(flags, "traffic_disabled")
	}
	if item.PlanID == nil {
		flags = append(flags, "no_plan")
	} else if item.PlanName == "" {
		flags = append(flags, "plan_missing")
	}
	if item.PlanID != nil && !item.IncludeLocal {
		flags = append(flags, "third_party_only")
	}
	if item.ExpiredAt != nil && !item.ExpiredAt.After(now) {
		flags = append(flags, "expired")
	}
	if item.PlanType == "period" {
		if item.MonthlyLimitBytes > 0 && item.MonthlyUsedBytes >= item.MonthlyLimitBytes {
			flags = append(flags, "monthly_quota_reached")
		}
	} else if item.TrafficLimitBytes > 0 && item.TrafficUsedBytes >= item.TrafficLimitBytes {
		flags = append(flags, "total_quota_reached")
	}
	if item.BalanceCents < 0 {
		flags = append(flags, "negative_balance")
	}
	if item.PlanType == "period" && item.ExpiredAt != nil &&
		item.ExpiredAt.After(now) && !item.ExpiredAt.After(now.Add(72*time.Hour)) {
		flags = append(flags, "expiring_within_72h")
	}
	return flags
}

func normalizeLimit(v, def, max int) int {
	if v <= 0 {
		return def
	}
	if v > max {
		return max
	}
	return v
}

func timePtr(v sql.NullTime) *time.Time {
	if !v.Valid {
		return nil
	}
	t := v.Time.UTC()
	return &t
}

func uint64Ptr(v sql.NullInt64) *uint64 {
	if !v.Valid || v.Int64 < 0 {
		return nil
	}
	u := uint64(v.Int64)
	return &u
}

func nullInt64Ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

func nullString(v sql.NullString) string {
	if !v.Valid {
		return ""
	}
	return v.String
}

func parseUintRef(raw string) (uint64, bool) {
	if raw == "" {
		return 0, false
	}
	for _, r := range raw {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	return v, err == nil && v > 0
}
