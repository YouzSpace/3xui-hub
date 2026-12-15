package api

// 本文件是余额域的业务逻辑（对齐 docs/balance/implementation-plan.md §3.1）。
//
// 分工：本文件只做「判据 + 编排」，事务与 SQL 全在 BalanceStore（balance_sqlstore.go）。
// 只依赖 BalanceStore 接口，因此单测用内存实现就能覆盖余额校验（见 balance_service_test.go）。

import (
	"context"
	"database/sql"
	"strings"
	"time"
	"unicode"
)

// BalanceService 是余额域的业务入口。
type BalanceService struct {
	store  BalanceStore
	now    func() time.Time
	logger loggerLike
}

// NewBalanceService 组装余额服务；now 为空时用 time.Now。
func NewBalanceService(store BalanceStore, now func() time.Time, logger loggerLike) *BalanceService {
	if now == nil {
		now = time.Now
	}
	return &BalanceService{store: store, now: now, logger: logger}
}

// balanceStoreOf 从 PaymentStore 取出余额能力。
//
// 生产实现 *PaymentSQLStore 同时实现 PaymentStore 与 BalanceStore（同一张 *sql.DB），
// 所以支付服务与用户端补充端点都能直接复用已有依赖，不必改构造函数签名。
func balanceStoreOf(store PaymentStore) (BalanceStore, bool) {
	if store == nil {
		return nil, false
	}
	bs, ok := store.(BalanceStore)
	return bs, ok
}

// Current 返回当前余额（分）与最近流水（分页）。
func (s *BalanceService) Current(ctx context.Context, userID uint64, limit, offset int) (int64, []BalanceLog, error) {
	balance, err := s.store.UserBalance(ctx, userID)
	if err != nil {
		return 0, nil, err
	}
	logs, err := s.store.BalanceLogs(ctx, userID, limit, offset)
	if err != nil {
		return 0, nil, err
	}
	return balance, logs, nil
}

// Redeem 兑换码兑换（规划 §3.1.2）。
//
// 码先归一化（去空白 + 转大写）再查库：用户从聊天/邮件里复制过来的码常带空格和小写。
// 限流在 handler（同一个 IP 连续失败会锁定），这里只管码本身。
func (s *BalanceService) Redeem(ctx context.Context, userID uint64, rawCode string) (*RedeemGiftcardResult, error) {
	code := normalizeGiftcardCode(rawCode)
	if code == "" {
		return nil, ErrGiftcardNotFound
	}
	return s.store.RedeemGiftcard(ctx, RedeemGiftcardInput{
		Code:   code,
		UserID: userID,
		Now:    s.now().UTC().Truncate(time.Second),
	})
}

// DeductForOrder 用余额支付一笔订单：校验余额 → 扣款 + 写流水 + 建 paid 订单（事务在 store 内）。
//
// 这里先读一次余额做**预检**（余额不够就不必开事务，也不会有「余额不足」的写放大），
// 真正的并发兜底在事务里：锁住用户行后重算一次，并用 `WHERE balance >= ?` 的条件更新
// 保证不会扣成负数（见 balance_sqlstore.go 的 PayOrderWithBalance）。
func (s *BalanceService) DeductForOrder(ctx context.Context, in BalancePayInput) (*Order, error) {
	if balance, err := s.store.UserBalance(ctx, in.UserID); err != nil {
		return nil, err
	} else if cerr := checkBalance(balance, in.AmountCents); cerr != nil {
		return nil, cerr
	}
	return s.store.PayOrderWithBalance(ctx, in)
}

// Balance 读用户当前余额（分）。
func (s *BalanceService) Balance(ctx context.Context, userID uint64) (int64, error) {
	return s.store.UserBalance(ctx, userID)
}

// FindRecentOrder 查窗口内同用户同套餐的最新余额支付订单（pending/paid）。
func (s *BalanceService) FindRecentOrder(ctx context.Context, userID, planID uint64, since time.Time) (*Order, error) {
	return s.store.FindRecentBalanceOrder(ctx, userID, planID, since)
}

// CreatePendingOrder 创建或复用窗口内的 pending 余额支付订单。
func (s *BalanceService) CreatePendingOrder(ctx context.Context, in BalancePayInput, since time.Time) (*Order, error) {
	return s.store.CreatePendingBalanceOrder(ctx, in, since)
}

// PayPendingOrder 支付 pending 余额订单（幂等：同一订单只会扣款一次）。
func (s *BalanceService) PayPendingOrder(ctx context.Context, orderID uint64, in BalancePayInput) (*Order, bool, error) {
	return s.store.PayPendingBalanceOrder(ctx, orderID, in)
}

// CreditRecharge 充值订单到账：把订单金额加到余额上（幂等，重复回调不会重复加钱）。
// tradeNo 是网关回传的交易号，随到账事务一并落进 orders.trade_no（查单/免费场景为空）。
func (s *BalanceService) CreditRecharge(ctx context.Context, order *Order, tradeNo sql.NullString) (bool, int64, error) {
	cents := mustMoney(order.Amount).cents
	return s.store.CreditRechargeOrder(ctx, CreditRechargeInput{
		OrderID:     order.ID,
		UserID:      order.UserID,
		AmountCents: cents,
		TradeNo:     tradeNo,
		Note:        "余额充值",
		Now:         s.now().UTC().Truncate(time.Second),
	})
}

// checkBalance 是「余额够不够扣」的唯一判据。
//
// 金额为 0 的订单（免费套餐走余额支付）不扣款，直接放行。
// 注意：SQL 侧还有一道 `WHERE balance >= ?` 的条件更新兜底，两处都改了才算绕过校验。
func checkBalance(balanceCents, amountCents int64) error {
	if amountCents > 0 && balanceCents < amountCents {
		return ErrBalanceInsufficient
	}
	return nil
}

// normalizeGiftcardCode 归一化兑换码：去所有空白字符 + 转大写（连字符保留）。
func normalizeGiftcardCode(raw string) string {
	trimmed := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, phpTrim(raw))
	return phpStrToUpper(trimmed)
}
