package main

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"controlhub-server/internal/uservisibility"
)

type fakeNodeScopeReader struct {
	nodes []int64
	scope uservisibility.Scope
	err   error
}

func (f *fakeNodeScopeReader) UserInboundScopeForNodes(_ context.Context, nodeIDs []int64) (uservisibility.Scope, error) {
	f.nodes = append(f.nodes, nodeIDs...)
	return f.scope, f.err
}

func TestNodeMoveHookTargetsOnlySourceAndDestination(t *testing.T) {
	reader := &fakeNodeScopeReader{
		scope: uservisibility.Scope{101: {11: true, 12: true}},
	}
	var gotUser uint64
	var gotChange uservisibility.Change
	hook := newNodeMoveHook(reader, func(_ context.Context, userID uint64, change uservisibility.Change) error {
		gotUser = userID
		gotChange = change
		return nil
	})

	if err := hook.UserMoved(context.Background(), 447, 101, 202); err != nil {
		t.Fatalf("UserMoved: %v", err)
	}
	if gotUser != 447 || !reflect.DeepEqual(reader.nodes, []int64{101}) {
		t.Fatalf("源节点范围错误: user=%d nodes=%v", gotUser, reader.nodes)
	}
	if !reflect.DeepEqual(gotChange.OldScope, reader.scope) ||
		!reflect.DeepEqual(gotChange.UpdateNodes, []int64{202}) || gotChange.SkipUpdates {
		t.Fatalf("迁移变更错误: %+v", gotChange)
	}
}

func TestNodeMoveHookUndoFirstAssignmentOnlyRemoves(t *testing.T) {
	reader := &fakeNodeScopeReader{scope: uservisibility.Scope{303: {31: true}}}
	var got uservisibility.Change
	hook := newNodeMoveHook(reader, func(_ context.Context, _ uint64, change uservisibility.Change) error {
		got = change
		return nil
	})
	if err := hook.UserMoved(context.Background(), 7, 303, 0); err != nil {
		t.Fatalf("UserMoved: %v", err)
	}
	if len(got.UpdateNodes) != 0 || !got.SkipUpdates ||
		!reflect.DeepEqual(got.OldScope, uservisibility.Scope{303: {31: true}}) {
		t.Fatalf("撤销首次分配只能回收源节点: %+v", got)
	}
}

func TestNodeMoveHookScopeFailureStopsDelivery(t *testing.T) {
	reader := &fakeNodeScopeReader{err: errors.New("db down")}
	called := false
	hook := newNodeMoveHook(reader, func(context.Context, uint64, uservisibility.Change) error {
		called = true
		return nil
	})
	if err := hook.UserMoved(context.Background(), 7, 101, 202); err == nil {
		t.Fatal("读取源节点失败必须返回错误")
	}
	if called {
		t.Fatal("抓旧范围失败时不得派发不完整任务")
	}
}
