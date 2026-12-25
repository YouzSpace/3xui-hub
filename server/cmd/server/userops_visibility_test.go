package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"sort"
	"sync"
	"testing"

	"controlhub-server/internal/collector"
	"controlhub-server/internal/driver/xray"
	"controlhub-server/internal/handler/admin"
	"controlhub-server/internal/uservisibility"
)

type visibilityTestSource struct {
	inbounds map[int64][]xray.Inbound
	user     *xray.UserRecord
}

func (s *visibilityTestSource) UserByID(context.Context, int64) (*xray.UserRecord, error) {
	return s.user, nil
}

func (s *visibilityTestSource) EnabledInbounds(_ context.Context, nodeID int64) ([]xray.Inbound, error) {
	return s.inbounds[nodeID], nil
}

func (s *visibilityTestSource) UsersWithPlan(context.Context) ([]xray.UserRecord, error) {
	return nil, nil
}

func (s *visibilityTestSource) TrafficSnapshot(context.Context, int64, int64) (int64, int64, bool, error) {
	return 0, 0, false, nil
}

func (s *visibilityTestSource) RelayClients(context.Context, int64) ([]xray.RelayClient, error) {
	return nil, nil
}

type visibilityTestEnqueuer struct {
	mu       sync.Mutex
	commands []xray.Command
	err      error
}

func (e *visibilityTestEnqueuer) Enqueue(_ context.Context, cmd xray.Command) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err != nil {
		return e.err
	}
	e.commands = append(e.commands, cmd)
	return nil
}

type visibilityTestCommand struct {
	nodeID int64
	action string
	tag    string
}

func (e *visibilityTestEnqueuer) decoded(t *testing.T) []visibilityTestCommand {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]visibilityTestCommand, 0, len(e.commands))
	for _, cmd := range e.commands {
		var payload struct {
			Tag      string `json:"tag"`
			Inbounds []struct {
				Tag string `json:"tag"`
			} `json:"inbounds"`
		}
		if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
			t.Fatalf("解析指令载荷失败: %v (%s)", err, string(cmd.Payload))
		}
		tag := payload.Tag
		if tag == "" && len(payload.Inbounds) > 0 {
			tag = payload.Inbounds[0].Tag
		}
		out = append(out, visibilityTestCommand{nodeID: cmd.NodeID, action: cmd.Action, tag: tag})
	}
	return out
}

func visibilityDrivers(e *visibilityTestEnqueuer, nodes map[int64][]xray.Inbound) []collector.NodeDriver {
	planID := int64(29)
	ids := make([]int64, 0, len(nodes))
	for id := range nodes {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make([]collector.NodeDriver, 0, len(ids))
	for _, id := range ids {
		src := &visibilityTestSource{
			inbounds: nodes,
			user: &xray.UserRecord{
				ID: 447, UUID: "11111111-2222-3333-4444-555555555555",
				Protocol: "vless", PlanID: &planID, Enabled: true,
			},
		}
		out = append(out, collector.NodeDriver{
			NodeID: id,
			Xray:   xray.NewDriver(xray.Config{NodeID: id, Source: src, Enqueuer: e}),
		})
	}
	return out
}

func newVisibilityOps(next uservisibility.Scope, drivers []collector.NodeDriver, err error) *userPanelOps {
	return &userPanelOps{
		logger: log.New(io.Discard, "", 0),
		targetInboundIDs: func(context.Context, uint64) (uservisibility.Scope, error) {
			return next, err
		},
		nodeDriversForIDs: func(context.Context, []int64) ([]collector.NodeDriver, error) {
			return drivers, nil
		},
	}
}

func TestReconcileUserVisibilityRemovesBeforeRetainedUpdate(t *testing.T) {
	enq := &visibilityTestEnqueuer{}
	drivers := visibilityDrivers(enq, map[int64][]xray.Inbound{
		991312: {
			{ID: 1, Tag: "V4", Protocol: "vless", Settings: json.RawMessage(`{}`)},
			{ID: 2, Tag: "家宽1", Protocol: "vless", Settings: json.RawMessage(`{}`)},
			{ID: 3, Tag: "家宽2", Protocol: "vless", Settings: json.RawMessage(`{}`)},
		},
	})
	ops := newVisibilityOps(uservisibility.Scope{991312: {1: true}}, drivers, nil)
	change := uservisibility.Change{
		OldScope:     uservisibility.Scope{991312: {1: true, 2: true, 3: true}},
		SyncRetained: true,
	}
	if err := ops.ReconcileUserVisibility(context.Background(), &admin.UserRow{ID: 447}, change); err != nil {
		t.Fatalf("ReconcileUserVisibility: %v", err)
	}
	got := enq.decoded(t)
	want := []visibilityTestCommand{
		{nodeID: 991312, action: xray.ActionRemoveUser, tag: "家宽1"},
		{nodeID: 991312, action: xray.ActionRemoveUser, tag: "家宽2"},
		{nodeID: 991312, action: xray.ActionAddUser, tag: "V4"},
	}
	if len(got) != len(want) {
		t.Fatalf("指令数 = %d，期望 %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 条指令 = %+v，期望 %+v（全部=%+v）", i, got[i], want[i], got)
		}
	}
}

