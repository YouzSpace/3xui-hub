package api

// 自助重置的套餐级开关（plans.reset_enabled）回归。
//
// 口径（2026-12-12 定）：自助重置是「套餐级开关 + 站长自填价」——
//   - 开关关闭：create-reset 直接拒绝（用户端也不显示按钮），价格填多少都没用；
//   - 开关打开但没填价（<=0）：同样拒绝，不存在免费档，也不再按保底价自动抬价。
//
// 变异测试锚点：把 CreateResetOrder 里的 `if !plan.ResetEnabled` 判定删掉，
// TestCreateResetOrderRejectsWhenSwitchOff 必须变红（开关关了还能下单）。

import (
	"context"
	"database/sql"
	"testing"
)

// resetSwitchUser 是一个买了 3 号周期套餐的用户。
func resetSwitchUser() *User {
	return &User{ID: 7, PlanID: sql.NullInt64{Int64: 3, Valid: true}}
}

// TestCreateResetOrderRejectsWhenSwitchOff：开关关闭（哪怕重置价配了 5 元）必须拒绝，且不建单。
func TestCreateResetOrderRejectsWhenSwitchOff(t *testing.T) {
	plan := testPlan() // period，ResetPrice=5.00
	plan.ResetEnabled = false
	store := &resetStore{fakePaymentStore: fakePaymentStore{plan: plan, user: resetSwitchUser()}}
	svc := newResetService(store)

	res, err := svc.CreateResetOrder(context.Background(), store.user, 1, "1.2.3.4")
	if err == nil {
		t.Fatalf("开关关闭时应拒绝自助重置，实际放行: %+v", res)
	}
	if !IsPaymentError(err) || err.Error() != "该套餐不支持自助重置流量" {
		t.Fatalf("错误 = %v，期望「该套餐不支持自助重置流量」", err)
	}
	if len(store.created) != 0 {
		t.Fatalf("被拒时不该建订单，实际建了 %d 笔", len(store.created))
	}
}

// TestCreateResetOrderRejectsZeroPriceWhenSwitchOn：开关打开但重置价 <=0 同样拒绝。
func TestCreateResetOrderRejectsZeroPriceWhenSwitchOn(t *testing.T) {
	for _, price := range []string{"0.00", "-1.00"} {
		plan := testPlan()
		plan.ResetPrice = price
		store := &resetStore{fakePaymentStore: fakePaymentStore{plan: plan, user: resetSwitchUser()}}
		svc := newResetService(store)

		res, err := svc.CreateResetOrder(context.Background(), store.user, 1, "1.2.3.4")
		if err == nil {
			t.Fatalf("重置价 %s 应拒绝下单，实际放行: %+v", price, res)
		}
		if !IsPaymentError(err) || err.Error() != "该套餐未设置重置价格" {
			t.Fatalf("重置价 %s 的错误 = %v，期望「该套餐未设置重置价格」", price, err)
		}
		if len(store.created) != 0 {
			t.Fatalf("重置价 %s 被拒时不该建订单，实际建了 %d 笔", price, len(store.created))
		}
	}
}

// TestCreateResetOrderAcceptsWhenSwitchOnWithPrice：开关打开 + 正价 → 按套餐价下单（不被抬价）。
func TestCreateResetOrderAcceptsWhenSwitchOnWithPrice(t *testing.T) {
	plan := testPlan() // ResetEnabled=true, ResetPrice=5.00
	store := &resetStore{fakePaymentStore: fakePaymentStore{plan: plan, user: resetSwitchUser()}}
	svc := newResetService(store)

	res, err := svc.CreateResetOrder(context.Background(), store.user, 1, "1.2.3.4")
	if err != nil {
		t.Fatalf("开关打开 + 正价应正常下单: %v", err)
	}
	if res.Status != "pending" || len(store.created) != 1 {
		t.Fatalf("应恰好建 1 笔待支付单，实际 status=%q created=%d", res.Status, len(store.created))
	}
	if got := store.created[0].Amount; got != "5.00" {
		t.Fatalf("订单金额 = %q，期望按套餐重置价 5.00", got)
	}
}
