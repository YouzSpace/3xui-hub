package api

// 套餐软删除在支付链路上的三条回归：
//  1. 换到新套餐后触发旧套餐清理（旧套餐只剩这一个用户时由 planpurge 物理删除）；
//  2. 同一套餐续费不触发清理；
//  3. 清理失败不影响订单完成（钱已收，回调不能被打回 FAIL）。
//
// 另锁一条边界：软删套餐不能再购买，但已购用户的自助重置流量仍可下单
// （重置订单的完成链路不检查 deleted_at）。

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func TestPayPlanChangePurgesOldPlan(t *testing.T) {
	var purged []uint64
	svc, payStore := newPruneTestService(t, 2, nil, nil)
	svc.purgePlan = func(_ context.Context, planID uint64) error {
		purged = append(purged, planID)
		return nil
	}

	if _, err := svc.PayPlanWithBalance(context.Background(), payStore.user, 3, "", "1.2.3.4"); err != nil {
		t.Fatalf("余额支付失败: %v", err)
	}
	if len(purged) != 1 || purged[0] != 2 {
		t.Fatalf("换套餐后旧套餐清理调用 = %v，期望只清理旧套餐 2", purged)
	}
}

func TestPayPlanRenewSamePlanSkipsPurge(t *testing.T) {
	purged := 0
	svc, payStore := newPruneTestService(t, 3, nil, nil)
	svc.purgePlan = func(_ context.Context, _ uint64) error {
		purged++
		return nil
	}

	if _, err := svc.PayPlanWithBalance(context.Background(), payStore.user, 3, "", "1.2.3.4"); err != nil {
		t.Fatalf("余额支付失败: %v", err)
	}
	if purged != 0 {
		t.Fatalf("同一套餐续费不该清理旧套餐，实际调用 %d 次", purged)
	}
}

func TestPayPlanPurgeFailureKeepsOrderPaid(t *testing.T) {
	svc, payStore := newPruneTestService(t, 2, nil, nil)
	svc.purgePlan = func(_ context.Context, _ uint64) error {
		return errors.New("mysql: 连接断了")
	}

	res, err := svc.PayPlanWithBalance(context.Background(), payStore.user, 3, "", "1.2.3.4")
	if err != nil {
		t.Fatalf("清理失败不能把订单打回失败，实际返回: %v", err)
	}
	if res.Status != "paid" {
		t.Fatalf("订单状态 = %q，期望 paid", res.Status)
	}
	if len(payStore.applied) != 1 {
		t.Fatalf("套餐应生效 1 次，实际 %d 次", len(payStore.applied))
	}
}

func TestPayPlanWithBalanceRejectsSoftDeletedPlan(t *testing.T) {
	plan := testPlan()
	plan.Deleted = true
	payStore := &fakePaymentStore{plan: plan, user: &User{ID: 7, Enabled: true}}
	balanceStore := newFakeBalanceStore()
	balanceStore.balances[7] = 8000
	svc := newBalancePayService(payStore, balanceStore)

	_, err := svc.PayPlanWithBalance(context.Background(), payStore.user, 3, "", "1.2.3.4")
	if err == nil || !IsPaymentError(err) || err.Error() != "套餐不存在" {
		t.Fatalf("软删套餐应拒绝余额购买（套餐不存在），实际 %v", err)
	}
	if len(payStore.created) != 0 {
		t.Fatalf("被拒时不该建订单，实际建了 %d 笔", len(payStore.created))
	}
}

func TestCreateResetOrderAllowsSoftDeletedPlan(t *testing.T) {
	store := &resetStore{fakePaymentStore: fakePaymentStore{
		plan: testPlan(),
		user: &User{ID: 7, PlanID: sql.NullInt64{Int64: 3, Valid: true}},
	}}
	store.plan.Deleted = true
	svc := newResetService(store)

	if _, err := svc.CreateResetOrder(context.Background(), store.user, 1, "1.2.3.4"); err != nil {
		t.Fatalf("已购用户的自助重置流量不应受套餐软删除影响: %v", err)
	}
	if len(store.created) != 1 {
		t.Fatalf("应创建 1 笔重置订单，实际 %d 笔", len(store.created))
	}
}

// resetCompleteStore 补齐重置订单完成路径用到的 AddResetTraffic。
type resetCompleteStore struct {
	fakePaymentStore
}

func (s *resetCompleteStore) AddResetTraffic(_ context.Context, _, _ uint64, _ int64) error {
	return nil
}

func TestCompleteResetOrderPurgesPlanIfUnused(t *testing.T) {
	store := &resetCompleteStore{fakePaymentStore: fakePaymentStore{
		plan: testPlan(),
		user: &User{ID: 7, PlanID: sql.NullInt64{Int64: 3, Valid: true}},
	}}
	var purged []uint64
	svc := newResetService(store)
	svc.purgePlan = func(_ context.Context, planID uint64) error {
		purged = append(purged, planID)
		return nil
	}
	order := &Order{
		ID:      1,
		OrderNo: "RST20260101",
		UserID:  7,
		PlanID:  sql.NullInt64{Int64: 3, Valid: true},
		Status:  "pending",
	}
	if err := svc.CompleteOrder(context.Background(), order, sql.NullString{}); err != nil {
		t.Fatalf("重置订单完成失败: %v", err)
	}
	if len(purged) != 1 || purged[0] != 3 {
		t.Fatalf("重置订单完成后应尝试清理套餐 3，实际调用 = %v", purged)
	}
}
