package openapi

// 对外 API 的数据访问层。
//
// 金额一律用整数「分」，和 balance_logs / plans 的口径一致，绝不出现 float64。
// 扣款走事务 + SELECT ... FOR UPDATE，两个请求同时下单不会把余额扣成负数。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	// ErrClientNotFound 对接方不存在或已停用
	ErrClientNotFound = errors.New("api client not found")
	// ErrInsufficientBalance 余额不足
	ErrInsufficientBalance = errors.New("insufficient balance")
	// ErrOrderNotFound 订单不存在或不属于该对接方
	ErrOrderNotFound = errors.New("order not found")
)

// Client 是一个 API 对接方（下游站或自建系统）。
type Client struct {
	ID        uint64
	Name      string
	Platform  string
	APIKey    string
	SecretEnc string // 加密存储，用到时才解（见 auth.go）
	Balance   int64  // 分
	Status    int
	Remark    string

	// AllowedPlans 为 nil/空表示不限，否则只能看到这些套餐 id
	AllowedPlans []int64
	// PlanPrices 渠道自定义价（分），没配的走套餐原价
	PlanPrices map[int64]int64
	// RateLimit 每分钟允许的调用次数，0 = 用全局默认
	RateLimit int
	// IPWhitelist 为空表示不限来源 IP
	IPWhitelist []string

	LastCalledAt *time.Time
}

// Enabled 是否可对外服务。
func (c *Client) Enabled() bool { return c.Status == 1 }

// CanSell 判断这个对接方有没有权限卖某个套餐。
func (c *Client) CanSell(planID int64) bool {
	if len(c.AllowedPlans) == 0 {
		return true
	}
	for _, id := range c.AllowedPlans {
		if id == planID {
			return true
		}
	}
	return false
}

// PriceFor 返回该对接方的成本价（分）：配了渠道价用渠道价，否则用套餐原价。
func (c *Client) PriceFor(planID int64, listPrice int64) int64 {
	if c.PlanPrices != nil {
		if p, ok := c.PlanPrices[planID]; ok && p >= 0 {
			return p
		}
	}
	return listPrice
}

// IPAllowed 校验来源 IP（没配白名单时一律放行）。
func (c *Client) IPAllowed(ip string) bool {
	if len(c.IPWhitelist) == 0 {
		return true
	}
	for _, allowed := range c.IPWhitelist {
		if strings.TrimSpace(allowed) == ip {
			return true
		}
	}
	return false
}

// Store 数据访问。
type Store struct {
	db *sql.DB
}

// NewStore 构造。
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

const clientColumns = "id, name, platform, api_key, api_secret_enc, balance, status, " +
	"COALESCE(allowed_plans,''), COALESCE(plan_prices,''), rate_limit, " +
	"COALESCE(ip_whitelist,''), remark, last_called_at"

func scanClient(row interface{ Scan(...any) error }) (*Client, error) {
	var (
		c                        Client
		allowed, prices, ipWhite string
		lastCalled               sql.NullTime
	)
	if err := row.Scan(&c.ID, &c.Name, &c.Platform, &c.APIKey, &c.SecretEnc, &c.Balance,
		&c.Status, &allowed, &prices, &c.RateLimit, &ipWhite, &c.Remark, &lastCalled); err != nil {
		return nil, err
	}
	if allowed != "" {
		_ = json.Unmarshal([]byte(allowed), &c.AllowedPlans)
	}
	if prices != "" {
		_ = json.Unmarshal([]byte(prices), &c.PlanPrices)
	}
	if ipWhite != "" {
		for _, s := range strings.Split(ipWhite, ",") {
			if s = strings.TrimSpace(s); s != "" {
				c.IPWhitelist = append(c.IPWhitelist, s)
			}
		}
	}
	if lastCalled.Valid {
		c.LastCalledAt = &lastCalled.Time
	}
	return &c, nil
}

// FindByKey 按 API Key 取对接方（认证用）。停用的也返回，由调用方判断并给出明确错误。
func (s *Store) FindByKey(ctx context.Context, key string) (*Client, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, ErrClientNotFound
	}
	row := s.db.QueryRowContext(ctx,
		"SELECT "+clientColumns+" FROM api_clients WHERE api_key = ?", key)
	c, err := scanClient(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrClientNotFound
		}
		return nil, err
	}
	return c, nil
}

