package openapi

// 对外 API 的核心业务。
//
// 两个协议层（通用 OpenAPI / 独角兽）只是「认证方式」和「响应形状」不同，
// 底下的查商品、下单、扣余额、开通、退款都走这里，不重复实现。
//
// 下单的资金顺序（不能颠倒）：
//   校验套餐与权限 → 扣余额（事务）→ 写订单 → 开通套餐 → 绑节点
// 开通失败必须把钱退回去（订单标记失败），绝不能「扣了钱没开通」。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"controlhub-server/internal/handler/api"
)

var (
	// ErrPlanNotFound 套餐不存在或已停用
	ErrPlanNotFound = errors.New("plan not found")
	// ErrPlanNotAllowed 该对接方没有这个套餐的销售权限
	ErrPlanNotAllowed = errors.New("plan not allowed for this client")
	// ErrInvalidEmail 下单邮箱非法
	ErrInvalidEmail = errors.New("invalid email")
	// ErrUserExists 老用户走「必须已有账号」策略时会用到（当前不启用）
	ErrUserExists = errors.New("user already exists")
	// ErrUserNotOwned 邮箱命中的用户不属于当前对接方。
	//
	// 对外 API 允许「同邮箱续费」，但用户必须是由该对接方创建的：否则任何持有
	// 有效 API 凭证的下游都能拿别人的邮箱下单，并借交付信息拿到对方的订阅 token
	// （订阅 token 同时是登录凭据）。归属记在 users.api_client_id。
	ErrUserNotOwned = errors.New("user not owned by this client")
)

// userOwnedByClient 判断用户是否归该对接方所有。
//
// clientID=0 是面板自营/管理员创建的用户，永远不对接给任何 API 对接方；
// 因此这里要求两边都非 0 且相等。
func userOwnedByClient(ownerID, clientID uint64) bool {
	return ownerID != 0 && clientID != 0 && ownerID == clientID
}

// Deps 是 Service 的依赖。
type Deps struct {
	DB     *sql.DB
	AppKey []byte
	Logger *log.Logger

	// AssignNodes 套餐生效后按地区给用户绑节点（复用支付链路同一个调度器）。
	AssignNodes func(ctx context.Context, userID uint64) error
	// PruneNodes 换套餐后清掉新套餐不允许地区的绑定。
	PruneNodes func(ctx context.Context, userID uint64) (int64, error)
	// Provisioner 新建用户后下发节点 client（3x-ui / 裸内核）。
	// 为空时跳过，客户端由后台任务补建。
	Provisioner api.Provisioner
}

// Service 对外 API 的业务入口。
type Service struct {
	db     *sql.DB
	store  *Store
	appKey []byte
	logger *log.Logger

	assignNodes func(ctx context.Context, userID uint64) error
	pruneNodes  func(ctx context.Context, userID uint64) (int64, error)
	provisioner api.Provisioner

	// payStore 复用支付链路的 ApplyPlanFields，保证开通口径完全一致。
	payStore *api.PaymentSQLStore

	now func() time.Time
}

// NewService 构造。
func NewService(d Deps) *Service {
	if d.DB == nil {
		panic("openapi: DB 不能为空")
	}
	logger := d.Logger
	if logger == nil {
		logger = log.Default()
	}
	return &Service{
		db:          d.DB,
		store:       NewStore(d.DB),
		appKey:      d.AppKey,
		logger:      logger,
		assignNodes: d.AssignNodes,
		pruneNodes:  d.PruneNodes,
		provisioner: d.Provisioner,
		payStore:    api.NewPaymentSQLStore(d.DB),
		now:         time.Now,
	}
}

// Store 暴露数据访问（认证中间件要用）。
func (s *Service) Store() *Store { return s.store }

// ---- 商品（= 我们的套餐） ----

// Product 一个对外商品。我们一个套餐就是一件商品，附带一个虚拟 SKU，
// 让下游做 SKU 映射时能对上（协议要求有 SKU，我们套餐本身没有多规格）。
type Product struct {
	ID        int64
	Name      string
	Months    int
	Price     int64 // 分（该对接方的成本价）
	ListPrice int64 // 分（套餐原价，仅用于展示原价划掉）
	TrafficGB int64
	IsActive  bool
	UpdatedAt time.Time
	PlanType  string
	SKUCode   string
}

