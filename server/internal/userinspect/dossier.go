package userinspect

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"controlhub-server/internal/trafficday"
	"controlhub-server/internal/trafficreport"
)

type rawUser struct {
	ID                   uint64
	Email                string
	Protocol             string
	Enabled              bool
	DispatchAll          bool
	PlanID               sql.NullInt64
	TrafficLimit         int64
	TrafficUsed          int64
	MonthlyTrafficUsed   int64
	MonthlyTrafficLimit  int64
	NextTrafficResetAt   sql.NullTime
	ExpiredAt            sql.NullTime
	Balance              int64
	UsedInviteCodeID     sql.NullInt64
	InviteCodeUsedAt     sql.NullTime
	AppVersionCode       sql.NullInt64
	AppVersionName       sql.NullString
	AppVersionReportedAt sql.NullTime
	TrafficDisabledAt    sql.NullTime
	CreatedAt            sql.NullTime
	UpdatedAt            sql.NullTime
	DeletedAt            sql.NullTime
}

const rawUserColumns = `id, COALESCE(email, ''), protocol, enabled, dispatch_all, plan_id,
	traffic_limit, traffic_used, monthly_traffic_used, monthly_traffic_limit,
	next_traffic_reset_at, expired_at, balance, used_invite_code_id, invite_code_used_at,
	app_version_code, app_version_name, app_version_reported_at, traffic_disabled_at,
	created_at, updated_at, deleted_at`

func scanRawUser(row interface{ Scan(...any) error }) (*rawUser, error) {
	var u rawUser
	var enabled, dispatchAll int
	err := row.Scan(&u.ID, &u.Email, &u.Protocol, &enabled, &dispatchAll, &u.PlanID,
		&u.TrafficLimit, &u.TrafficUsed, &u.MonthlyTrafficUsed, &u.MonthlyTrafficLimit,
		&u.NextTrafficResetAt, &u.ExpiredAt, &u.Balance, &u.UsedInviteCodeID,
		&u.InviteCodeUsedAt, &u.AppVersionCode, &u.AppVersionName, &u.AppVersionReportedAt,
		&u.TrafficDisabledAt, &u.CreatedAt, &u.UpdatedAt, &u.DeletedAt)
	if err != nil {
		return nil, err
	}
	u.Enabled = enabled != 0
	u.DispatchAll = dispatchAll != 0
	return &u, nil
}

func (s *Service) resolveUser(ctx context.Context, ref string) (*rawUser, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, fmt.Errorf("缺少用户 ID 或邮箱")
	}
	if id, ok := parseUintRef(ref); ok {
		u, err := scanRawUser(s.db.QueryRowContext(ctx,
			"SELECT "+rawUserColumns+" FROM users WHERE id = ?", id))
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("用户 #%d 不存在", id)
		}
		if err != nil {
			return nil, fmt.Errorf("查询用户失败: %w", err)
		}
		return u, nil
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+rawUserColumns+" FROM users WHERE email = ? ORDER BY id LIMIT 2", ref)
	if err != nil {
		return nil, fmt.Errorf("按邮箱查询用户失败: %w", err)
	}
	defer rows.Close()
	var users []*rawUser
	for rows.Next() {
		u, err := scanRawUser(rows)
		if err != nil {
			return nil, fmt.Errorf("读取用户失败: %w", err)
		}
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历用户失败: %w", err)
	}
	if len(users) == 0 {
		return nil, fmt.Errorf("邮箱 %s 对应用户不存在", ref)
	}
	if len(users) > 1 {
		return nil, fmt.Errorf("邮箱 %s 匹配多个用户，请改用用户 ID", ref)
	}
	return users[0], nil
}

