package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"

	"controlhub-server/internal/groupdispatch"
)

// Assign 为该用户在「还没有绑定记录的每一个地区」里各分配一个节点。
//
// 触发时机只有：建号、换套餐（含支付成功后的套餐生效）。**不会**在节点改归属、
// 往均衡组加机器时自动给存量老用户补绑定——「之前的老用户一点不改」是产品硬口径
// （见 groupdispatch 包注释）。给老用户批量补绑定只能走管理员显式操作
// 「老用户批量入组」，不是自动流程。
//
// 单个地区失败（该地区没有可售节点等）不打断其他地区：继续处理后面的地区，
// 最后把所有错误汇总（errors.Join）返回 —— 调用方用 errors.Is(err, ErrNoCapacity)
// 判断是否只是「该地区暂无可售」。返回值只包含真正写入的绑定。
func (s *Scheduler) Assign(ctx context.Context, userID uint64) ([]Assignment, error) {
	regionIDs, err := s.unboundRegions(ctx, userID)
	if err != nil {
		return nil, err
	}
	assigned := make([]Assignment, 0, len(regionIDs))
	var errs []error
	for _, regionID := range regionIDs {
		nodeID, err := s.AssignRegion(ctx, userID, regionID)
		if err != nil {
			errs = append(errs, fmt.Errorf("地区 %d: %w", regionID, err))
			continue
		}
		assigned = append(assigned, Assignment{RegionID: regionID, NodeID: nodeID})
	}
	return assigned, errors.Join(errs...)
}

// AssignRegion 为单个地区分配一个节点（Assign 的内部实现，测试也直接调）。
//
// 顺序：先看该用户在这个地区是否已有绑定（有就直接返回，不重复分）→ 抢地区锁 →
// 在锁内重新算一遍候选（避免并发下两个请求挑到同一台已满节点）→ INSERT IGNORE 写入。
func (s *Scheduler) AssignRegion(ctx context.Context, userID uint64, regionID int64) (int64, error) {
	if nodeID, ok, err := s.boundNodeInRegion(ctx, userID, regionID); err != nil {
		return 0, err
	} else if ok {
		return nodeID, nil
	}

	unlock, err := s.lockRegion(ctx, regionID)
	if err != nil {
		return 0, err
	}
	defer unlock()

	candidates, err := s.candidates(ctx, regionID)
	if err != nil {
		return 0, err
	}
	nodeID, err := pickNode(candidates)
	if err != nil {
		return 0, err
	}
	// 绑定与「清同组旧存量」必须原子：只写绑定不清存量，用户会同时看到同组多台；
	// 只清存量不写绑定，用户会瞬间失去该组的所有入口。
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("开启用户节点绑定事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx,
		"INSERT IGNORE INTO user_nodes (user_id, node_id) VALUES (?, ?)", userID, nodeID); err != nil {
		return 0, fmt.Errorf("写入用户节点绑定失败: %w", err)
	}
	if err := groupdispatch.DeleteLegacyForUserInNodeRegion(ctx, tx, userID, nodeID); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("提交用户节点绑定失败: %w", err)
	}
	return nodeID, nil
}

// boundNodeInRegion 查该用户在这个地区已经绑定的节点（没有则 ok=false）。
func (s *Scheduler) boundNodeInRegion(ctx context.Context, userID uint64, regionID int64) (int64, bool, error) {
	var nodeID int64
	err := s.db.QueryRowContext(ctx, `
		SELECT un.node_id
		FROM user_nodes un
		JOIN nodes n ON n.id = un.node_id
		WHERE un.user_id = ? AND n.region_id = ?
		ORDER BY un.node_id
		LIMIT 1`, userID, regionID).Scan(&nodeID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("查询用户地区绑定失败: %w", err)
	}
	return nodeID, true, nil
}