// ListProducts 返回该对接方有权销售的套餐。
// updatedAfter 非空时只返回该时间之后有变动的（增量同步）。
func (s *Service) ListProducts(ctx context.Context, client *Client, updatedAfter *time.Time, includeInactive bool) ([]Product, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, name, price, type, months, monthly_traffic, period_traffic, total_traffic, "+
			"is_active, updated_at FROM plans ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Product
	for rows.Next() {
		var (
			p                              Product
			price                          string
			planType                       string
			months, monthly, period, total sql.NullInt64
			isActive                       int
			updated                        sql.NullTime
		)
		if err := rows.Scan(&p.ID, &p.Name, &price, &planType, &months, &monthly, &period,
			&total, &isActive, &updated); err != nil {
			return nil, err
		}
		// 权限：没授权的套餐对下游完全不可见
		if !client.CanSell(p.ID) {
			continue
		}
		active := isActive == 1
		if !active && !includeInactive {
			continue
		}
		if updatedAfter != nil && updated.Valid && !updated.Time.After(*updatedAfter) {
			continue
		}
		p.PlanType = planType
		p.Months = int(months.Int64)
		p.ListPrice = decimalToCents(price)
		p.Price = client.PriceFor(p.ID, p.ListPrice)
		// 展示用：周期套餐看周期流量，总量套餐看 total。
		// 库里的单位是**字节**，下游要的是 GB，必须换算，别把字节当 GB 发出去。
		if planType == "period" {
			p.TrafficGB = bytesToGB(period.Int64)
		} else {
			p.TrafficGB = bytesToGB(total.Int64)
		}
		p.IsActive = active
		p.SKUCode = fmt.Sprintf("plan_%d", p.ID)
		if updated.Valid {
			p.UpdatedAt = updated.Time
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetProduct 取单个商品（同样受权限约束）。
func (s *Service) GetProduct(ctx context.Context, client *Client, planID int64) (*Product, error) {
	if !client.CanSell(planID) {
		return nil, ErrPlanNotAllowed
	}
	list, err := s.ListProducts(ctx, client, nil, true)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == planID {
			return &list[i], nil
		}
	}
	return nil, ErrPlanNotFound
}

// decimalToCents 把 decimal(10,2) 的文本（"10.50"）转成整数分。
// 项目约定金额一律用整数分，不经过 float64，避免 0.1+0.2 这类误差。
func decimalToCents(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	neg := false
	if strings.HasPrefix(s, "-") {
		neg = true
		s = s[1:]
	}
	intPart, fracPart := s, ""
	if i := strings.IndexByte(s, '.'); i >= 0 {
		intPart, fracPart = s[:i], s[i+1:]
	}
	// 小数最多两位，缺位补 0，多出的直接截断（金额是两位精度，不会出现第三位）
	for len(fracPart) < 2 {
		fracPart += "0"
	}
	fracPart = fracPart[:2]

	whole, err := strconv.ParseInt(intPart, 10, 64)
	if err != nil {
		return 0
	}
	cents, err := strconv.ParseInt(fracPart, 10, 64)
	if err != nil {
		return 0
	}
	v := whole*100 + cents
	if neg {
		return -v
	}
	return v
}

// centsToDecimal 反过来：1050 → "10.50"（写 orders.amount / plans.price 用）。
func centsToDecimal(cents int64) string {
	neg := cents < 0
	if neg {
		cents = -cents
	}
	out := fmt.Sprintf("%d.%02d", cents/100, cents%100)
	if neg {
		return "-" + out
	}
	return out
}

// ---- 订单查询 ----

// OrderResult 是对外暴露的订单视图。
type OrderResult struct {
	ID         uint64
	OrderNo    string
	ApiOrderNo string
	Status     string
	Amount     int64 // 分
	Currency   string
	PlanID     int64
	PlanName   string
	Email      string
	CreatedAt  time.Time
	PaidAt     *time.Time
	// 交付信息（开通成功时填），下游拿它给买家展示
	Delivery *Delivery
}

// Delivery 交付给买家的账号信息。
type Delivery struct {
	Email           string `json:"email"`
	Password        string `json:"password,omitempty"` // 只在首次开通时返回一次；续费时为空
	LoginURL        string `json:"login_url"`
	SubscriptionURL string `json:"subscription_url,omitempty"` // 订阅链接（买家导入客户端用）
	ExpiredAt       string `json:"expired_at,omitempty"`
	IsNewUser       bool   `json:"is_new_user"`
}

// GetOrder 查单个订单（必须属于该对接方）。
func (s *Service) GetOrder(ctx context.Context, client *Client, orderID uint64) (*OrderResult, error) {
	row := s.db.QueryRowContext(ctx,
		"SELECT o.id, o.order_no, COALESCE(o.api_order_no,''), o.status, o.amount, "+
			"COALESCE(o.plan_id,0), COALESCE(p.name,''), COALESCE(u.email,''), "+
			"COALESCE(u.api_client_id,0), o.created_at, o.paid_at "+
			"FROM orders o "+
			"LEFT JOIN plans p ON p.id = o.plan_id "+
			"LEFT JOIN users u ON u.id = o.user_id "+
			"WHERE o.id = ? AND o.api_client_id = ?", orderID, client.ID)

	var (
		r       OrderResult
		amount  string
		planID  int64
		ownerID uint64
		created sql.NullTime
		paid    sql.NullTime
	)
	if err := row.Scan(&r.ID, &r.OrderNo, &r.ApiOrderNo, &r.Status, &amount, &planID,
		&r.PlanName, &r.Email, &ownerID, &created, &paid); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrOrderNotFound
		}
		return nil, err
	}
	r.Amount = decimalToCents(amount)
	r.Currency = "CNY"
	r.PlanID = planID
	if created.Valid {
		r.CreatedAt = created.Time
	}
	if paid.Valid {
		r.PaidAt = &paid.Time
	}

	// 交付信息：查单时下游要能看到账号、订阅链接和到期时间。
	// 优先读下单时存下的快照（含密码、is_new_user），没有快照才按当前用户重算。
	//
	// 只有用户归该对接方所有时才返回交付信息：历史订单可能是在旧版本漏洞下
	// 用别人的邮箱建的，快照里存着对方的订阅 token；这里再按归属拦一次，
	// 防止旧订单继续通过轮询泄漏凭据。
	if userOwnedByClient(ownerID, client.ID) {
		if d := s.loadDelivery(ctx, orderID); d != nil {
			r.Delivery = d
		} else if r.Email != "" {
			var userID uint64
			if err := s.db.QueryRowContext(ctx,
				"SELECT COALESCE(user_id,0) FROM orders WHERE id = ?", orderID).Scan(&userID); err == nil && userID > 0 {
				if d := s.buildDelivery(ctx, userID, r.Email, "", false); d != nil {
					r.Delivery = d
				}
			}
		}
	}
	return &r, nil
}

