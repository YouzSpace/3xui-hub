package openapi

// 下单主流程。
//
// 资金顺序不可颠倒：
//   校验 → 建/找用户 → 扣余额（事务）→ 写订单 → 开通套餐 → 绑节点 → 建 client
// 任何一步失败在扣款之后，都必须退款并把订单标记成 failed，绝不能「扣了钱没开通」。

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	lcrypto "controlhub-server/internal/crypto"

	"controlhub-server/internal/handler/api"
	"controlhub-server/internal/planpurge"
	"controlhub-server/internal/uservisibility"
)

var (
	// ErrUnsupportedQuantity 当前只支持数量 1
	ErrUnsupportedQuantity = errors.New("quantity must be 1")
	// ErrActivateFailed 开通失败（钱已退）
	ErrActivateFailed = errors.New("plan activation failed")
	// ErrEmailNotOwnedByClient 该邮箱账号不属于本对接方，不允许代为续费。
	// 缺这道闸门时，任何持有 api_key 的人填别人的邮箱就能：①拿到对方的 users.token
	// （同时是 /api/login 登录凭据）→ 账号接管；②覆盖对方已付费套餐 → 毁单。
	ErrEmailNotOwnedByClient = errors.New("email belongs to another client's customer")
)

// CreateOrderRequest 下单入参（两个协议层各自翻译成这个结构）。
type CreateOrderRequest struct {
	PlanID     int64
	Email      string
	Quantity   int
	ApiOrderNo string // 下游订单号，幂等键；为空则不幂等（不推荐）
	Password   string // 买家指定密码；为空则服务端随机生成
}

// CreateOrderResult 下单结果。
type CreateOrderResult struct {
	Order    *OrderResult
	Delivery *Delivery
}

