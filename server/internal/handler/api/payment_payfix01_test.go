package api

// pay-fix-01 回归用例：支付开通三个缺陷。
//
//  1. afterPaid 里 ApplyPlanFields / SetUserEnabled 失败只记日志并继续：
//     订单已 paid 后网关重推会被 CompleteOrder 短路，若这里 return err，
//     用户付费后的套餐永远不会开通（后续 enabled/分配/下发也不会执行）。
//     变异测试锚点：把任一处「记日志后继续」改回 return err，对应用例立刻变红。
//  2. 一次性 / 限额折扣码：下单时按「已支付 + 仍有效的 pending」一起校验额度，
//     避免多笔 pending 单同时挂在同一张码上、全部以折后价支付成功。
//  3. 同一订单的邀请奖励：rewardInviter 撞 source_order_id 唯一索引（1062）时
//     视为幂等成功，不当作失败告警。

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

// testLogger 捕获 PaymentService 的日志输出，用于断言「记日志后继续」确实记了日志。
func testLogger() (*log.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return log.New(&buf, "", 0), &buf
}

func newAfterPaidService(store PaymentStore, logger loggerLike) *PaymentService {
	return NewPaymentService(store, PaymentServiceOptions{
		Now: func() time.Time { return fixedNow },
	}, logger)
}

func paidPlanOrder() *Order {
	return &Order{
		ID: 22, UserID: 7, OrderNo: "20261103100000000022", OrderType: "plan",
		PlanID: sql.NullInt64{Int64: 3, Valid: true}, Amount: "50.00", Status: "paid",
	}
}

// TestAfterPaidApplyPlanFailureLogsAndContinues：ApplyPlanFields 失败时不得返回错误，
// 必须记日志并继续执行后续副作用（SetUserEnabled）。
//
// 变异测试靶子：把 ApplyPlanFields 的 logf 改回 `return err`，本用例变红。
func TestAfterPaidApplyPlanFailureLogsAndContinues(t *testing.T) {
	logger, buf := testLogger()
	payStore := &fakePaymentStore{
		plan:         testPlan(),
		user:         &User{ID: 7, Enabled: false},
		applyPlanErr: errors.New("mysql: 连接断了"),
	}
	svc := newAfterPaidService(payStore, logger)

	if err := svc.afterPaid(context.Background(), paidPlanOrder()); err != nil {
		t.Fatalf("ApplyPlanFields 失败不能向上抛（订单已 paid，重推会被短路），实际: %v", err)
	}
	if len(payStore.applied) != 0 {
		t.Fatalf("写库失败时不应把 applied 记录成成功，实际 %d 次", len(payStore.applied))
	}
	if payStore.enabledCalls != 1 || len(payStore.enableds) != 1 || !payStore.enableds[0] {
		t.Fatalf("ApplyPlanFields 失败后必须继续启用用户，实际 calls=%d enableds=%v",
			payStore.enabledCalls, payStore.enableds)
	}
	if !strings.Contains(buf.String(), "写入套餐字段失败") {
		t.Fatalf("必须记录 ApplyPlanFields 失败日志，实际日志: %q", buf.String())
	}
}

// TestAfterPaidSetUserEnabledFailureLogsAndContinues：SetUserEnabled 失败同样只记日志、
// 不返回错误（否则订单已 paid 后被短路，后续分配/下发全跳过）。
func TestAfterPaidSetUserEnabledFailureLogsAndContinues(t *testing.T) {
	logger, buf := testLogger()
	payStore := &fakePaymentStore{
		plan:          testPlan(),
		user:          &User{ID: 7, Enabled: false},
		setEnabledErr: errors.New("mysql: 连接断了"),
	}
	svc := newAfterPaidService(payStore, logger)

	if err := svc.afterPaid(context.Background(), paidPlanOrder()); err != nil {
		t.Fatalf("SetUserEnabled 失败不能向上抛，实际: %v", err)
	}
	if len(payStore.applied) != 1 {
		t.Fatalf("套餐字段应已写入 1 次，实际 %d 次", len(payStore.applied))
	}
	if payStore.enabledCalls != 1 {
		t.Fatalf("应尝试启用用户 1 次，实际 %d 次", payStore.enabledCalls)
	}
	if len(payStore.enableds) != 0 {
		t.Fatalf("启用失败时不应记录为成功，实际 %v", payStore.enableds)
	}
	if !strings.Contains(buf.String(), "启用用户失败") {
		t.Fatalf("必须记录启用用户失败日志，实际日志: %q", buf.String())
	}
}

// discountPendingStore 是 validateAndApply 的内存假实现：只覆盖折扣码校验用到的方法。
type discountPendingStore struct {
	fakePaymentStore
	code     *DiscountCode
	paidByMe int64
	pending  []*Order
}

