package collector

// 用户「可见节点」查询 —— 供 cmd/server 的用户下发（ProvisionUser）在推送 client 前过滤。

import (
	"context"
	"database/sql"
	"fmt"

	"controlhub-server/internal/driver/xray"
	"controlhub-server/internal/groupdispatch"
	"controlhub-server/internal/uservisibility"
)

// VisibleNodeIDs 返回「按该用户当前套餐的组级下发范围，该用户可见的节点 id 集合」。
//
// 判定与 nodeapi 渲染、订阅、对账同源（groupdispatch.NodeVisibilityFilter），
// 因此「下发的节点」与「配置里出现的节点」严格一致：
//   - 默认组「每人 1 台」靠 user_nodes 绑定生效 —— 绑到 A 就只推 A，不再把
//     同组其它节点的 client/adu 也推一遍（这就是「新用户被下发到整组」的根因）；
//   - 裸机 / 显式 full 仍全量；严格组按套餐勾选。
//
// 只在查询失败时返回 error，调用方据此退回「全节点下发」的旧行为（宁可多推，不让人连不上）。
func (c *Collector) VisibleNodeIDs(ctx context.Context, userID uint64) (map[int64]bool, error) {
	scope, err := groupdispatch.LoadScope(ctx, c.db, userID)
	if err != nil {
		return nil, fmt.Errorf("读取套餐组级范围失败: %w", err)
	}
	strictMap, err := groupdispatch.RegionStrictMap(ctx, c.db)
	if err != nil {
		return nil, fmt.Errorf("读取地区严格模式失败: %w", err)
	}
	clause, args := groupdispatch.NodeVisibilityFilter(scope, strictMap, int64(userID))
	rows, err := c.db.QueryContext(ctx, "SELECT n.id FROM nodes n WHERE "+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("查询可见节点失败: %w", err)
	}
	defer rows.Close()

	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// VisibleInboundIDs 返回「按该用户当前套餐，逐入站口径可见的入站 id 集合」（按 node id 分组）。
//
// 与 groupdispatch.InboundVisible 同一套口径（订阅、渲染、节点列表同源）。
// 用户级动作（ProvisionUser 的 adu、toggleClient 的 adu/rmu）不能只按节点级
// VisibleNodeIDs 过滤 —— 一台机器上可能只有一部分入站对这个人可见
// （例如 US11 只给勾了家宽的人 3 条家宽入站，其他 2 条普通入站是均衡组的）。
// 只按节点放行会把同机全部入站都下发给这个人（越权）。
func (c *Collector) VisibleInboundIDs(ctx context.Context, userID uint64) (map[int64]map[int64]bool, error) {
	return c.visibleInboundIDs(ctx, userID, false)
}

func (c *Collector) visibleInboundIDs(ctx context.Context, userID uint64, enabledNodesOnly bool) (map[int64]map[int64]bool, error) {
	scope, err := groupdispatch.LoadScope(ctx, c.db, userID)
	if err != nil {
		return nil, fmt.Errorf("读取套餐组级范围失败: %w", err)
	}
	strictMap, err := groupdispatch.RegionStrictMap(ctx, c.db)
	if err != nil {
		return nil, fmt.Errorf("读取地区严格模式失败: %w", err)
	}
	access, err := c.userDefaultAccessSet(ctx, userID)
	if err != nil {
		return nil, err
	}
	query := `
		SELECT xi.id, xi.node_id, xi.region_id, n.region_id, n.dispatch_mode
		FROM xray_inbounds xi
		JOIN nodes n ON n.id = xi.node_id
		WHERE xi.enabled = 1`
	if enabledNodesOnly {
		query += ` AND n.enabled = 1`
	}
	rows, err := c.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("查询可见入站失败: %w", err)
	}
	defer rows.Close()

	out := map[int64]map[int64]bool{}
	for rows.Next() {
		var (
			inboundID, nodeID int64
			ibRegion, nodeReg sql.NullInt64
			dispatch          sql.NullString
		)
		if err := rows.Scan(&inboundID, &nodeID, &ibRegion, &nodeReg, &dispatch); err != nil {
			return nil, err
		}
		var nodePtr, ibPtr *int64
		if nodeReg.Valid {
			v := nodeReg.Int64
			nodePtr = &v
		}
		if ibRegion.Valid {
			v := ibRegion.Int64
			ibPtr = &v
		}
		if !groupdispatch.InboundVisible(scope, nodePtr, nodeID, ibPtr, strictMap, inboundID,
			dispatch.String == "full", access[nodeID]) {
			continue
		}
		if out[nodeID] == nil {
			out[nodeID] = map[int64]bool{}
		}
		out[nodeID][inboundID] = true
	}
	return out, rows.Err()
}