// CreateOrder 下单。idempotent：同一个 ApiOrderNo 重复调用返回原订单，不重复扣款。
func (s *Service) CreateOrder(ctx context.Context, client *Client, req CreateOrderRequest) (*CreateOrderResult, error) {
	if client == nil {
		return nil, ErrClientNotFound
	}

	// ① 幂等：这个下游订单号已经下过单，直接返回原单（下游重试不会二次扣款）
	if strings.TrimSpace(req.ApiOrderNo) != "" {
		if existing, err := s.store.FindOrderByApiNo(ctx, client.ID, req.ApiOrderNo); err == nil && existing > 0 {
			o, gerr := s.GetOrder(ctx, client, existing)
			if gerr != nil {
				return nil, gerr
			}
			return &CreateOrderResult{Order: o}, nil
		}
	}

	// ② 套餐 + 权限
	product, err := s.GetProduct(ctx, client, req.PlanID)
	if err != nil {
		return nil, err
	}
	if !product.IsActive {
		return nil, ErrPlanNotFound
	}

	// ③ 买家邮箱（认人：同邮箱续费，新邮箱建号）
	email, err := normalizeEmail(req.Email)
	if err != nil {
		return nil, err
	}

	// ④ 数量：目前只支持 1（多份 = 多次下单，避免一次扣错钱）
	qty := req.Quantity
	if qty <= 0 {
		qty = 1
	}
	if qty != 1 {
		return nil, ErrUnsupportedQuantity
	}

	// ⑤ 金额（该对接方的成本价，分）
	amount := product.Price
	if amount <= 0 {
		return nil, fmt.Errorf("套餐 %d 成本价为 0，请先在后台给该对接方配置价格", product.ID)
	}

	// ⑥ 找/建用户
	userID, isNewUser, plainPassword, err := s.findOrCreateUser(ctx, email, req.Password)
	if err != nil {
		return nil, err
	}
	// 续费（邮箱已存在）必须确认这个账号是本对接方的客户。
	// 放了这道闸门，任何持有 api_key 的人都能用别人的邮箱下单：findOrCreateUser 命中
	// 已有用户即返回其 user_id，buildDelivery 再把这个用户的 users.token 拼成
	// subscription_url 回吐 —— 而 users.token 同时是 /api/login 的登录凭据，等于送账号。
	if !isNewUser {
		var owned int
		oerr := s.db.QueryRowContext(ctx,
			"SELECT 1 FROM orders WHERE user_id = ? AND api_client_id = ? LIMIT 1",
			userID, client.ID).Scan(&owned)
		if oerr != nil {
			if errors.Is(oerr, sql.ErrNoRows) {
				return nil, ErrEmailNotOwnedByClient
			}
			return nil, fmt.Errorf("校验邮箱归属失败: %w", oerr)
		}
	}

	orderNo := s.genOrderNo()

	// ⑦ 扣款（事务 + 行锁，余额不足直接拒）
	if _, err := s.store.DeductBalance(ctx, client.ID, amount, 0,
		"API 下单 "+orderNo+" 套餐 "+product.Name); err != nil {
		return nil, err
	}

	// ⑧ 写订单
	orderID, err := s.insertOrder(ctx, client, userID, product, orderNo, req.ApiOrderNo, amount)
	if err != nil {
		// 订单没写成功 → 把钱退回去，余额不能悬空
		if _, rerr := s.store.AddBalance(ctx, client.ID, amount, "refund",
			"下单写库失败退款 "+orderNo, 0); rerr != nil {
			s.logger.Printf("openapi: 退款失败（需人工处理）client=%d order=%s amount=%d err=%v",
				client.ID, orderNo, amount, rerr)
		}
		// 唯一索引撞车 = 同一个下游订单号的另一个请求已经建好单了。
		// 这次的钱刚退回去，把已存在的那一单原样返回，下游看到的应该是成功而不是 500。
		if isDuplicateKeyErr(err) && strings.TrimSpace(req.ApiOrderNo) != "" {
			if existing, ferr := s.store.FindOrderByApiNo(ctx, client.ID, req.ApiOrderNo); ferr == nil && existing > 0 {
				if o, gerr := s.GetOrder(ctx, client, existing); gerr == nil {
					s.logger.Printf("openapi: 并发同号撞车，返回已存在订单 client=%d api_order_no=%s order=%d",
						client.ID, req.ApiOrderNo, existing)
					return &CreateOrderResult{Order: o}, nil
				}
			}
		}
		return nil, err
	}

	var oldVisibility uservisibility.Scope
	if s.captureVisibility != nil {
		oldVisibility, err = s.captureVisibility(ctx, userID)
		if err != nil {
			s.logger.Printf("openapi: 抓取旧可见范围失败 order=%s user=%d err=%v", orderNo, userID, err)
			oldVisibility = uservisibility.Scope{}
		}
	}

	// ⑨ 开通套餐
	if err := s.activatePlan(ctx, userID, product.ID); err != nil {
		s.failOrder(ctx, client, orderID, orderNo, amount, "开通失败: "+err.Error())
		return nil, fmt.Errorf("%w: %w", ErrActivateFailed, err)
	}

	// ⑩ 先清不再适用的绑定，再补分配，最后按新旧可见差集下发。
	s.finishActivation(ctx, orderNo, userID, oldVisibility)

	order, err := s.GetOrder(ctx, client, orderID)
	if err != nil {
		return nil, err
	}

	delivery := s.buildDelivery(ctx, userID, email, plainPassword, isNewUser)
	order.Delivery = delivery
	// 存快照：下游轮询查单（getOrder）时拿得到密码、订阅链接和 is_new_user。
	s.saveDelivery(ctx, orderID, delivery)
	return &CreateOrderResult{Order: order, Delivery: delivery}, nil
}

func (s *Service) finishActivation(ctx context.Context, orderNo string, userID uint64, oldVisibility uservisibility.Scope) {
	if s.pruneNodes != nil {
		if _, perr := s.pruneNodes(ctx, userID); perr != nil {
			s.logger.Printf("openapi: 清理旧绑定失败 order=%s user=%d err=%v", orderNo, userID, perr)
		}
	}
	if s.assignNodes != nil {
		if aerr := s.assignNodes(ctx, userID); aerr != nil {
			s.logger.Printf("openapi: 绑节点失败 order=%s user=%d err=%v", orderNo, userID, aerr)
		}
	}
	if s.deliverUserAccess != nil {
		change := uservisibility.Change{
			OldScope:      oldVisibility,
			SyncRetained:  true,
			EnsureEnabled: true,
		}
		if derr := s.deliverUserAccess(ctx, userID, change); derr != nil {
			s.logger.Printf("openapi: 下发节点失败 order=%s user=%d err=%v", orderNo, userID, derr)
		}
	}
}