func (s *discountPendingStore) DiscountCodeByCode(_ context.Context, code string) (*DiscountCode, error) {
	if s.code != nil && s.code.Code == code {
		return s.code, nil
	}
	return nil, nil
}

func (s *discountPendingStore) CountPaidOrdersWithCode(_ context.Context, _, _ int64, _ uint64) (int64, error) {
	return s.paidByMe, nil
}

func (s *discountPendingStore) PendingOrdersWithCode(_ context.Context, codeID int64) ([]*Order, error) {
	var out []*Order
	for _, o := range s.pending {
		if o != nil && o.DiscountCodeID.Valid && o.DiscountCodeID.Int64 == codeID {
			out = append(out, o)
		}
	}
	return out, nil
}

func (s *discountPendingStore) ExpireDiscountCode(context.Context, int64) error { return nil }

func activePendingOrder(orderID, userID uint64, codeID int64, created time.Time, expires time.Time) *Order {
	return &Order{
		ID: orderID, UserID: userID, DiscountCodeID: sql.NullInt64{Int64: codeID, Valid: true},
		Status: "pending", CreatedAt: created,
		PayExpiresAt: sql.NullTime{Time: expires, Valid: true},
	}
}

func newDiscountTestSvc(store PaymentStore) *PaymentService {
	return NewPaymentService(store, PaymentServiceOptions{
		Now: func() time.Time { return fixedNow },
	}, nil)
}

// TestDiscountCheckRejectsWhenPendingConsumesQuota：一次性 admin 码（max_uses=1）已有一笔
// 仍可支付的 pending 单时，不得再放行第二笔（否则两笔都支付成功 = 一次性码被用两次）。
func TestDiscountCheckRejectsWhenPendingConsumesQuota(t *testing.T) {
	code := &DiscountCode{
		ID: 100, Code: "ONCE1111", Source: "admin", Discount: "0.90",
		MaxUses: 1, UsedCount: 0, MaxUsesPerUser: 1, Status: "active",
	}
	store := &discountPendingStore{
		code: code,
		pending: []*Order{
			activePendingOrder(1, 8, code.ID, fixedNow, fixedNow.Add(5*time.Minute)),
		},
	}
	svc := newDiscountTestSvc(store)

	_, err := svc.validateAndApply(context.Background(), &User{ID: 7}, code.Code, testPlan(), testPlan().PriceMoney())
	if err == nil {
		t.Fatalf("一次性码已有有效 pending 占位时应拒绝下单，实际放行")
	}
	if !IsPaymentError(err) || err.Error() != codeInvalidMsg {
		t.Fatalf("错误 = %v，期望「%s」", err, codeInvalidMsg)
	}
}

// TestDiscountCheckRejectsPerUserPendingQuota：每用户次数上限 1 的码，该用户已有有效 pending 单时
// 不得再放行第二笔（总次数还有余量也不行）。
func TestDiscountCheckRejectsPerUserPendingQuota(t *testing.T) {
	code := &DiscountCode{
		ID: 101, Code: "MULTI222", Source: "admin", Discount: "0.90",
		MaxUses: 10, UsedCount: 0, MaxUsesPerUser: 1, Status: "active",
	}
	store := &discountPendingStore{
		code: code,
		pending: []*Order{
			activePendingOrder(2, 7, code.ID, fixedNow, fixedNow.Add(5*time.Minute)),
		},
	}
	svc := newDiscountTestSvc(store)

	_, err := svc.validateAndApply(context.Background(), &User{ID: 7}, code.Code, testPlan(), testPlan().PriceMoney())
	if err == nil {
		t.Fatalf("每用户次数已由 pending 占用时应拒绝，实际放行")
	}
	if !IsPaymentError(err) || err.Error() != "该优惠码您已使用过，无法再次使用" {
		t.Fatalf("错误 = %v，期望「该优惠码您已使用过，无法再次使用」", err)
	}
}

// TestDiscountCheckIgnoresExpiredPending：支付窗口已过的 pending 单不再占额度
// （到点即过期，与 OrderPayExpired / 兜底作废任务同口径）。
func TestDiscountCheckIgnoresExpiredPending(t *testing.T) {
	code := &DiscountCode{
		ID: 102, Code: "ONCE3333", Source: "admin", Discount: "0.90",
		MaxUses: 1, UsedCount: 0, MaxUsesPerUser: 1, Status: "active",
	}
	store := &discountPendingStore{
		code: code,
		pending: []*Order{
			activePendingOrder(3, 8, code.ID, fixedNow.Add(-time.Hour), fixedNow.Add(-time.Minute)),
		},
	}
	svc := newDiscountTestSvc(store)

	got, err := svc.validateAndApply(context.Background(), &User{ID: 7}, code.Code, testPlan(), testPlan().PriceMoney())
	if err != nil {
		t.Fatalf("过期 pending 不应占额度，实际被拒: %v", err)
	}
	if got == nil || got.Final.cents != 4500 {
		t.Fatalf("折后价 = %+v，期望 45.00 元", got)
	}
}