// GetUser 返回单个用户的聚合档案。ref 支持数字用户 ID 或精确邮箱。
func (s *Service) GetUser(ctx context.Context, ref string, days int) (Dossier, error) {
	u, err := s.resolveUser(ctx, ref)
	if err != nil {
		return Dossier{}, err
	}
	days = normalizeDays(days)
	now := s.clock()
	loc := s.location()
	from, to, dates := trafficday.Window(now, loc, days)

	out := Dossier{
		GeneratedAt:    now.UTC(),
		Timezone:       loc.String(),
		RedactedFields: []string{"password", "token", "uuid", "access_tokens"},
		Account: Account{
			ID:                   u.ID,
			Email:                u.Email,
			Protocol:             u.Protocol,
			Enabled:              u.Enabled,
			DispatchAll:          u.DispatchAll,
			TrafficDisabledAt:    timePtr(u.TrafficDisabledAt),
			UsedInviteCodeID:     uint64Ptr(u.UsedInviteCodeID),
			InviteCodeUsedAt:     timePtr(u.InviteCodeUsedAt),
			AppVersionCode:       nullInt64Ptr(u.AppVersionCode),
			AppVersionName:       nullString(u.AppVersionName),
			AppVersionReportedAt: timePtr(u.AppVersionReportedAt),
			CreatedAt:            timePtr(u.CreatedAt),
			UpdatedAt:            timePtr(u.UpdatedAt),
			DeletedAt:            timePtr(u.DeletedAt),
		},
		Usage: Usage{
			CycleKind:         "none",
			TotalUsedBytes:    u.TrafficUsed,
			TotalLimitBytes:   u.TrafficLimit,
			MonthlyUsedBytes:  u.MonthlyTrafficUsed,
			MonthlyLimitBytes: u.MonthlyTrafficLimit,
		},
		Balance: BalanceInfo{BalanceCents: u.Balance},
	}

	if u.PlanID.Valid && u.PlanID.Int64 > 0 {
		plan, err := s.loadPlan(ctx, uint64(u.PlanID.Int64))
		if err != nil {
			return out, err
		}
		if plan != nil {
			plan.ExpiredAt = timePtr(u.ExpiredAt)
			plan.NextResetAt = timePtr(u.NextTrafficResetAt)
			out.Plan = plan
			fillCycleUsage(&out.Usage, plan.Type, u)
		}
	}

	snapshot, err := trafficreport.Load(ctx, s.db, trafficreport.Query{UserID: u.ID, From: from, To: to})
	if err != nil {
		return out, fmt.Errorf("查询用户流量历史失败: %w", err)
	}
	out.Traffic, out.Usage.ThirtyDayBytes = buildTrafficDetail(snapshot, dates)

	if err := s.loadBalanceLogs(ctx, u.ID, &out.Balance); err != nil {
		return out, err
	}
	if err := s.loadOrders(ctx, u.ID, &out.Orders); err != nil {
		return out, err
	}
	if err := s.loadAssignedNodes(ctx, u.ID, &out.AssignedNodes); err != nil {
		return out, err
	}
	if err := s.loadSnapshots(ctx, u.ID, &out.Snapshots); err != nil {
		return out, err
	}
	if err := s.loadDevices(ctx, u.ID, &out.Devices); err != nil {
		return out, err
	}
	if err := s.loadRebates(ctx, u.ID, &out.Rebates); err != nil {
		return out, err
	}
	if err := s.loadCodes(ctx, u.ID, &out.Codes); err != nil {
		return out, err
	}
	if err := s.loadGiftcards(ctx, u.ID, &out.GiftcardsUsed); err != nil {
		return out, err
	}
	return out, nil
}

func normalizeDays(days int) int {
	if days <= 0 {
		return DefaultDays
	}
	if days > MaxDays {
		return MaxDays
	}
	return days
}

func fillCycleUsage(usage *Usage, planType string, u *rawUser) {
	switch planType {
	case "period":
		usage.CycleKind = "period"
		usage.CycleUsedBytes = u.MonthlyTrafficUsed
		usage.CycleLimitBytes = u.MonthlyTrafficLimit
	case "total":
		usage.CycleKind = "total"
		usage.CycleUsedBytes = u.TrafficUsed
		usage.CycleLimitBytes = u.TrafficLimit
	default:
		return
	}
	if usage.CycleLimitBytes > 0 {
		usage.CyclePercent = float64(usage.CycleUsedBytes) / float64(usage.CycleLimitBytes) * 100
		if usage.CycleUsedBytes < usage.CycleLimitBytes {
			usage.CycleRemainingBytes = usage.CycleLimitBytes - usage.CycleUsedBytes
		}
	}
}

