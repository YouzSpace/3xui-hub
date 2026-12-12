package api

// 重置流量订单（create-reset）的两条硬约束回归：
//
//  1. 只有周期（period）套餐能买重置 —— 总量（total）套餐「无重置」是产品口径
//     （用户 2026-12-12 定），前端按钮已隐藏，这里锁死后端分叉，防止哪天被绕过；
//  2. 重置没有免费档 —— 套餐重置价 0/NULL（甚至负数）一律按保底价 999.00 元下单。
//     曾经「0 = 免费直接完成」等于给用户开了无限免费重置、每单还白加一个月流量。
//
// 变异测试锚点：把 CreateResetOrder 的 !plan.IsPeriod() 分叉删掉、或把
// resetOrderPrice 改回原样，下面的用例分别变红。

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// resetStore 在 fakePaymentStore 上补齐重置下单路径会碰到的方法；
// 其余方法仍由嵌入的 nil 接口兜底（被意外调用即 panic，正好暴露新依赖）。
type resetStore struct {
	fakePaymentStore
	domainsLookedUp bool
}

func (s *resetStore) FirstEnabledPaymentConfig(_ context.Context) (*PaymentConfig, error) {
	return &PaymentConfig{ID: 1, Name: "网关A", Enabled: true}, nil
}

func (s *resetStore) PaymentConfigByID(_ context.Context, id uint64) (*PaymentConfig, error) {
	if id != 1 {
		return nil, sql.ErrNoRows
	}
	return &PaymentConfig{ID: 1, Name: "网关A", Enabled: true}, nil
}

func (s *resetStore) PrimaryDomain(_ context.Context) (string, bool, error) {
	s.domainsLookedUp = true
	// 主域未配置 → notifyURLFor 报「支付回调地址未配置」→ buildPayURL 返回临时故障，
	// 下单流程照常走完（pay_url 为空、状态 pending），不触网。
	return "", false, nil
}

func (s *resetStore) UpdateOrderStatus(_ context.Context, _ uint64, _ string) error {
	// 断言不看它（只有网关判重重建才会走到），记录类型即可。
	return nil
}

// newResetService 组装一个时钟固定的支付服务。
func newResetService(store PaymentStore) *PaymentService {
	return NewPaymentService(store, PaymentServiceOptions{
		Now: func() time.Time { return fixedNow },
	}, nil)
}

// TestCreateResetOrderRejectsTotalPlan：总量套餐买重置必须被拒，且不建单。
func TestCreateResetOrderRejectsTotalPlan(t *testing.T) {
	store := &resetStore{fakePaymentStore: fakePaymentStore{
		plan: &PlanRow{
			ID: 26, Name: "Lite", Type: "total", IsActive: true,
			TotalTraffic: sql.NullInt64{Int64: 60 << 30, Valid: true},
			Price:        "7.00", ResetPrice: "0.00",
		},
	}}
	svc := newResetService(store)

	res, err := svc.CreateResetOrder(context.Background(),
		&User{ID: 269, PlanID: sql.NullInt64{Int64: 26, Valid: true}}, 1, "1.2.3.4")
	if err == nil {
		t.Fatalf("总量套餐应拒绝购买重置，实际放行: %+v", res)
	}
	if !IsPaymentError(err) || err.Error() != "仅周期套餐可购买重置流量" {
		t.Fatalf("错误 = %v，期望「仅周期套餐可购买重置流量」", err)
	}
	if len(store.created) != 0 {
		t.Fatalf("被拒时不该建订单，实际建了 %d 笔", len(store.created))
	}
}

// TestCreateResetOrderZeroPriceChargedAtFloor：重置价 0 → 按 999.00 元建**待支付**单，
// 绝不免费完成（不 MarkOrderPaid、不加流量）。
func TestCreateResetOrderZeroPriceChargedAtFloor(t *testing.T) {
	store := &resetStore{fakePaymentStore: fakePaymentStore{
		plan:  testPlan(), // period，ResetPrice=5.00
		user:  &User{ID: 7, PlanID: sql.NullInt64{Int64: 3, Valid: true}},
	}}
	store.plan.ResetPrice = "0.00"
	svc := newResetService(store)

	res, err := svc.CreateResetOrder(context.Background(), store.user, 1, "1.2.3.4")
	if err != nil {
		t.Fatalf("0 元重置价应按保底价下单而不是报错: %v", err)
	}
	if res.Status != "pending" {
		t.Fatalf("状态 = %q，期望 pending（免费直接完成已废除）", res.Status)
	}
	if len(store.created) != 1 {
		t.Fatalf("应恰好建 1 笔订单，实际 %d 笔", len(store.created))
	}
	if got := store.created[0].Amount; got != "999.00" {
		t.Fatalf("订单金额 = %q，期望保底价 999.00", got)
	}
	if store.created[0].OrderNo[:3] != "RST" {
		t.Fatalf("订单号前缀 = %q，期望 RST", store.created[0].OrderNo)
	}
	if len(store.marked) != 0 {
		t.Fatalf("不该把订单标记成已支付，实际 %v", store.marked)
	}
	if store.user.MonthlyTrafficUsed != 0 || store.user.TrafficLimit != 0 {
		t.Fatalf("免费完成会改用户流量字段，实际 limit=%d monthlyUsed=%d（都不该动）",
			store.user.TrafficLimit, store.user.MonthlyTrafficUsed)
	}
	if len(store.applied) != 0 {
		t.Fatalf("不该下发套餐变更，实际 %v", store.applied)
	}
}

// TestCreateResetOrderKeepsConfiguredPrice：配置了正价（5 元）的重置价原样使用，不受保底影响。
func TestCreateResetOrderKeepsConfiguredPrice(t *testing.T) {
	store := &resetStore{fakePaymentStore: fakePaymentStore{
		plan: testPlan(), // ResetPrice = 5.00
		user: &User{ID: 7, PlanID: sql.NullInt64{Int64: 3, Valid: true}},
	}}
	svc := newResetService(store)

	if _, err := svc.CreateResetOrder(context.Background(), store.user, 1, "1.2.3.4"); err != nil {
		t.Fatalf("正价重置应正常下单: %v", err)
	}
	if len(store.created) != 1 || store.created[0].Amount != "5.00" {
		t.Fatalf("订单金额 = %v，期望 5.00", store.created)
	}
	if len(store.marked) != 0 {
		t.Fatalf("正价单也要走支付，不该直接 paid")
	}
}

// TestCreateResetOrderNoPlan：无套餐用户直接拒绝（不开 plan 查询也拦得住）。
func TestCreateResetOrderNoPlan(t *testing.T) {
	store := &resetStore{}
	svc := newResetService(store)

	_, err := svc.CreateResetOrder(context.Background(), &User{ID: 9}, 1, "1.2.3.4")
	if err == nil || !IsPaymentError(err) {
		t.Fatalf("无套餐应返回业务错误，实际 %v", err)
	}
}
