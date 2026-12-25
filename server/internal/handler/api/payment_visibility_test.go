package api

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"testing"
	"time"

	"controlhub-server/internal/uservisibility"
)

type recordingPanelAccess struct {
	changes []uservisibility.Change
	users   []uint64
}

func (p *recordingPanelAccess) DeliverUser(_ context.Context, user *User) error {
	p.users = append(p.users, user.ID)
	return nil
}

func (p *recordingPanelAccess) DeliverUserAccess(_ context.Context, user *User, change uservisibility.Change) error {
	p.users = append(p.users, user.ID)
	p.changes = append(p.changes, change)
	return nil
}

func TestAfterPaidCapturesOldScopeBeforePlanWrite(t *testing.T) {
	store := &fakePaymentStore{
		plan: testPlan(),
		user: &User{
			ID: 7, Enabled: true, PlanID: sql.NullInt64{Int64: 2, Valid: true},
		},
	}
	oldScope := uservisibility.Scope{
		991312: {2: true, 3: true},
	}
	captured := false
	store.onApplyPlan = func() {
		if !captured {
			t.Fatal("必须先用旧套餐抓旧范围，再写新套餐")
		}
	}
	panel := &recordingPanelAccess{}
	svc := NewPaymentService(store, PaymentServiceOptions{
		Now: func() time.Time { return fixedNow },
		Panel: panel,
		CaptureUserVisibility: func(_ context.Context, userID uint64) (uservisibility.Scope, error) {
			if userID != 7 {
				t.Fatalf("抓取用户 = %d，期望 7", userID)
			}
			if len(store.applied) != 0 {
				t.Fatal("调用 capture 时套餐尚未写入")
			}
			captured = true
			return oldScope, nil
		},
	}, nil)

	if err := svc.afterPaid(context.Background(), paidPlanOrder()); err != nil {
		t.Fatalf("afterPaid: %v", err)
	}
	if len(panel.changes) != 1 {
		t.Fatalf("应下发 1 次，实际 %d", len(panel.changes))
	}
	change := panel.changes[0]
	if !reflect.DeepEqual(change.OldScope, oldScope) || !change.SyncRetained || !change.EnsureEnabled {
		t.Fatalf("支付下发快照错误: %+v", change)
	}
	if len(panel.users) != 1 || panel.users[0] != 7 {
		t.Fatalf("下发用户错误: %v", panel.users)
	}
}

func TestAfterPaidCaptureFailureStillDeliversAndLogs(t *testing.T) {
	logger, buf := testLogger()
	store := &fakePaymentStore{
		plan: testPlan(),
		user: &User{ID: 7, Enabled: true, PlanID: sql.NullInt64{Int64: 2, Valid: true}},
	}
	panel := &recordingPanelAccess{}
	svc := NewPaymentService(store, PaymentServiceOptions{
		Now: func() time.Time { return fixedNow },
		Panel: panel,
		CaptureUserVisibility: func(context.Context, uint64) (uservisibility.Scope, error) {
			return nil, context.DeadlineExceeded
		},
	}, logger)

	if err := svc.afterPaid(context.Background(), paidPlanOrder()); err != nil {
		t.Fatalf("抓旧范围失败不能把已支付回调打回失败: %v", err)
	}
	if len(panel.changes) != 1 || len(panel.changes[0].OldScope) != 0 {
		t.Fatalf("失败后仍应按新范围下发: %+v", panel.changes)
	}
	if !strings.Contains(buf.String(), "抓取旧可见范围失败") {
		t.Fatalf("应记录抓取失败日志: %q", buf.String())
	}
}