func buildTrafficDetail(snapshot trafficreport.Snapshot, dates []string) (TrafficDetail, int64) {
	byDate := make(map[string]trafficreport.Daily, len(snapshot.Daily))
	for _, item := range snapshot.Daily {
		byDate[item.Date] = item
	}
	out := TrafficDetail{
		From:      dates[0],
		To:        dates[len(dates)-1],
		DataStart: snapshot.DataStart,
		Daily:     make([]DailyUsage, 0, len(dates)),
		Nodes:     make([]NodeUsage, 0, len(snapshot.Nodes)),
	}
	var totalUp, totalDown, totalWeighted int64
	for _, date := range dates {
		item := byDate[date]
		totalUp += item.UpBytes
		totalDown += item.DownBytes
		totalWeighted += item.WeightedBytes
		out.Daily = append(out.Daily, DailyUsage{
			Date: date, UpBytes: item.UpBytes, DownBytes: item.DownBytes, WeightedBytes: item.WeightedBytes,
		})
	}
	out.Totals = trafficreportTotals{UpBytes: totalUp, DownBytes: totalDown, WeightedBytes: totalWeighted}
	for _, node := range snapshot.Nodes {
		share := 0.0
		if totalWeighted > 0 {
			share = float64(node.WeightedBytes) / float64(totalWeighted)
		}
		out.Nodes = append(out.Nodes, NodeUsage{
			ID: node.ID, Name: node.Name, UpBytes: node.UpBytes, DownBytes: node.DownBytes,
			WeightedBytes: node.WeightedBytes, Share: share, Deleted: node.Deleted,
		})
	}
	return out, totalWeighted
}

func (s *Service) loadPlan(ctx context.Context, id uint64) (*PlanInfo, error) {
	var p PlanInfo
	var months, monthly, period, total sql.NullInt64
	var includeLocal, active int
	var deletedAt sql.NullTime
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, type, months, monthly_traffic, period_traffic, total_traffic,
		       include_local, is_active, deleted_at
		FROM plans WHERE id = ?`, id).Scan(&p.ID, &p.Name, &p.Type, &months, &monthly,
		&period, &total, &includeLocal, &active, &deletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询用户套餐失败: %w", err)
	}
	p.Months = nullInt64Ptr(months)
	p.MonthlyTraffic = nullInt64Ptr(monthly)
	p.PeriodTraffic = nullInt64Ptr(period)
	p.TotalTraffic = nullInt64Ptr(total)
	p.IncludeLocal = includeLocal != 0
	p.IsActive = active != 0
	p.DeletedAt = timePtr(deletedAt)
	return &p, nil
}

func (s *Service) loadBalanceLogs(ctx context.Context, userID uint64, out *BalanceInfo) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, amount, type, order_id, balance_after, COALESCE(note, ''), created_at
		FROM balance_logs WHERE user_id = ? ORDER BY id DESC LIMIT 20`, userID)
	if err != nil {
		return fmt.Errorf("查询余额流水失败: %w", err)
	}
	defer rows.Close()
	out.RecentLogs = []BalanceLog{}
	for rows.Next() {
		var item BalanceLog
		var orderID sql.NullInt64
		var createdAt sql.NullTime
		if err := rows.Scan(&item.ID, &item.AmountCents, &item.Type, &orderID,
			&item.BalanceAfter, &item.Note, &createdAt); err != nil {
			return fmt.Errorf("读取余额流水失败: %w", err)
		}
		item.OrderID = uint64Ptr(orderID)
		item.CreatedAt = timePtr(createdAt)
		out.RecentLogs = append(out.RecentLogs, item)
	}
	return rows.Err()
}