// PrunePlanRegions 只清掉新套餐下不再适用的默认组绑定，返回删除的 user_nodes 行数。
//
// 仍有效的默认组绑定原样保留：同一地区换套餐不换机、不刷新订阅也不断线。
// 无套餐/套餐已不存在，或新套餐不含本地节点时，才清空默认组绑定；含本地节点时
// 只移除缺节点/严格组上的无效绑定。plans.region_ids 已由 plan_grants 取代，
// 这里不再读取它，避免旧脏数据误删仍有效的绑定。
// 严格组与 node_group_legacy 使用同一口径收敛。
func (s *Scheduler) PrunePlanRegions(ctx context.Context, userID uint64) (int64, error) {
	var foundID sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT p.id
		FROM users u
		LEFT JOIN plans p ON p.id = u.plan_id
		WHERE u.id = ?`, userID).Scan(&foundID)
	if errors.Is(err, sql.ErrNoRows) {
		return s.clearUserBindings(ctx, userID)
	}
	if err != nil {
		return 0, fmt.Errorf("查询用户当前套餐失败: %w", err)
	}
	if !foundID.Valid {
		return s.clearUserBindings(ctx, userID)
	}

	scope, err := groupdispatch.LoadScope(ctx, s.db, userID)
	if err != nil {
		return 0, err
	}
	if !scope.IncludePublic {
		return s.clearUserBindings(ctx, userID)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("开启换套餐清绑定事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	pruned, err := deleteInvalidBindings(ctx, tx, `
		SELECT un.node_id, n.id, COALESCE(r.strict, 0)
		FROM user_nodes un
		LEFT JOIN nodes n ON n.id = un.node_id
		LEFT JOIN regions r ON r.id = n.region_id
		WHERE un.user_id = ?`, "user_nodes", userID)
	if err != nil {
		return 0, fmt.Errorf("换套餐清 user_nodes 失败: %w", err)
	}
	if _, err := deleteInvalidBindings(ctx, tx, `
		SELECT l.node_id, n.id, COALESCE(r.strict, 0)
		FROM node_group_legacy l
		LEFT JOIN nodes n ON n.id = l.node_id
		LEFT JOIN regions r ON r.id = n.region_id
		WHERE l.user_id = ?`, "node_group_legacy", userID); err != nil {
		return 0, fmt.Errorf("换套餐清 node_group_legacy 失败: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("提交换套餐清绑定失败: %w", err)
	}
	return pruned, nil
}

func defaultBindingAllowed(nodeExists sql.NullInt64, regionStrict bool) bool {
	return nodeExists.Valid && !regionStrict
}

func (s *Scheduler) clearUserBindings(ctx context.Context, userID uint64) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("开启清空用户绑定事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, "DELETE FROM user_nodes WHERE user_id = ?", userID)
	if err != nil {
		return 0, fmt.Errorf("清空 user_nodes 失败: %w", err)
	}
	pruned, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx, "DELETE FROM node_group_legacy WHERE user_id = ?", userID); err != nil {
		return 0, fmt.Errorf("清空 node_group_legacy 失败: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("提交清空用户绑定失败: %w", err)
	}
	return pruned, nil
}

func deleteInvalidBindings(ctx context.Context, tx *sql.Tx, query, table string,
	userID uint64) (int64, error) {
	rows, err := tx.QueryContext(ctx, query, userID)
	if err != nil {
		return 0, err
	}
	var invalid []int64
	for rows.Next() {
		var (
			nodeID       int64
			nodeExists   sql.NullInt64
			regionStrict bool
		)
		if err := rows.Scan(&nodeID, &nodeExists, &regionStrict); err != nil {
			rows.Close()
			return 0, err
		}
		if !defaultBindingAllowed(nodeExists, regionStrict) {
			invalid = append(invalid, nodeID)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	var deleted int64
	for _, nodeID := range invalid {
		var res sql.Result
		switch table {
		case "user_nodes":
			res, err = tx.ExecContext(ctx,
				"DELETE FROM user_nodes WHERE user_id = ? AND node_id = ?", userID, nodeID)
		case "node_group_legacy":
			res, err = tx.ExecContext(ctx,
				"DELETE FROM node_group_legacy WHERE user_id = ? AND node_id = ?", userID, nodeID)
		default:
			return deleted, fmt.Errorf("不支持的绑定表: %s", table)
		}
		if err != nil {
			return deleted, err
		}
		n, _ := res.RowsAffected()
		deleted += n
	}
	return deleted, nil
}

// unboundRegions 返回该用户「一条绑定记录都没有」的地区，按 regions.sort、id 排序。
//
// 组级下发模型（设计说明 §5）：
//   - 只对**默认组**（regions.strict = 0）做「每人 1 台」的分配与均衡；
//   - **严格组不参与均衡**：套餐勾了就整组下发，不需要按人头绑定；
//   - **纯严格套餐（有勾选且不含本地节点）完全不分配**：它不发公共线路、不占容量、不写
//     user_nodes；合并套餐（有勾选 + 含本地节点）的默认组口径与普通套餐一致，照常分配。
//
// 口径必须与可见性一致：能被分配到 → 一定看得到；看得到默认组 → 一定在某个默认组分配过。
func (s *Scheduler) unboundRegions(ctx context.Context, userID uint64) ([]int64, error) {
	scope, err := groupdispatch.LoadScope(ctx, s.db, userID)
	if err != nil {
		return nil, err
	}
	// 纯严格套餐：不分配（勾选内容全给，勾选本身就是通行证，不占默认组容量）。
	if scope.AnyGrants && !scope.IncludePublic {
		return nil, nil
	}
	// 全节点下发调试开关：不分配（该用户所有节点都可见，绑定没有意义）。
	if scope.AllNodes {
		return nil, nil
	}

	query := `
		SELECT r.id
		FROM regions r
		WHERE r.strict = 0
		  AND r.id NOT IN (
			SELECT n.region_id
			FROM user_nodes un
			JOIN nodes n ON n.id = un.node_id
			WHERE un.user_id = ? AND n.region_id IS NOT NULL
		)
		ORDER BY r.sort, r.id`

	rows, err := s.db.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("查询未绑定的地区失败: %w", err)
	}
	defer rows.Close()

	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("读取未绑定地区失败: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历未绑定地区失败: %w", err)
	}
	return ids, nil
}

// candidate 是一个候选节点及其当前负载。
type candidate struct {
	id       int64
	capacity int64 // -1 表示 NULL（不限）
	bound    int64 // 已绑用户数（user_nodes 行数）
}

// full 判断节点是否已经满容量（capacity 为 NULL 时永不满足）。
func (c candidate) full() bool {
	return c.capacity >= 0 && c.bound >= c.capacity
}

// candidates 取该地区的候选节点：enabled=1 且 status='online'（离线节点不参与分配），
// 已绑用户数用 user_nodes 行数统计。
func (s *Scheduler) candidates(ctx context.Context, regionID int64) ([]candidate, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT n.id, n.capacity, COUNT(CASE WHEN `+groupdispatch.UsableUserWhere+` THEN 1 END)
		FROM nodes n
		LEFT JOIN user_nodes un ON un.node_id = n.id
		LEFT JOIN users u ON u.id = un.user_id
		WHERE n.enabled = 1 AND n.status = 'online' AND n.region_id = ?
		  -- 端口全部归严格组的机器不参与均衡（它没有入口给默认组用户，
		  -- 分给他只会写一条用不上的绑定、白占容量）。
		  AND (NOT EXISTS (SELECT 1 FROM xray_inbounds xi0 WHERE xi0.node_id = n.id AND xi0.enabled = 1)
		       OR EXISTS (SELECT 1 FROM xray_inbounds xi1
		                  LEFT JOIN regions r1 ON r1.id = xi1.region_id
		                  WHERE xi1.node_id = n.id AND xi1.enabled = 1
		                    AND (xi1.region_id IS NULL OR COALESCE(r1.strict, 0) = 0)))
		GROUP BY n.id, n.capacity
		ORDER BY n.id`, regionID)
	if err != nil {
		return nil, fmt.Errorf("查询地区候选节点失败: %w", err)
	}
	defer rows.Close()

	var out []candidate
	for rows.Next() {
		var (
			c        candidate
			capacity sql.NullInt64
		)
		if err := rows.Scan(&c.id, &capacity, &c.bound); err != nil {
			return nil, fmt.Errorf("读取候选节点失败: %w", err)
		}
		c.capacity = -1
		if capacity.Valid {
			c.capacity = capacity.Int64
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历候选节点失败: %w", err)
	}
	return out, nil
}

// pickNode 选节点：满载的排除；剩下按「空闲名额 = capacity − bound」降序（空得越多越优先，
// capacity 为 NULL 的排最后）；同一档空闲量的候选**随机抽一台**（不再固定 id 最小）。
//
// 2026-12-14 口径：只数「有效套餐用户」的绑定（见 candidates SQL 的 UsableUserWhere）。
func pickNode(cands []candidate) (int64, error) {
	usable := make([]candidate, 0, len(cands))
	for _, c := range cands {
		if c.full() {
			continue
		}
		usable = append(usable, c)
	}
	if len(usable) == 0 {
		return 0, ErrNoCapacity
	}
	// 空闲最多的一档（同档随机）；capacity<=0（不限）视为最后一档。
	best := make([]candidate, 0, len(usable))
	bestFree := int64(-2)
	for _, c := range usable {
		free := int64(-1) // capacity NULL / <=0 → 最后一档
		if c.capacity > 0 {
			free = c.capacity - c.bound
		}
		if free > bestFree {
			best = append(best[:0], c)
			bestFree = free
		} else if free == bestFree {
			best = append(best, c)
		}
	}
	return best[rand.IntN(len(best))].id, nil
}
