package main

import (
	"context"
	"fmt"

	"controlhub-server/internal/uservisibility"
)

// nodeMoveHook 把“绑定从 from 改到 to”转换成只触碰源/目标节点的可见性任务。
type nodeMoveHook struct {
	scope   nodeScopeReader
	deliver func(context.Context, uint64, uservisibility.Change) error
}

type nodeScopeReader interface {
	UserInboundScopeForNodes(ctx context.Context, nodeIDs []int64) (uservisibility.Scope, error)
}

func newNodeMoveHook(scope nodeScopeReader,
	deliver func(context.Context, uint64, uservisibility.Change) error) *nodeMoveHook {
	return &nodeMoveHook{scope: scope, deliver: deliver}
}

// UserMoved 构造来源节点的全量可回收范围，并把同步范围限制在目标节点。
func (h *nodeMoveHook) UserMoved(ctx context.Context, userID uint64, fromNodeID, toNodeID int64) error {
	if h == nil || h.deliver == nil {
		return nil
	}
	oldScope := uservisibility.Scope{}
	if h.scope != nil && fromNodeID > 0 {
		var err error
		oldScope, err = h.scope.UserInboundScopeForNodes(ctx, []int64{fromNodeID})
		if err != nil {
			return fmt.Errorf("读取旧节点 %d 入站失败: %w", fromNodeID, err)
		}
	}
	change := uservisibility.Change{OldScope: oldScope}
	if toNodeID > 0 {
		change.UpdateNodes = []int64{toNodeID}
	} else {
		change.SkipUpdates = true
	}
	return h.deliver(ctx, userID, change)
}