func (s *Service) loadOrders(ctx context.Context, userID uint64, out *OrdersInfo) error {
	out.Limit = 20
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM orders WHERE user_id = ?", userID).
		Scan(&out.Total); err != nil {
		return fmt.Errorf("统计用户订单失败: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT o.id, o.order_no, o.order_type, o.plan_id,
		       COALESCE(NULLIF(o.plan_name_snapshot, ''), p.name, ''),
		       CAST(o.amount AS CHAR), o.currency, o.status, o.paid_at, o.created_at
		FROM orders o
		LEFT JOIN plans p ON p.id = o.plan_id
		WHERE o.user_id = ? ORDER BY o.id DESC LIMIT ?`, userID, out.Limit)
	if err != nil {
		return fmt.Errorf("查询用户订单失败: %w", err)
	}
	defer rows.Close()
	out.Items = []OrderRecord{}
	for rows.Next() {
		var item OrderRecord
		var planID sql.NullInt64
		var paidAt, createdAt sql.NullTime
		if err := rows.Scan(&item.ID, &item.OrderNo, &item.Type, &planID, &item.PlanName,
			&item.Amount, &item.Currency, &item.Status, &paidAt, &createdAt); err != nil {
			return fmt.Errorf("读取用户订单失败: %w", err)
		}
		item.PlanID = uint64Ptr(planID)
		item.PaidAt = timePtr(paidAt)
		item.CreatedAt = timePtr(createdAt)
		out.Items = append(out.Items, item)
	}
	return rows.Err()
}

func (s *Service) loadAssignedNodes(ctx context.Context, userID uint64, out *[]AssignedNode) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT n.id, COALESCE(n.name, ''), COALESCE(n.status, ''), n.enabled, n.deleted_at
		FROM user_nodes un JOIN nodes n ON n.id = un.node_id
		WHERE un.user_id = ? ORDER BY n.id`, userID)
	if err != nil {
		return fmt.Errorf("查询用户绑定节点失败: %w", err)
	}
	defer rows.Close()
	*out = []AssignedNode{}
	for rows.Next() {
		var item AssignedNode
		var enabled int
		var deletedAt sql.NullTime
		if err := rows.Scan(&item.NodeID, &item.Name, &item.Status, &enabled, &deletedAt); err != nil {
			return fmt.Errorf("读取用户绑定节点失败: %w", err)
		}
		item.Enabled = enabled != 0
		item.DeletedAt = timePtr(deletedAt)
		*out = append(*out, item)
	}
	return rows.Err()
}

func (s *Service) loadSnapshots(ctx context.Context, userID uint64, out *[]SnapshotInfo) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT ts.node_id, COALESCE(n.name, CONCAT('节点 #', ts.node_id)),
		       ts.upload, ts.download, ts.updated_at
		FROM traffic_snapshots ts LEFT JOIN nodes n ON n.id = ts.node_id
		WHERE ts.user_id = ? ORDER BY ts.node_id LIMIT 100`, userID)
	if err != nil {
		return fmt.Errorf("查询流量快照失败: %w", err)
	}
	defer rows.Close()
	*out = []SnapshotInfo{}
	for rows.Next() {
		var item SnapshotInfo
		var updatedAt sql.NullTime
		if err := rows.Scan(&item.NodeID, &item.NodeName, &item.Upload, &item.Download, &updatedAt); err != nil {
			return fmt.Errorf("读取流量快照失败: %w", err)
		}
		item.UpdatedAt = timePtr(updatedAt)
		*out = append(*out, item)
	}
	return rows.Err()
}

func (s *Service) loadDevices(ctx context.Context, userID uint64, out *[]DeviceInfo) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT hwid, COALESCE(os, ''), COALESCE(device_model, ''), request_count,
		       first_seen_at, last_seen_at
		FROM client_hwids WHERE user_id = ? ORDER BY last_seen_at DESC LIMIT 20`, userID)
	if err != nil {
		return fmt.Errorf("查询用户设备失败: %w", err)
	}
	defer rows.Close()
	*out = []DeviceInfo{}
	for rows.Next() {
		var item DeviceInfo
		var firstSeen, lastSeen sql.NullTime
		if err := rows.Scan(&item.HWID, &item.OS, &item.DeviceModel, &item.RequestCount,
			&firstSeen, &lastSeen); err != nil {
			return fmt.Errorf("读取用户设备失败: %w", err)
		}
		item.FirstSeenAt = timePtr(firstSeen)
		item.LastSeenAt = timePtr(lastSeen)
		*out = append(*out, item)
	}
	return rows.Err()
}

