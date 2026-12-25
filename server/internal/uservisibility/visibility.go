// Package uservisibility 描述用户可见入站快照及新旧差集。
//
// Scope 的键是节点 ID，值是入站 ID 集合。空 Scope 表示“没有可见入站”，
// 不会像 nil inboundIDs 那样被驱动解释成“节点全部入站”。
package uservisibility

import (
	"encoding/json"
	"sort"
)

// Scope 是按节点分组的可见入站快照。
type Scope map[int64]map[int64]bool

// Change 是一次用户权限变化。
//
// UpdateNodes 非空时只同步这些节点；为空时：
//   - SyncRetained=true：同步新快照中的全部入站（套餐配额/到期变化）；
//   - SyncRetained=false：只处理新旧快照差集。
type Change struct {
	OldScope     Scope   `json:"old_scope,omitempty"`
	UpdateNodes  []int64 `json:"update_nodes,omitempty"`
	SyncRetained bool    `json:"sync_retained,omitempty"`
	// SkipUpdates 用于撤销首次分配等只回收、不补发的场景。
	SkipUpdates bool `json:"skip_updates,omitempty"`
	// EnsureEnabled 仅套餐/续费类下发为 true；纯节点迁移不能借机重推所有保留节点。
	EnsureEnabled bool `json:"ensure_enabled,omitempty"`
}

// NodeOperation 是一台节点需要执行的入站级操作。
type NodeOperation struct {
	Remove []int64
	Update []int64
}

// Clone 深拷贝快照，避免调用方修改共享 map。
func (s Scope) Clone() Scope {
	if len(s) == 0 {
		return Scope{}
	}
	out := make(Scope, len(s))
	for nodeID, inbounds := range s {
		copySet := make(map[int64]bool, len(inbounds))
		for inboundID := range inbounds {
			copySet[inboundID] = true
		}
		out[nodeID] = copySet
	}
	return out
}

// Parse 从任务 meta 中解析快照；空值返回空 Scope。
func Parse(raw json.RawMessage) (Scope, error) {
	if len(raw) == 0 {
		return Scope{}, nil
	}
	var out Scope
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = Scope{}
	}
	return out, nil
}

// BuildOperations 根据旧/新快照生成逐节点差集。
//
// 任何空集合都不会产生操作，更不会退化成“整节点全部入站”。
func BuildOperations(oldScope, nextScope Scope, change Change) map[int64]NodeOperation {
	out := map[int64]NodeOperation{}
	updateOnly := int64Set(change.UpdateNodes)

	// 旧有新无：只移除真正消失的入站。
	for nodeID, oldSet := range oldScope {
		nextSet := nextScope[nodeID]
		for inboundID := range oldSet {
			if nextSet[inboundID] {
				continue
			}
			op := out[nodeID]
			op.Remove = append(op.Remove, inboundID)
			out[nodeID] = op
		}
	}

	// 新增与保留项：按调用意图决定同步范围。
	if !change.SkipUpdates {
		for nodeID, nextSet := range nextScope {
			if len(updateOnly) > 0 && !updateOnly[nodeID] {
				continue
			}
			oldSet := oldScope[nodeID]
			op := out[nodeID]
			for inboundID := range nextSet {
				if len(updateOnly) > 0 || change.SyncRetained || !oldSet[inboundID] {
					op.Update = append(op.Update, inboundID)
				}
			}
			out[nodeID] = op
		}
	}

	for nodeID, op := range out {
		sort.Slice(op.Remove, func(i, j int) bool { return op.Remove[i] < op.Remove[j] })
		sort.Slice(op.Update, func(i, j int) bool { return op.Update[i] < op.Update[j] })
		if len(op.Remove) == 0 && len(op.Update) == 0 {
			delete(out, nodeID)
			continue
		}
		out[nodeID] = op
	}
	return out
}

func int64Set(ids []int64) map[int64]bool {
	if len(ids) == 0 {
		return nil
	}
	out := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id > 0 {
			out[id] = true
		}
	}
	return out
}