// ListOrders 后台用：按对接方列订单。
func (s *Service) ListOrders(ctx context.Context, clientID uint64, limit int) ([]OrderResult, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := "SELECT o.id, o.order_no, COALESCE(o.api_order_no,''), o.status, o.amount, " +
		"COALESCE(o.plan_id,0), COALESCE(p.name,''), COALESCE(u.email,''), o.created_at, o.paid_at " +
		"FROM orders o LEFT JOIN plans p ON p.id = o.plan_id LEFT JOIN users u ON u.id = o.user_id "
	args := []any{}
	if clientID > 0 {
		q += "WHERE o.api_client_id = ? "
		args = append(args, clientID)
	} else {
		q += "WHERE o.api_client_id > 0 "
	}
	q += "ORDER BY o.id DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []OrderResult
	for rows.Next() {
		var (
			r       OrderResult
			amount  string
			planID  int64
			created sql.NullTime
			paid    sql.NullTime
		)
		if err := rows.Scan(&r.ID, &r.OrderNo, &r.ApiOrderNo, &r.Status, &amount, &planID,
			&r.PlanName, &r.Email, &created, &paid); err != nil {
			return nil, err
		}
		r.Amount = decimalToCents(amount)
		r.Currency = "CNY"
		r.PlanID = planID
		if created.Valid {
			r.CreatedAt = created.Time
		}
		if paid.Valid {
			r.PaidAt = &paid.Time
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// bytesToGB 字节转 GB（向下取整；0 或负数原样返回，表示不限量）。
func bytesToGB(b int64) int64 {
	if b <= 0 {
		return b
	}
	return b / (1024 * 1024 * 1024)
}

// normalizeEmail 下单邮箱归一化 + 基本校验。
func normalizeEmail(raw string) (string, error) {
	e := strings.ToLower(strings.TrimSpace(raw))
	if e == "" || !strings.Contains(e, "@") || strings.HasPrefix(e, "@") || strings.HasSuffix(e, "@") {
		return "", ErrInvalidEmail
	}
	if len(e) > 190 {
		return "", ErrInvalidEmail
	}
	return e, nil
}