func TestReconcileUserVisibilityNodeMoveTouchesSourceAndTargetOnly(t *testing.T) {
	enq := &visibilityTestEnqueuer{}
	drivers := visibilityDrivers(enq, map[int64][]xray.Inbound{
		101: {{ID: 11, Tag: "old", Protocol: "vless", Settings: json.RawMessage(`{}`)}},
		202: {{ID: 21, Tag: "new", Protocol: "vless", Settings: json.RawMessage(`{}`)}},
		303: {{ID: 31, Tag: "untouched", Protocol: "vless", Settings: json.RawMessage(`{}`)}},
	})
	ops := newVisibilityOps(uservisibility.Scope{202: {21: true}, 303: {31: true}}, drivers, nil)
	change := uservisibility.Change{
		OldScope:    uservisibility.Scope{101: {11: true}},
		UpdateNodes: []int64{202},
	}
	if err := ops.ReconcileUserVisibility(context.Background(), &admin.UserRow{ID: 447}, change); err != nil {
		t.Fatalf("ReconcileUserVisibility: %v", err)
	}
	got := enq.decoded(t)
	want := []visibilityTestCommand{
		{nodeID: 101, action: xray.ActionRemoveUser, tag: "old"},
		{nodeID: 202, action: xray.ActionAddUser, tag: "new"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("迁移指令 = %+v，期望 %+v", got, want)
	}
}

func TestReconcileUserVisibilityReturnsQueryAndEnqueueErrors(t *testing.T) {
	enq := &visibilityTestEnqueuer{}
	drivers := visibilityDrivers(enq, map[int64][]xray.Inbound{
		101: {{ID: 11, Tag: "old", Protocol: "vless", Settings: json.RawMessage(`{}`)}},
	})
	change := uservisibility.Change{OldScope: uservisibility.Scope{101: {11: true}}}

	queryOps := newVisibilityOps(nil, drivers, errors.New("query failed"))
	if err := queryOps.ReconcileUserVisibility(context.Background(), &admin.UserRow{ID: 447}, change); err == nil {
		t.Fatal("查目标范围失败必须返回错误")
	}
	if len(enq.decoded(t)) != 0 {
		t.Fatal("查目标范围失败时不得下发")
	}

	enq.err = errors.New("enqueue failed")
	failOps := newVisibilityOps(uservisibility.Scope{}, drivers, nil)
	if err := failOps.ReconcileUserVisibility(context.Background(), &admin.UserRow{ID: 447}, change); err == nil {
		t.Fatal("入队失败必须返回错误供队列重试")
	}
}