func (s *Service) loadRebates(ctx context.Context, userID uint64, out *RebatesInfo) error {
	if err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(CASE WHEN inviter_id = ? THEN amount ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN invitee_id = ? THEN amount ELSE 0 END), 0)
		FROM affiliate_rebates WHERE inviter_id = ? OR invitee_id = ?`,
		userID, userID, userID, userID).Scan(&out.AsInviterTotalCents, &out.AsInviteeTotalCents); err != nil {
		return fmt.Errorf("统计用户返佣失败: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, order_no, amount, CAST(rate AS CHAR), inviter_id, invitee_id, created_at
		FROM affiliate_rebates WHERE inviter_id = ? OR invitee_id = ?
		ORDER BY id DESC LIMIT 20`, userID, userID)
	if err != nil {
		return fmt.Errorf("查询用户返佣失败: %w", err)
	}
	defer rows.Close()
	out.Recent = []RebateRecord{}
	for rows.Next() {
		var item RebateRecord
		var createdAt sql.NullTime
		if err := rows.Scan(&item.ID, &item.OrderNo, &item.AmountCents, &item.Rate,
			&item.InviterID, &item.InviteeID, &createdAt); err != nil {
			return fmt.Errorf("读取用户返佣失败: %w", err)
		}
		if item.InviterID == userID {
			item.Side = "inviter"
		} else {
			item.Side = "invitee"
		}
		item.CreatedAt = timePtr(createdAt)
		out.Recent = append(out.Recent, item)
	}
	return rows.Err()
}

func (s *Service) loadCodes(ctx context.Context, userID uint64, out *[]CodeInfo) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, code, source, CAST(discount AS CHAR), status, max_uses, used_count,
		       expires_at, COALESCE(note, ''), created_at
		FROM discount_codes WHERE user_id = ? ORDER BY id DESC LIMIT 20`, userID)
	if err != nil {
		return fmt.Errorf("查询用户卡码失败: %w", err)
	}
	defer rows.Close()
	*out = []CodeInfo{}
	for rows.Next() {
		var item CodeInfo
		var expiresAt, createdAt sql.NullTime
		if err := rows.Scan(&item.ID, &item.Code, &item.Source, &item.Discount, &item.Status,
			&item.MaxUses, &item.UsedCount, &expiresAt, &item.Note, &createdAt); err != nil {
			return fmt.Errorf("读取用户卡码失败: %w", err)
		}
		item.ExpiresAt = timePtr(expiresAt)
		item.CreatedAt = timePtr(createdAt)
		*out = append(*out, item)
	}
	return rows.Err()
}

func (s *Service) loadGiftcards(ctx context.Context, userID uint64, out *[]GiftcardUse) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, value, used_at FROM giftcards WHERE used_by = ? ORDER BY used_at DESC LIMIT 20`, userID)
	if err != nil {
		return fmt.Errorf("查询用户礼品卡失败: %w", err)
	}
	defer rows.Close()
	*out = []GiftcardUse{}
	for rows.Next() {
		var item GiftcardUse
		var usedAt sql.NullTime
		if err := rows.Scan(&item.ID, &item.Name, &item.ValueCents, &usedAt); err != nil {
			return fmt.Errorf("读取用户礼品卡失败: %w", err)
		}
		item.UsedAt = timePtr(usedAt)
		*out = append(*out, item)
	}
	return rows.Err()
}