// saveDelivery 把交付信息加密后存到订单行。
// 下游一般「下单时拿不到交付内容，靠轮询 getOrder」，所以必须落库，
// 否则第二次查单重建 delivery 时密码和 is_new_user 就丢了。
func (s *Service) saveDelivery(ctx context.Context, orderID uint64, d *Delivery) {
	if d == nil || orderID == 0 || len(s.appKey) == 0 {
		return
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return
	}
	enc, err := lcrypto.EncryptString(string(raw), s.appKey)
	if err != nil {
		s.logger.Printf("openapi: 加密交付信息失败 order=%d err=%v", orderID, err)
		return
	}
	if _, err := s.db.ExecContext(ctx,
		"UPDATE orders SET delivery_enc = ?, updated_at = NOW() WHERE id = ?", enc, orderID); err != nil {
		s.logger.Printf("openapi: 保存交付信息失败 order=%d err=%v", orderID, err)
	}
}

// loadDelivery 读订单里存的交付快照，没有或解不开返回 nil。
func (s *Service) loadDelivery(ctx context.Context, orderID uint64) *Delivery {
	if orderID == 0 || len(s.appKey) == 0 {
		return nil
	}
	var enc sql.NullString
	if err := s.db.QueryRowContext(ctx,
		"SELECT COALESCE(delivery_enc,'') FROM orders WHERE id = ?", orderID).Scan(&enc); err != nil || enc.String == "" {
		return nil
	}
	plain, err := lcrypto.DecryptString(enc.String, s.appKey)
	if err != nil {
		return nil
	}
	var d Delivery
	if err := json.Unmarshal([]byte(plain), &d); err != nil {
		return nil
	}
	if d.Email == "" {
		return nil
	}
	return &d
}

// failOrder 开通失败时把订单标 failed 并把钱退回对接方余额。
func (s *Service) failOrder(ctx context.Context, client *Client, orderID uint64, orderNo string, amount int64, reason string) {
	if _, err := s.db.ExecContext(ctx,
		"UPDATE orders SET status = 'failed', updated_at = NOW() WHERE id = ?", orderID); err != nil {
		s.logger.Printf("openapi: 标记订单失败出错 order=%s err=%v", orderNo, err)
	}
	if _, err := s.store.AddBalance(ctx, client.ID, amount, "refund", "开通失败退款 "+orderNo+" "+reason, 0); err != nil {
		s.logger.Printf("openapi: 退款失败（需人工处理）client=%d order=%s amount=%d err=%v",
			client.ID, orderNo, amount, err)
	}
}

// findOrCreateUser 按邮箱找用户，没有就建号。
// 返回 (用户 id, 是否新建, 明文密码)。续费时明文密码为空。
func (s *Service) findOrCreateUser(ctx context.Context, email, wantPassword string) (uint64, bool, string, error) {
	var id uint64
	err := s.db.QueryRowContext(ctx,
		"SELECT id FROM users WHERE email = ? ORDER BY id LIMIT 1", email).Scan(&id)
	if err == nil {
		return id, false, "", nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, false, "", err
	}

	// 新号：密码优先用买家指定的，没给就随机 12 位
	plain := strings.TrimSpace(wantPassword)
	if plain == "" {
		plain = randomPassword(12)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	if err != nil {
		return 0, false, "", err
	}

	now := time.Now().UTC().Truncate(time.Second)
	res, err := s.db.ExecContext(ctx,
		"INSERT INTO users (email, password, token, uuid, protocol, enabled, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, 'vless', 1, ?, ?)",
		email, string(hash), "sub_"+randomHex(16), newUUIDv4(), now, now)
	if err != nil {
		// 并发下可能有人抢先建了同一个邮箱，再查一次
		var raceID uint64
		if qerr := s.db.QueryRowContext(ctx,
			"SELECT id FROM users WHERE email = ? LIMIT 1", email).Scan(&raceID); qerr == nil {
			return raceID, false, "", nil
		}
		return 0, false, "", err
	}
	newID, err := res.LastInsertId()
	if err != nil {
		return 0, false, "", err
	}
	return uint64(newID), true, plain, nil
}

// activatePlan 开通套餐：复用支付链路的计算口径和写入实现。
func (s *Service) activatePlan(ctx context.Context, userID uint64, planID int64) error {
	var oldPlanID sql.NullInt64
	if err := s.db.QueryRowContext(ctx,
		"SELECT plan_id FROM users WHERE id = ?", userID).Scan(&oldPlanID); err != nil {
		return fmt.Errorf("读取用户原套餐失败: %w", err)
	}
	var (
		p                              api.PlanRow
		months, monthly, period, total sql.NullInt64
		isActive                       int
		price, resetPrice              string
		includeLocal                   int
	)
	err := s.db.QueryRowContext(ctx,
		"SELECT id, name, type, is_active, months, monthly_traffic, period_traffic, total_traffic, "+
			"price, COALESCE(reset_price,'0'), COALESCE(include_local,1) FROM plans WHERE id = ? AND deleted_at IS NULL",
		planID).Scan(&p.ID, &p.Name, &p.Type, &isActive, &months, &monthly, &period,
		&total, &price, &resetPrice, &includeLocal)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPlanNotFound
		}
		return err
	}
	p.IsActive = isActive == 1
	p.Months = months
	p.MonthlyTraffic = monthly
	p.PeriodTraffic = period
	p.TotalTraffic = total
	p.Price = price
	p.ResetPrice = resetPrice
	p.IncludeLocal = includeLocal == 1

	fields := api.BuildPlanFields(&p, s.now())
	if err := s.payStore.ApplyPlanFields(ctx, userID, fields); err != nil {
		return err
	}
	if oldPlanID.Valid && uint64(oldPlanID.Int64) != p.ID {
		if _, perr := planpurge.PurgeIfUnused(ctx, s.db, uint64(oldPlanID.Int64)); perr != nil {
			s.logger.Printf("openapi: 清理旧套餐失败 user=%d plan=%d: %v", userID, oldPlanID.Int64, perr)
		}
	}
	return nil
}

