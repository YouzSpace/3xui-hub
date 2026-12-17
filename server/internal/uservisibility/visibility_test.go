package uservisibility

import (
	"reflect"
	"testing"
)

func scopeOf(values map[int64][]int64) Scope {
	out := Scope{}
	for nodeID, ids := range values {
		set := map[int64]bool{}
		for _, id := range ids {
			set[id] = true
		}
		out[nodeID] = set
	}
	return out
}

func TestBuildOperationsDegradeOnlyRemovedInbounds(t *testing.T) {
	oldScope := scopeOf(map[int64][]int64{101: {11, 12, 13}})
	nextScope := scopeOf(map[int64][]int64{101: {11}})

	got := BuildOperations(oldScope, nextScope, Change{SyncRetained: true})
	want := map[int64]NodeOperation{
		101: {Remove: []int64{12, 13}, Update: []int64{11}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("差集错误:\n got=%#v\nwant=%#v", got, want)
	}
}

func TestBuildOperationsAddsNewNodeAndLeavesUnrelatedUntouched(t *testing.T) {
	oldScope := scopeOf(map[int64][]int64{101: {11}})
	nextScope := scopeOf(map[int64][]int64{101: {11}, 202: {21}})

	got := BuildOperations(oldScope, nextScope, Change{})
	want := map[int64]NodeOperation{202: {Update: []int64{21}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("差集错误:\n got=%#v\nwant=%#v", got, want)
	}
}

func TestBuildOperationsQuotaOnlySyncsRetainedWithoutRemove(t *testing.T) {
	scope := scopeOf(map[int64][]int64{101: {11, 12}})
	got := BuildOperations(scope, scope, Change{SyncRetained: true})
	want := map[int64]NodeOperation{101: {Update: []int64{11, 12}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("差集错误:\n got=%#v\nwant=%#v", got, want)
	}
}

func TestBuildOperationsNodeMoveOnlyTouchesExplicitTarget(t *testing.T) {
	oldScope := scopeOf(map[int64][]int64{101: {11, 12}})
	nextScope := scopeOf(map[int64][]int64{
		101: {11},
		202: {21},
		303: {31},
	})
	got := BuildOperations(oldScope, nextScope, Change{UpdateNodes: []int64{202}})
	want := map[int64]NodeOperation{
		101: {Remove: []int64{12}},
		202: {Update: []int64{21}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("节点迁移应只处理源/目标节点:\n got=%#v\nwant=%#v", got, want)
	}
}

func TestBuildOperationsUndoFirstAssignmentRemovesWithoutBroadcast(t *testing.T) {
	oldScope := scopeOf(map[int64][]int64{101: {11, 12}})
	nextScope := scopeOf(map[int64][]int64{
		202: {21},
		303: {31},
	})
	got := BuildOperations(oldScope, nextScope, Change{SkipUpdates: true})
	want := map[int64]NodeOperation{101: {Remove: []int64{11, 12}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("撤销首次分配只能回收，不能广播 adu:\n got=%#v\nwant=%#v", got, want)
	}
}

func TestBuildOperationsEmptyScopesAreNoop(t *testing.T) {
	if got := BuildOperations(nil, Scope{}, Change{SyncRetained: true}); len(got) != 0 {
		t.Fatalf("空快照不能生成操作: %#v", got)
	}
}
