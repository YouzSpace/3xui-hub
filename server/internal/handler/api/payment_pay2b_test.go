package api

// 余额支付连点幂等（payment_balance.go）与 0 元订单失败语义（payment_service.go）回归。

import (
	"context"
	"io"
	"log"
	"strings"
	"testing"
	"time"
)

// paymentConfigStub 补齐 CreateOrder 路径的支付配置查询。
type paymentConfigStub struct{ PaymentStore }

func (paymentConfigStub) FirstEnabledPaymentConfig(context.Context) (*PaymentConfig, error) {
	return &PaymentConfig{ID: 1, Name: "网关A", Enabled: true}, nil
}

func TestPayPlanWithBalanceTwiceDeductsOnce(t *testing.T) {
	t.Setenv(envBalancePayReuseSeconds, "60")
	payStore := &fakePaymentStore{plan: testPlan(), user: &User{ID: 7, Enabled: true}}
	balanceStore := newFakeBalanceStore()
	balanceStore.balances[7] = 10000
	svc := newBalancePayService(payStore, balanceStore)

	first, err := svc.PayPlanWithBalance(context.Background(), payStore.user, 3, "", "1.2.3.4")
	if err != nil {
		t.Fatalf("首次余额支付失败: %v", err)
	}
	second, err := svc.PayPlanWithBalance(context.Background(), payStore.user, 3, "", "1.2.3.4")
	if err != nil {
		t.Fatalf("二次余额支付失败: %v", err)
	}
	if first.OrderNo != second.OrderNo {
		t.Fatalf("窗口内连点应复用同一订单: first=%s second=%s", first.OrderNo, second.OrderNo)
	}
	if balanceStore.balances[7] != 5000 {
		t.Fatalf("余额 = %d, 期望只扣一次后剩 5000", balanceStore.balances[7])
	}
	if len(balanceStore.orders) != 1 {
		t.Fatalf("应只建 1 笔订单, 实际 %d", len(balanceStore.orders))
	}
	if len(payStore.applied) != 1 {
		t.Fatalf("应只开通 1 次套餐, 实际 %d", len(payStore.applied))
	}
}

// pendingOrderReuseStore 预置一笔窗口内的 pending 余额订单，PayPendingBalanceOrder 第一次成功、第二次返回 changed=false。
type pendingOrderReuseStore struct {
	*fakeBalanceStore
	payCalls int
}

func (s *pendingOrderReuseStore) PayPendingBalanceOrder(ctx context.Context, orderID uint64, in BalancePayInput) (*Order, bool, error) {
	s.payCalls++
	if s.payCalls > 1 {
		o := s.orders[0]
		return o, false, nil
	}
	return s.fakeBalanceStore.PayPendingBalanceOrder(ctx, orderID, in)
}

func TestPayPlanWithBalanceReusesPendingOrderAndDeductsOnce(t *testing.T) {
	t.Setenv(envBalancePayReuseSeconds, "60")
	payStore := &fakePaymentStore{plan: testPlan(), user: &User{ID: 7, Enabled: true}}
	base := newFakeBalanceStore()
	base.balances[7] = 10000
	store := &pendingOrderReuseStore{fakeBalanceStore: base}
	// 预置窗口内 pending 余额订单（同用户+同套餐）。
	base.orders = append(base.orders, &Order{
		ID: 1, OrderNo: "PENDING-BALANCE-1", UserID: 7, OrderType: "plan",
		PlanID: nullInt64(3), Amount: "50.00", Status: "pending",
		CreatedAt: fixedNow.Add(-10 * time.Second),
	})
	svc := newBalancePayService(payStore, store)

	first, err := svc.PayPlanWithBalance(context.Background(), payStore.user, 3, "", "1.2.3.4")
	if err != nil {
		t.Fatalf("首次余额支付失败: %v", err)
	}
	if first.OrderNo != "PENDING-BALANCE-1" {
		t.Fatalf("应复用 pending 订单号, 实际 %s", first.OrderNo)
	}
	if store.payCalls != 1 {
		t.Fatalf("应调用条件扣款 1 次, 实际 %d", store.payCalls)
	}
	if base.balances[7] != 5000 {
		t.Fatalf("余额 = %d, 期望 5000", base.balances[7])
	}

	// 第二次（连点）：订单已 paid，不应再扣款/开通。
	second, err := svc.PayPlanWithBalance(context.Background(), payStore.user, 3, "", "1.2.3.4")
	if err != nil {
		t.Fatalf("二次余额支付失败: %v", err)
	}
	if second.OrderNo != "PENDING-BALANCE-1" || base.balances[7] != 5000 {
		t.Fatalf("连点不应二次扣款: order=%s balance=%d", second.OrderNo, base.balances[7])
	}
	if len(payStore.applied) != 1 {
		t.Fatalf("应只开通 1 次套餐, 实际 %d", len(payStore.applied))
	}
}

func TestCreateOrderFreePlanFailureReturnsError(t *testing.T) {
	payStore := &fakePaymentStore{plan: testPlan()}
	payStore.plan.Price = "0.00"
	payStore.PaymentStore = paymentConfigStub{}
	svc := NewPaymentService(payStore, PaymentServiceOptions{
		Now: func() time.Time { return fixedNow },
	}, log.New(io.Discard, "", 0))

	_, err := svc.CreateOrder(context.Background(), PaymentCreateInput{
		User:   &User{ID: 7, Enabled: true},
		PlanID: 3,
	})
	if err == nil {
		t.Fatalf("0 元订单完成失败应返回错误，实际返回成功")
	}
	if !strings.Contains(err.Error(), "免费订单完成失败") {
		t.Fatalf("错误应包含「免费订单完成失败」, 实际 %v", err)
	}
}
