package admin

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"controlhub-server/internal/uservisibility"
)

type fakePlanChangeStore struct {
	AdminUserStore

	row          *UserRow
	plans        map[uint64]*UserPlan
	updateCalls  int
	captured     bool
	captureFirst int
}

func (s *fakePlanChangeStore) UserByID(context.Context, uint64) (*UserRow, error) {
	copyRow := *s.row
	return &copyRow, nil
}

func (s *fakePlanChangeStore) PlanExists(_ context.Context, id uint64) (bool, error) {
	_, ok := s.plans[id]
	return ok, nil
}

func (s *fakePlanChangeStore) UserPlanByID(_ context.Context, id uint64) (*UserPlan, error) {
	plan, ok := s.plans[id]
	if !ok {
		return nil, errors.New("plan not found")
	}
	return plan, nil
}

func (s *fakePlanChangeStore) UpdateUser(_ context.Context, _ uint64, patch UserPatch) error {
	s.updateCalls++
	if patch.PlanIDSet {
		if !s.captured {
			s.captureFirst = s.updateCalls
		}
		s.row.PlanID = patch.PlanID
	}
	if patch.EnabledSet {
		s.row.Enabled = *patch.Enabled
	}
	if patch.TrafficLimitSet {
		s.row.TrafficLimit = *patch.TrafficLimit
	}
	return nil
}

type fakePlanChangeDelivery struct {
	users   []uint64
	changes []uservisibility.Change
}

func (d *fakePlanChangeDelivery) Dispatch(_ context.Context, userID uint64) error {
	d.users = append(d.users, userID)
	return nil
}

func (d *fakePlanChangeDelivery) DispatchChange(_ context.Context, userID uint64, change uservisibility.Change) error {
	d.users = append(d.users, userID)
	d.changes = append(d.changes, change)
	return nil
}

func TestAdminPlanChangeCapturesOldScopeBeforeWriteAndDispatchesChange(t *testing.T) {
	oldPlan, newPlan := uint64(14), uint64(29)
	store := &fakePlanChangeStore{
		row: &UserRow{
			ID: 447, PlanID: &oldPlan, PlanType: visibilityStrPtr("period"),
			PlanName: visibilityStrPtr("西瓜(含家宽)"), Enabled: true,
			UUID: "11111111-2222-3333-4444-555555555555", Protocol: "vless",
		},
		plans: map[uint64]*UserPlan{
			oldPlan: {ID: oldPlan, Name: "西瓜(含家宽)", Type: "period"},
			newPlan: {ID: newPlan, Name: "月度体验", Type: "period"},
		},
	}
	delivery := &fakePlanChangeDelivery{}
	oldScope := uservisibility.Scope{991312: {1: true, 2: true, 3: true}}
	domain := NewUserDomain(UserDeps{
		Users:  store,
		Ops:    NoopUserPanelOps{},
		Logger: log.New(io.Discard, "", 0),
		Now:    func() time.Time { return time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC) },
		Delivery: delivery,
		CaptureVisibility: func(_ context.Context, userID uint64) (uservisibility.Scope, error) {
			if userID != 447 {
				t.Fatalf("抓取用户 = %d，期望 447", userID)
			}
			if store.updateCalls != 0 {
				t.Fatalf("抓旧范围前已改库 %d 次", store.updateCalls)
			}
			store.captured = true
			return oldScope, nil
		},
	})
	gin.SetMode(gin.TestMode)
	router := gin.New()
	domain.Register(router.Group("/admin-api"))

	resp := migrationCall(t, router, http.MethodPut, "/admin-api/users/447", `{"plan_id":29}`)
	if resp.Code != 0 {
		t.Fatalf("改套餐失败: code=%d msg=%s", resp.Code, resp.Msg)
	}
	if store.captureFirst != 0 {
		t.Fatalf("第一次 UpdateUser 前没有抓旧范围（第 %d 次写库才发现）", store.captureFirst)
	}
	if len(delivery.changes) != 1 || len(delivery.users) != 1 || delivery.users[0] != 447 {
		t.Fatalf("应派发 1 次差集任务给用户 447，实际 users=%v changes=%+v", delivery.users, delivery.changes)
	}
	change := delivery.changes[0]
	if !reflect.DeepEqual(change.OldScope, oldScope) || !change.SyncRetained || !change.EnsureEnabled {
		t.Fatalf("差集任务快照错误: %+v", change)
	}
}

func TestAdminPlanChangeCaptureFailureDoesNotWrite(t *testing.T) {
	oldPlan := uint64(14)
	store := &fakePlanChangeStore{
		row:   &UserRow{ID: 447, PlanID: &oldPlan, Enabled: true},
		plans: map[uint64]*UserPlan{oldPlan: {ID: oldPlan, Type: "period"}, 29: {ID: 29, Type: "period"}},
	}
	domain := NewUserDomain(UserDeps{
		Users:  store,
		Ops:    NoopUserPanelOps{},
		Logger: log.New(io.Discard, "", 0),
		CaptureVisibility: func(context.Context, uint64) (uservisibility.Scope, error) {
			return nil, errors.New("scope query failed")
		},
	})
	gin.SetMode(gin.TestMode)
	router := gin.New()
	domain.Register(router.Group("/admin-api"))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/admin-api/users/447", strings.NewReader(`{"plan_id":29}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if store.updateCalls != 0 {
		t.Fatalf("抓旧范围失败时不得先改库，实际 UpdateUser %d 次", store.updateCalls)
	}
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("HTTP 状态 = %d，期望 500（body=%s）", rec.Code, rec.Body.String())
	}
}

func visibilityStrPtr(s string) *string { return &s }
