package xray

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type toggleTestSource struct {
	inbounds []Inbound
	user     *UserRecord
}

func (s *toggleTestSource) UserByID(context.Context, int64) (*UserRecord, error) {
	return s.user, nil
}
func (s *toggleTestSource) EnabledInbounds(context.Context, int64) ([]Inbound, error) {
	return s.inbounds, nil
}
func (s *toggleTestSource) UsersWithPlan(context.Context) ([]UserRecord, error) { return nil, nil }
func (s *toggleTestSource) TrafficSnapshot(context.Context, int64, int64) (int64, int64, bool, error) {
	return 0, 0, false, nil
}
func (s *toggleTestSource) RelayClients(context.Context, int64) ([]RelayClient, error) {
	return nil, nil
}

type toggleTestEnqueuer struct {
	commands []Command
}

func (e *toggleTestEnqueuer) Enqueue(_ context.Context, cmd Command) error {
	e.commands = append(e.commands, cmd)
	return nil
}

func newToggleTestDriver(commands *toggleTestEnqueuer) *Driver {
	planID := int64(29)
	return NewDriver(Config{
		NodeID: 991312,
		Source: &toggleTestSource{
			user: &UserRecord{
				ID: 447, UUID: "11111111-2222-3333-4444-555555555555",
				Protocol: "vless", PlanID: &planID, Enabled: true,
			},
			inbounds: []Inbound{
				{ID: 1, Tag: "V4", Protocol: "vless", Settings: json.RawMessage(`{}`)},
				{ID: 2, Tag: "家宽1", Protocol: "vless", Settings: json.RawMessage(`{}`)},
				{ID: 3, Tag: "家宽2", Protocol: "vless", Settings: json.RawMessage(`{}`)},
			},
		},
		Enqueuer: commands,
		Now:      func() time.Time { return time.Unix(1, 0) },
	})
}

func TestToggleClientInboundsRemovesOnlyRequested(t *testing.T) {
	enq := &toggleTestEnqueuer{}
	driver := newToggleTestDriver(enq)
	if err := driver.ToggleClientInbounds(context.Background(), "ch_user_447", false, []int64{2, 3}); err != nil {
		t.Fatalf("rmu 入队失败: %v", err)
	}
	if len(enq.commands) != 2 {
		t.Fatalf("应只发 2 条 rmu，实际 %d", len(enq.commands))
	}
	tags := map[string]bool{}
	for _, cmd := range enq.commands {
		if cmd.Action != ActionRemoveUser {
			t.Fatalf("只能是 rmu，实际 %s", cmd.Action)
		}
		var payload struct {
			Tag string `json:"tag"`
		}
		if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
			t.Fatalf("解析 rmu 载荷失败: %v", err)
		}
		tags[payload.Tag] = true
	}
	if tags["V4"] || !tags["家宽1"] || !tags["家宽2"] {
		t.Fatalf("命中入站不正确: %v", tags)
	}
}

func TestToggleClientInboundsEmptyRemoveDoesNothing(t *testing.T) {
	enq := &toggleTestEnqueuer{}
	driver := newToggleTestDriver(enq)
	if err := driver.ToggleClientInbounds(context.Background(), "ch_user_447", false, []int64{}); err != nil {
		t.Fatalf("空集合必须是无操作: %v", err)
	}
	if len(enq.commands) != 0 {
		t.Fatalf("空移除集合不能退化成全节点移除，实际 %d 条", len(enq.commands))
	}
}

func TestToggleClientInboundsRetainedAddKeepsUUID(t *testing.T) {
	enq := &toggleTestEnqueuer{}
	driver := newToggleTestDriver(enq)
	if err := driver.ToggleClientInbounds(context.Background(), "ch_user_447", true, []int64{1}); err != nil {
		t.Fatalf("adu 入队失败: %v", err)
	}
	if len(enq.commands) != 1 || enq.commands[0].Action != ActionAddUser {
		t.Fatalf("应只给 V4 发一条 adu，实际 %+v", enq.commands)
	}
	if !strings.Contains(string(enq.commands[0].Payload), "11111111-2222-3333-4444-555555555555") {
		t.Fatalf("保留用户必须沿用原 UUID，实际载荷 %s", enq.commands[0].Payload)
	}
}
