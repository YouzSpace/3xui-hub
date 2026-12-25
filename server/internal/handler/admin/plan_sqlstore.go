package admin

// PlanStore 的 database/sql 实现（套餐域）。

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

// NewPlanSQLStore 用已有连接池构造套餐域的 PlanStore。
func NewPlanSQLStore(db *sql.DB) PlanStore {
	return &planSQLStore{db: db}
}

type planSQLStore struct {
	db *sql.DB
}

// planSelectColumns 是套餐自身的列（带 p. 前缀，读路径统一用 PlanPage/PlanAll）。
const planSelectColumns = `p.id, p.name, p.type, p.months, p.monthly_traffic, p.period_traffic, p.total_traffic,
	p.price, p.reset_price, p.reset_enabled, p.is_active, p.include_local, p.third_party_sub_ids, p.region_ids, p.plan_grants,
	p.created_at, p.deleted_at`

// planFrom 是读路径的 FROM 子句（与 planSelectColumns 成对使用）。
const planFrom = ` FROM plans p`

func scanPlanRow(row interface{ Scan(...any) error }) (*PlanRow, error) {
	var (
		p            PlanRow
		months       sql.NullInt64
		monthly      sql.NullInt64
		period       sql.NullInt64
		total        sql.NullInt64
		price        sql.NullString
		resetPrice   sql.NullString
		resetEnabled int
		isActive     int
		includeLcl   int
		subIDs       sql.NullString
		regionIDs    sql.NullString
		planGrants   sql.NullString
		createdAt    sql.NullTime
		deletedAt    sql.NullTime
	)
	if err := row.Scan(&p.ID, &p.Name, &p.Type, &months, &monthly, &period, &total,
		&price, &resetPrice, &resetEnabled, &isActive, &includeLcl, &subIDs, &regionIDs, &planGrants,
		&createdAt, &deletedAt); err != nil {
		return nil, err
	}
	p.Months = nullIntPtr(months)
	p.MonthlyTraffic = nullIntPtr(monthly)
	p.PeriodTraffic = nullIntPtr(period)
	p.TotalTraffic = nullIntPtr(total)
	if price.Valid {
		p.Price = price.String
	} else {
		p.Price = "0.00"
	}
	if resetPrice.Valid {
		p.ResetPrice = resetPrice.String
	} else {
		p.ResetPrice = "0.00"
	}
	p.ResetEnabled = resetEnabled != 0
	p.IsActive = isActive != 0
	p.IncludeLocal = includeLcl != 0
	p.ThirdPartySubIDs = jsonIntList(nullStrPtr(subIDs))
	if p.ThirdPartySubIDs == nil {
		p.ThirdPartySubIDs = []int64{}
	}
	// 地区（#地区功能-15）：NULL = 不限地区，读出来就是 nil（空数组也是 nil）。
	p.RegionIDs = jsonIntList(nullStrPtr(regionIDs))
	// 组级严格控制勾选（plan_grants）：NULL / 坏 JSON = 空（只拿裸机 + 默认组）。
	p.PlanGrants = parsePlanGrants(nullStrPtr(planGrants))
	p.CreatedAt = nullTimePtr(createdAt)
	p.DeletedAt = nullTimePtr(deletedAt)
	return &p, nil
}

// parsePlanGrants 解析 plans.plan_grants（JSON {regions,nodes,inbounds}）；NULL/坏数据 = 空。
func parsePlanGrants(raw *string) PlanGrants {
	if raw == nil {
		return PlanGrants{}
	}
	text := strings.TrimSpace(*raw)
	if text == "" || text == "null" {
		return PlanGrants{}
	}
	var obj struct {
		Regions  []int64 `json:"regions"`
		Nodes    []int64 `json:"nodes"`
		Inbounds []int64 `json:"inbounds"`
	}
	if err := json.Unmarshal([]byte(text), &obj); err != nil {
		return PlanGrants{}
	}
	return PlanGrants{Regions: obj.Regions, Nodes: obj.Nodes, Inbounds: obj.Inbounds}
}