// insertOrder 写一条 orders 记录（来源标记成 API，便于对账）。
func (s *Service) insertOrder(ctx context.Context, client *Client, userID uint64, product *Product,
	orderNo, apiOrderNo string, amount int64) (uint64, error) {
	now := time.Now().UTC().Truncate(time.Second)
	amountDec := centsToDecimal(amount)

	var apiNo any
	if strings.TrimSpace(apiOrderNo) != "" {
		apiNo = strings.TrimSpace(apiOrderNo)
	}

	res, err := s.db.ExecContext(ctx,
		"INSERT INTO orders (order_no, user_id, order_type, plan_id, amount, original_amount, "+
			"discount_code_id, discount_amount, status, payment_config_id, payment_driver_type, "+
			"trade_no, paid_at, pay_ip, created_at, updated_at, api_client_id, api_order_no) "+
			"VALUES (?, ?, 'plan', ?, ?, ?, NULL, NULL, 'paid', NULL, 'api', NULL, ?, '', ?, ?, ?, ?)",
		// 10 个占位符：order_no, user_id, plan_id, amount, original_amount,
		//             paid_at, created_at, updated_at, api_client_id, api_order_no
		orderNo, userID, product.ID, amountDec, amountDec, now, now, now, client.ID, apiNo)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return uint64(id), nil
}

// buildDelivery 组装交付信息（买家拿它登录面板）。
func (s *Service) buildDelivery(ctx context.Context, userID uint64, email, plainPassword string, isNew bool) *Delivery {
	d := &Delivery{
		Email:     email,
		Password:  plainPassword, // 只有新建号才有值，续费为空
		IsNewUser: isNew,
	}
	var expired sql.NullTime
	if err := s.db.QueryRowContext(ctx,
		"SELECT expired_at FROM users WHERE id = ?", userID).Scan(&expired); err == nil && expired.Valid {
		d.ExpiredAt = expired.Time.Format("2006-01-02")
	}
	if base := s.siteBaseURL(ctx); base != "" {
		d.LoginURL = base
	}
	// 订阅链接：买家拿到就能直接导入客户端，这是交付里最有用的东西。
	// 站点配了 sub_public_url 就用它拼（登录地址不动）；没配——包括读配置失败——
	// 仍用 siteBaseURL，输出与改造前逐字节一致。
	pub := s.publicSubBase(ctx)
	if pub != "" || d.LoginURL != "" {
		var token string
		if err := s.db.QueryRowContext(ctx,
			"SELECT COALESCE(token,'') FROM users WHERE id = ?", userID).Scan(&token); err == nil {
			d.SubscriptionURL = subscriptionURL(pub, d.LoginURL, token)
		}
	}
	return d
}

// subscriptionURL 拼交付里的订阅绝对地址：sub_public_url 优先，
// 没配则沿用站点地址（siteBaseURL 的结果）；两者都没有或 token 为空 → 空串。
func subscriptionURL(publicBase, siteBase, token string) string {
	if token == "" {
		return ""
	}
	if publicBase != "" {
		return publicBase + "/api/sub/" + token
	}
	if siteBase == "" {
		return ""
	}
	return strings.TrimRight(siteBase, "/") + "/api/sub/" + token
}