// PlanInboundIDs 返回用户当前套餐/绑定对应的入站范围，不因账号停用、到期或超量清空。
//
// 用于改套餐/迁移前抓旧范围：旧套餐可能曾下发过 client，即使此刻配额已用尽，
// 降级/换绑时也需要把旧入站回收干净。
func (c *Collector) PlanInboundIDs(ctx context.Context, userID uint64) (uservisibility.Scope, error) {
	user, err := c.loadUser(ctx, int64(userID))
	if err != nil {
		return nil, err
	}
	if user == nil || !user.PlanID.Valid {
		return uservisibility.Scope{}, nil
	}
	return c.planInboundIDsForUser(ctx, userID, *user, false)
}

// TargetInboundIDs 返回用户此刻真正应保留的入站目标集合。
//
// 无套餐、账号停用、到期、超量或用户不存在时返回空集合，绝不复用 LoadScope 的
// “无套餐=不受限”口径，否则会把无套餐用户重新推到全部节点。
func (c *Collector) TargetInboundIDs(ctx context.Context, userID uint64) (uservisibility.Scope, error) {
	user, err := c.loadUser(ctx, int64(userID))
	if err != nil {
		return nil, err
	}
	if user == nil || !user.Enabled || !user.PlanID.Valid || banReasonAt(*user, c.now()) != "" {
		return uservisibility.Scope{}, nil
	}
	return c.planInboundIDsForUser(ctx, userID, *user, true)
}

func (c *Collector) planInboundIDsForUser(ctx context.Context, userID uint64, user userRow, enabledNodesOnly bool) (uservisibility.Scope, error) {
	var planID int64
	err := c.db.QueryRowContext(ctx, "SELECT id FROM plans WHERE id = ?", user.PlanID.Int64).Scan(&planID)
	if err == sql.ErrNoRows {
		return uservisibility.Scope{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("确认用户套餐是否存在失败: %w", err)
	}
	raw, err := c.visibleInboundIDs(ctx, userID, enabledNodesOnly)
	if err != nil {
		return nil, err
	}
	out := make(uservisibility.Scope, len(raw))
	for nodeID, set := range raw {
		out[nodeID] = set
	}
	return out, nil
}

// UserInboundScopeForNodes 返回指定节点上全部“支持按用户热增删”的启用入站。
//
// 用于改绑/迁移无法在改库前逐用户抓快照的场景：只构造来源节点的旧范围，
// 不会把“全部节点”当成旧范围。
func (c *Collector) UserInboundScopeForNodes(ctx context.Context, nodeIDs []int64) (uservisibility.Scope, error) {
	out := uservisibility.Scope{}
	source := &xraySource{c: c}
	for _, nodeID := range nodeIDs {
		if nodeID <= 0 {
			continue
		}
		inbounds, err := source.EnabledInbounds(ctx, nodeID)
		if err != nil {
			return nil, err
		}
		set := map[int64]bool{}
		for _, ib := range inbounds {
			if xray.InboundSupportsUsers(ib) {
				set[ib.ID] = true
			}
		}
		if len(set) > 0 {
			out[nodeID] = set
		}
	}
	return out, nil
}

// userDefaultAccessSet 返回该用户「默认组可见性」的节点集合：user_nodes 绑定 ∪ node_group_legacy 存量名单。
func (c *Collector) userDefaultAccessSet(ctx context.Context, userID uint64) (map[int64]bool, error) {
	rows, err := c.db.QueryContext(ctx, `
		SELECT node_id FROM user_nodes WHERE user_id = ?
		UNION
		SELECT node_id FROM node_group_legacy WHERE user_id = ?`, userID, userID)
	if err != nil {
		return nil, fmt.Errorf("查询用户默认组访问集失败: %w", err)
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("读取用户默认组访问集失败: %w", err)
		}
		out[id] = true
	}
	return out, rows.Err()
}