// planGrantsValue 把勾选落成可绑定值：空 → NULL（不存空对象）。
func planGrantsValue(g PlanGrants) any {
	if g.IsEmpty() {
		return nil
	}
	b, err := json.Marshal(g)
	if err != nil {
		return nil
	}
	return string(b)
}

func (s *planSQLStore) PlanPage(ctx context.Context, page, perPage int64) ([]PlanRow, int64, error) {
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM plans p WHERE p.deleted_at IS NULL`).Scan(&total); err != nil {
		return nil, 0, err
	}
	if perPage < 1 {
		perPage = 50
	}
	if page < 1 {
		page = 1
	}
	offset := (page - 1) * perPage
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+planSelectColumns+planFrom+` WHERE p.deleted_at IS NULL ORDER BY p.id DESC LIMIT ? OFFSET ?`, perPage, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []PlanRow{}
	for rows.Next() {
		p, err := scanPlanRow(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *p)
	}
	return out, total, rows.Err()
}

func (s *planSQLStore) PlanAll(ctx context.Context) ([]PlanRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+planSelectColumns+planFrom+` WHERE p.deleted_at IS NULL ORDER BY p.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PlanRow{}
	for rows.Next() {
		p, err := scanPlanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (s *planSQLStore) PlanByID(ctx context.Context, id uint64) (*PlanRow, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+planSelectColumns+planFrom+` WHERE p.id = ? AND p.deleted_at IS NULL`, id)
	return scanPlanRow(row)
}

// planByIDAny 读套餐行（含已软删除），只给软删除/清理这类内部路径用。
func (s *planSQLStore) planByIDAny(ctx context.Context, id uint64) (*PlanRow, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+planSelectColumns+planFrom+` WHERE p.id = ?`, id)
	return scanPlanRow(row)
}

func (s *planSQLStore) PlanExists(ctx context.Context, id uint64) (bool, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM plans WHERE id = ? AND deleted_at IS NULL`, id).Scan(&n)
	return n > 0, err
}

func (s *planSQLStore) ThirdPartySubExists(ctx context.Context, id int64) (bool, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM third_party_subs WHERE id = ?`, id).Scan(&n)
	return n > 0, err
}

