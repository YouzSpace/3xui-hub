package openapi

import (
	"context"
	"errors"
	"io"
	"log"
	"reflect"
	"testing"

	"controlhub-server/internal/uservisibility"
)

func TestFinishActivationPrunesAssignsThenDeliversChange(t *testing.T) {
	var calls []string
	var gotUser uint64
	var gotChange uservisibility.Change
	oldScope := uservisibility.Scope{991312: {2: true, 3: true}}
	svc := &Service{
		logger: log.New(io.Discard, "", 0),
		pruneNodes: func(_ context.Context, userID uint64) (int64, error) {
			calls = append(calls, "prune")
			gotUser = userID
			return 0, nil
		},
		assignNodes: func(_ context.Context, userID uint64) error {
			calls = append(calls, "assign")
			gotUser = userID
			return nil
		},
		deliverUserAccess: func(_ context.Context, userID uint64, change uservisibility.Change) error {
			calls = append(calls, "deliver")
			gotUser = userID
			gotChange = change
			return nil
		},
	}

	svc.finishActivation(context.Background(), "ORDER-1", 447, oldScope)
	want := []string{"prune", "assign", "deliver"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("调用顺序 = %v，期望 %v", calls, want)
	}
	if gotUser != 447 || !reflect.DeepEqual(gotChange.OldScope, oldScope) ||
		!gotChange.SyncRetained || !gotChange.EnsureEnabled {
		t.Fatalf("下发参数错误: user=%d change=%+v", gotUser, gotChange)
	}
}

func TestFinishActivationContinuesAfterPruneOrAssignFailure(t *testing.T) {
	var calls []string
	svc := &Service{
		logger: log.New(io.Discard, "", 0),
		pruneNodes: func(context.Context, uint64) (int64, error) {
			calls = append(calls, "prune")
			return 0, errors.New("prune down")
		},
		assignNodes: func(context.Context, uint64) error {
			calls = append(calls, "assign")
			return errors.New("assign down")
		},
		deliverUserAccess: func(context.Context, uint64, uservisibility.Change) error {
			calls = append(calls, "deliver")
			return errors.New("queue down")
		},
	}
	svc.finishActivation(context.Background(), "ORDER-2", 7, uservisibility.Scope{})
	if !reflect.DeepEqual(calls, []string{"prune", "assign", "deliver"}) {
		t.Fatalf("任一步失败不应跳过后续收敛: %v", calls)
	}
}