// TestDiscountCheckLegacyPendingUsesCreatedAtTTL：老 pending 单（无 pay_expires_at）按
// created_at + 缺省 TTL 判定；刚建的占额度，久远的视作已过期。
func TestDiscountCheckLegacyPendingUsesCreatedAtTTL(t *testing.T) {
	mk := func(id uint64, created time.Time) *discountPendingStore {
		code := &DiscountCode{
			ID: 103, Code: "LEGACY444", Source: "admin", Discount: "0.90",
			MaxUses: 1, UsedCount: 0, MaxUsesPerUser: 1, Status: "active",
		}
		return &discountPendingStore{
			code: code,
			pending: []*Order{{
				ID: id, UserID: 8, DiscountCodeID: sql.NullInt64{Int64: code.ID, Valid: true},
				Status: "pending", CreatedAt: created,
			}},
		}
	}

	fresh := mk(4, fixedNow.Add(-time.Minute))
	if _, err := newDiscountTestSvc(fresh).validateAndApply(
		context.Background(), &User{ID: 7}, fresh.code.Code, testPlan(), testPlan().PriceMoney()); err == nil {
		t.Fatalf("1 分钟前创建的老 pending 单应仍在额度内（缺省 TTL 5 分钟），实际放行")
	}

	stale := mk(5, fixedNow.Add(-time.Hour))
	if _, err := newDiscountTestSvc(stale).validateAndApply(
		context.Background(), &User{ID: 7}, stale.code.Code, testPlan(), testPlan().PriceMoney()); err != nil {
		t.Fatalf("1 小时前创建的老 pending 单已过期，不应占额度，实际被拒: %v", err)
	}
}

// rewardDupStore 模拟并发双回调：先查不存在，插入时撞 source_order_id 唯一索引（1062）。
type rewardDupStore struct {
	fakePaymentStore
	code         *DiscountCode
	createErr    error
	createCalls  int
	existsCalls  int
	generateCode *DiscountCode // DiscountCodeByCode 查重时返回 nil 即可
}

func (s *rewardDupStore) DiscountCodeByID(_ context.Context, id int64) (*DiscountCode, error) {
	if s.code != nil && s.code.ID == id {
		return s.code, nil
	}
	return nil, nil
}

func (s *rewardDupStore) DiscountCodeByCode(_ context.Context, _ string) (*DiscountCode, error) {
	return s.generateCode, nil
}

func (s *rewardDupStore) RedeemCodeExistsForOrder(_ context.Context, _ uint64) (bool, error) {
	s.existsCalls++
	return false, nil
}

func (s *rewardDupStore) CreateRedeemCode(_ context.Context, _ CreateRedeemCodeInput) error {
	s.createCalls++
	return s.createErr
}

// TestRewardInviterDuplicateKeyIsIdempotent：并发回调两路都通过「先查」时，后到那路
// 插入撞唯一索引，应视为幂等成功返回 nil，而不是向上报错告警。
func TestRewardInviterDuplicateKeyIsIdempotent(t *testing.T) {
	inviteCode := &DiscountCode{
		ID: 200, Code: "INVABCDEFG", Source: "invite",
		UserID: sql.NullInt64{Int64: 3, Valid: true}, Discount: "0.90",
		MaxUses: 999999, MaxUsesPerUser: 1, Status: "active",
	}
	store := &rewardDupStore{
		code:      inviteCode,
		createErr: &mysql.MySQLError{Number: 1062, Message: "Duplicate entry for key 'discount_codes_source_order_id_unique'"},
	}
	svc := NewPaymentService(store, PaymentServiceOptions{
		Now: func() time.Time { return fixedNow },
	}, log.New(io.Discard, "", 0))

	order := &Order{
		ID: 22, UserID: 7, OrderNo: "20261103100000000022",
		DiscountCodeID: sql.NullInt64{Int64: inviteCode.ID, Valid: true},
		Status:         "paid",
	}
	if err := svc.rewardInviter(context.Background(), order); err != nil {
		t.Fatalf("唯一键冲突（另一路已发奖）应幂等返回 nil，实际: %v", err)
	}
	if store.createCalls != 1 {
		t.Fatalf("应尝试创建 1 次兑换码，实际 %d 次", store.createCalls)
	}
}