// publicSubBase 读 site_configs.sub_public_url 并归一化。
//
// 读配置失败只记日志、返回空串：交付不能因为一次配置查询失败而缺订阅链接，
// 退回 siteBaseURL 拼法（改造前行为）。
func (s *Service) publicSubBase(ctx context.Context) string {
	var v sql.NullString
	err := s.db.QueryRowContext(ctx,
		"SELECT value FROM site_configs WHERE `key` = ?", "sub_public_url").Scan(&v)
	if err != nil {
		// sql.ErrNoRows = 没配过这个键，属于正常状态，不刷日志。
		if !errors.Is(err, sql.ErrNoRows) {
			s.logger.Printf("openapi: 读取订阅公开地址失败，交付按站点地址拼: %v", err)
		}
		return ""
	}
	return subPublicBase(v.String)
}

// subPublicBase 归一化站点对外公开地址（site_configs.sub_public_url）。
//
// 规则（admin / task / openapi 三处是同一份实现，必须逐字符一致）：
//   - 去首尾空白；
//   - 不含 "://" 视为裸域名，先补 "https://"；
//   - 末尾的 '/' 全部去掉；
//   - 归一化后只剩 scheme（误配 "https://"、"/"）→ 返回空串当没配。
//
// 返回空串表示没配：调用方必须保持改造前的行为（主域名 / 相对路径），
// 不能因为配了个坏值把订阅链接拼成 https:///api/sub/...
func subPublicBase(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	s = strings.TrimRight(s, "/")
	if s == "https:" || s == "http:" {
		return ""
	}
	return s
}

// siteBaseURL 取站点地址（交付信息里给买家直接用）。
//
// 没有 site_url 这个配置项，改用域名表里启用中的主域名（is_primary 优先）。
// 有证书的走 https，没配证书的降级 http —— 买家点开就能到登录页。
func (s *Service) siteBaseURL(ctx context.Context) string {
	var (
		domain  string
		sslStat sql.NullString
	)
	err := s.db.QueryRowContext(ctx,
		"SELECT domain, ssl_status FROM domains WHERE enabled = 1 "+
			"ORDER BY is_primary DESC, id LIMIT 1").Scan(&domain, &sslStat)
	if err != nil {
		return ""
	}
	domain = strings.TrimRight(strings.TrimSpace(domain), "/")
	if domain == "" {
		return ""
	}
	if strings.HasPrefix(domain, "http://") || strings.HasPrefix(domain, "https://") {
		return domain
	}
	scheme := "https://"
	if st := strings.ToLower(strings.TrimSpace(sslStat.String)); st == "" || st == "none" || st == "failed" {
		scheme = "http://"
	}
	return scheme + domain
}

// ---- 随机工具 ----

// genOrderNo 与支付链路同格式：14 位时间 + 6 位随机。
func (s *Service) genOrderNo() string {
	return s.now().UTC().Format("20060102150405") + fmt.Sprintf("%06d", randInt(1000000))
}

func randInt(max int) int {
	if max <= 0 {
		return 0
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(max)))
	if err != nil {
		return int(time.Now().UnixNano() % int64(max))
	}
	return int(n.Int64())
}

// isDuplicateKeyErr 判断是否唯一键冲突（MySQL 1062 Duplicate entry）。
//
// 下单靠 (api_client_id, api_order_no) 的唯一索引兜幂等：并发同号时第二个
// 请求会在写库这一步被拒，此时应当返回已存在的那一单，而不是抛 500。
func isDuplicateKeyErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate entry") || strings.Contains(msg, "error 1062")
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

// randomPassword 生成 n 位随机密码（去掉容易看错的 0O1lI）。
func randomPassword(n int) string {
	const alphabet = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	out := make([]byte, n)
	for i := range out {
		out[i] = alphabet[randInt(len(alphabet))]
	}
	return string(out)
}

// newUUIDv4 标准 v4 UUID（小写，8-4-4-4-12）。
func newUUIDv4() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%016x-0000-4000-8000-000000000000", time.Now().UnixNano())
	}
	b[6] = (b[6] & 0x0F) | 0x40
	b[8] = (b[8] & 0x3F) | 0x80
	var dst [36]byte
	hex.Encode(dst[0:8], b[0:4])
	dst[8] = '-'
	hex.Encode(dst[9:13], b[4:6])
	dst[13] = '-'
	hex.Encode(dst[14:18], b[6:8])
	dst[18] = '-'
	hex.Encode(dst[19:23], b[8:10])
	dst[23] = '-'
	hex.Encode(dst[24:36], b[10:16])
	return string(dst[:])
}