// Get 按 id 取对接方。
func (s *Store) Get(ctx context.Context, id uint64) (*Client, error) {
	row := s.db.QueryRowContext(ctx,
		"SELECT "+clientColumns+" FROM api_clients WHERE id = ?", id)
	c, err := scanClient(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrClientNotFound
		}
		return nil, err
	}
	return c, nil
}

// TouchLastCalled 记录最后一次调用时间（失败不影响主流程）。
func (s *Store) TouchLastCalled(ctx context.Context, id uint64) {
	_, _ = s.db.ExecContext(ctx,
		"UPDATE api_clients SET last_called_at = NOW() WHERE id = ?", id)
}

// DeductBalance 扣款（下单用）。事务 + 行锁，余额不足直接回滚。
//
// orderID 只用于流水关联，可以为 0。
func (s *Store) DeductBalance(ctx context.Context, clientID uint64, amount int64, orderID uint64, note string) (int64, error) {
	if amount <= 0 {
		return 0, fmt.Errorf("扣款金额必须大于 0，实际 %d", amount)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	var balance int64
	if err := tx.QueryRowContext(ctx,
		"SELECT balance FROM api_clients WHERE id = ? FOR UPDATE", clientID).Scan(&balance); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrClientNotFound
		}
		return 0, err
	}
	if balance < amount {
		return 0, ErrInsufficientBalance
	}
	after := balance - amount

	if _, err := tx.ExecContext(ctx,
		"UPDATE api_clients SET balance = ?, last_called_at = NOW() WHERE id = ?", after, clientID); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO api_client_logs (api_client_id, amount, type, balance_after, order_id, note, created_at) "+
			"VALUES (?, ?, 'order', ?, ?, ?, NOW())",
		clientID, -amount, after, orderID, note); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return after, nil
}

// AddBalance 充值 / 退款（正数加、负数扣）。后台人工操作走这里。
func (s *Store) AddBalance(ctx context.Context, clientID uint64, amount int64, typ, note string, operatorID uint64) (int64, error) {
	if amount == 0 {
		return 0, fmt.Errorf("调账金额不能为 0")
	}
	if strings.TrimSpace(typ) == "" {
		typ = "recharge"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	var balance int64
	if err := tx.QueryRowContext(ctx,
		"SELECT balance FROM api_clients WHERE id = ? FOR UPDATE", clientID).Scan(&balance); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrClientNotFound
		}
		return 0, err
	}
	after := balance + amount
	if after < 0 {
		return 0, ErrInsufficientBalance
	}

	if _, err := tx.ExecContext(ctx,
		"UPDATE api_clients SET balance = ?, updated_at = NOW() WHERE id = ?", after, clientID); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO api_client_logs (api_client_id, amount, type, balance_after, note, operator_id, created_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, NOW())",
		clientID, amount, typ, after, note, operatorID); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return after, nil
}

// BalanceLog 一条对接方余额流水。
type BalanceLog struct {
	ID           uint64
	Amount       int64
	Type         string
	BalanceAfter int64
	OrderID      uint64
	Note         string
	CreatedAt    time.Time
}

// RecentLogs 取最近流水（后台抽屉用）。
func (s *Store) RecentLogs(ctx context.Context, clientID uint64, limit int) ([]BalanceLog, error) {
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, amount, type, balance_after, order_id, note, created_at "+
			"FROM api_client_logs WHERE api_client_id = ? ORDER BY id DESC LIMIT ?", clientID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BalanceLog
	for rows.Next() {
		var l BalanceLog
		var created sql.NullTime
		if err := rows.Scan(&l.ID, &l.Amount, &l.Type, &l.BalanceAfter, &l.OrderID, &l.Note, &created); err != nil {
			return nil, err
		}
		if created.Valid {
			l.CreatedAt = created.Time
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// FindOrderByApiNo 幂等查询：同一个下游订单号在本对接方下是否已经下过单。
func (s *Store) FindOrderByApiNo(ctx context.Context, clientID uint64, apiOrderNo string) (uint64, error) {
	apiOrderNo = strings.TrimSpace(apiOrderNo)
	if apiOrderNo == "" {
		return 0, ErrOrderNotFound
	}
	var id uint64
	err := s.db.QueryRowContext(ctx,
		"SELECT id FROM orders WHERE api_client_id = ? AND api_order_no = ? LIMIT 1",
		clientID, apiOrderNo).Scan(&id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrOrderNotFound
		}
		return 0, err
	}
	return id, nil
}