// RegionExists 是 exists:regions,id 的实现（套餐可用地区，见 plan.go 的 region_ids.*）。
func (s *planSQLStore) RegionExists(ctx context.Context, id int64) (bool, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM regions WHERE id = ?`, id).Scan(&n)
	return n > 0, err
}

// regionIDsValue 把可用地区列表落成可绑定值（#地区功能-15）：
// 空列表 → NULL（不勾地区就是「不限」，与老套餐一致，不存 []）。
func regionIDsValue(ids []int64) any {
	if len(ids) == 0 {
		return nil
	}
	return intListToJSON(ids)
}

// planWriteValues 把 PlanInput 摊成列值（create/update 共用语义）。
//
// 未传的金额不写（create 用 DB 默认 0.00，update 保持旧值）；类型派生字段由
// validatePlan 全部填好，这里一律落库。
func planWriteValues(in PlanInput) (cols []string, args []any) {
	cols = append(cols, "name = ?", "type = ?", "include_local = ?", "third_party_sub_ids = ?")
	args = append(args, in.Name, in.Type, boolToInt(in.IncludeLocal), intListToJSON(in.ThirdPartySubIDs))

	if in.PriceSet {
		cols = append(cols, "price = ?")
		if in.Price != nil {
			args = append(args, *in.Price)
		} else {
			args = append(args, nil)
		}
	}
	if in.ResetPriceSet {
		cols = append(cols, "reset_price = ?")
		if in.ResetPrice != nil {
			args = append(args, *in.ResetPrice)
		} else {
			args = append(args, nil)
		}
	}
	// 自助重置开关：只有请求里带了 reset_enabled 才写（改别的字段时保持原值）。
	if in.ResetEnabledSet {
		cols = append(cols, "reset_enabled = ?")
		if in.ResetEnabled != nil {
			args = append(args, boolToInt(*in.ResetEnabled))
		} else {
			args = append(args, 0)
		}
	}
	cols = append(cols, "months = ?", "monthly_traffic = ?", "period_traffic = ?", "total_traffic = ?")
	args = append(args, nullInt64Value(in.Months), nullInt64Value(in.MonthlyTraffic),
		nullInt64Value(in.PeriodTraffic), nullInt64Value(in.TotalTraffic))

	// 可用地区（#地区功能-15）：只有请求里带了 region_ids 才写（改价格不动地区）。
	if in.RegionIDsSet {
		cols = append(cols, "region_ids = ?")
		args = append(args, regionIDsValue(in.RegionIDs))
	}
	// 组级严格控制勾选：只有请求里带了 plan_grants 才写。
	if in.PlanGrantsSet {
		cols = append(cols, "plan_grants = ?")
		args = append(args, planGrantsValue(in.PlanGrants))
	}
	return cols, args
}

// nullInt64Value 把 int64 指针变成可绑定值（nil → NULL）。
func nullInt64Value(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func (s *planSQLStore) CreatePlan(ctx context.Context, in PlanInput, now time.Time) (*PlanRow, error) {
	price := "0.00"
	if in.PriceSet && in.Price != nil {
		price = *in.Price
	}
	reset := "0.00"
	if in.ResetPriceSet && in.ResetPrice != nil {
		reset = *in.ResetPrice
	}
	resetEnabled := false
	if in.ResetEnabledSet && in.ResetEnabled != nil {
		resetEnabled = *in.ResetEnabled
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO plans
		(name, type, months, monthly_traffic, period_traffic, total_traffic,
		 price, reset_price, reset_enabled, is_active, include_local, third_party_sub_ids, region_ids, plan_grants,
		 created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?)`,
		in.Name, in.Type,
		nullInt64Value(in.Months), nullInt64Value(in.MonthlyTraffic),
		nullInt64Value(in.PeriodTraffic), nullInt64Value(in.TotalTraffic),
		price, reset, boolToInt(resetEnabled),
		boolToInt(in.IncludeLocal), intListToJSON(in.ThirdPartySubIDs), regionIDsValue(in.RegionIDs), planGrantsValue(in.PlanGrants),
		now, now)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return s.PlanByID(ctx, uint64(id))
}

func (s *planSQLStore) UpdatePlan(ctx context.Context, id uint64, in PlanInput, now time.Time) error {
	cols, args := planWriteValues(in)
	cols = append(cols, "updated_at = ?")
	args = append(args, now, id)
	res, err := s.db.ExecContext(ctx, `UPDATE plans SET `+strings.Join(cols, ", ")+` WHERE id = ? AND deleted_at IS NULL`, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *planSQLStore) SetPlanActive(ctx context.Context, id uint64, active bool, now time.Time) (*PlanRow, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE plans SET is_active = ?, updated_at = ? WHERE id = ? AND deleted_at IS NULL`, boolToInt(active), now, id)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, sql.ErrNoRows
	}
	return s.PlanByID(ctx, id)
}

func (s *planSQLStore) SoftDeletePlan(ctx context.Context, id uint64, now time.Time) (*PlanRow, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE plans SET deleted_at = ?, is_active = 0, updated_at = ? WHERE id = ? AND deleted_at IS NULL`,
		now, now, id)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if n == 0 {
		// 已删过 → 幂等返回现有行；不存在 → planByIDAny 返回 sql.ErrNoRows。
		return s.planByIDAny(ctx, id)
	}
	return s.planByIDAny(ctx, id)
}
