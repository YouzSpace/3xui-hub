package groupdispatch

import (
	"context"
	"database/sql"
	"fmt"
)

// DBTX 是 *sql.DB / *sql.Tx 的公共子集，存量名单的读写要能放进事务里。
type DBTX interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// UsableUserWhere 是「还能正常使用」的统一 SQL 谓词（users 别名必须是 u）。
//
// 存量名单只保留这类用户：有套餐、启用、未软删、未到期，且总量/月量都还有余量。
// 回填、快照、存量清理共用同一口径 —— 没有购买过、套餐已失效、禁用、超量的用户
// 不算存量，不写名单，也不参与绑定。
const UsableUserWhere = `
	u.plan_id IS NOT NULL
	AND u.enabled = 1
	AND u.deleted_at IS NULL
	AND u.traffic_disabled_at IS NULL
	AND (u.expired_at IS NULL OR u.expired_at > NOW())
	AND (u.traffic_limit = 0 OR u.traffic_used < u.traffic_limit)
	AND (u.monthly_traffic_limit = 0 OR u.monthly_traffic_used < u.monthly_traffic_limit)`

// LegacyUserSet 取一台节点的存量名单 user_id 集合。
//
// 已经在本组 user_nodes 绑过其它机器的用户不返回：绑定的优先级高于存量，
// 否则老用户换套餐 / 批量入组后会同时看到同组多台节点。
func LegacyUserSet(ctx context.Context, db DBTX, nodeID int64) (map[int64]bool, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT l.user_id
		FROM node_group_legacy l
		JOIN nodes n ON n.id = l.node_id
		WHERE l.node_id = ?
		  AND NOT EXISTS (
			SELECT 1 FROM user_nodes un
			JOIN nodes n2 ON n2.id = un.node_id
			WHERE un.user_id = l.user_id AND n2.region_id = n.region_id
		  )`, nodeID)
	if err != nil {
		return nil, fmt.Errorf("查询存量名单失败: %w", err)
	}
	defer rows.Close()

	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("读取存量名单失败: %w", err)
		}
		out[id] = true
	}
	return out, rows.Err()
}

// SnapshotNodeViewers 在节点进入均衡组前，把它「当前能看到」的用户写进存量名单。
//
// 这是老用户保护：存量 = 没有 user_nodes 绑定、但订阅里实际已经有这台节点的用户。
// 只快照「还能正常使用」的用户（见 UsableUserWhere）；没有购买过 / 套餐到期 / 禁用 /
// 超量的用户不写名单。targetRegionID 是即将进入的默认组 id：已经在该组绑过其它机器的
// 用户由 user_nodes 决定可见性，不再写存量，避免同组多台同时可见。
// 新建节点直接落在均衡组时不会调用本函数 → 名单为空 → 默认 0 人可见。
func SnapshotNodeViewers(ctx context.Context, db DBTX, nodeID int64, targetRegionID int64) (int64, error) {
	var (
		regionID sql.NullInt64
		strict   bool
		dispatch string
	)
	if err := db.QueryRowContext(ctx, `
		SELECT n.region_id, COALESCE(r.strict, 0), n.dispatch_mode
		FROM nodes n
		LEFT JOIN regions r ON r.id = n.region_id
		WHERE n.id = ?`, nodeID).Scan(&regionID, &strict, &dispatch); err != nil {
		return 0, fmt.Errorf("读取节点组状态失败: %w", err)
	}
	var regionPtr *int64
	if regionID.Valid {
		v := regionID.Int64
		regionPtr = &v
	}
	nctx, err := LoadNodeCtx(ctx, db, nodeID, regionPtr, strict, dispatch == "full")
	if err != nil {
		return 0, err
	}

	bound, err := userNodeSet(ctx, db, nodeID)
	if err != nil {
		return 0, err
	}
	legacy, err := LegacyUserSet(ctx, db, nodeID)
	if err != nil {
		return 0, err
	}

	rows, err := db.QueryContext(ctx, `
		SELECT u.id, COALESCE(p.plan_grants, ''), COALESCE(p.include_local, 1)
		FROM users u
		LEFT JOIN plans p ON p.id = u.plan_id
		WHERE `+UsableUserWhere+`
		  AND NOT EXISTS (
			SELECT 1 FROM user_nodes un
			JOIN nodes n2 ON n2.id = un.node_id
			WHERE un.user_id = u.id AND n2.region_id = ?
		  )`, targetRegionID)
	if err != nil {
		return 0, fmt.Errorf("查询存量用户失败: %w", err)
	}
	defer rows.Close()

	var ids []int64
	for rows.Next() {
		var (
			uid          int64
			grants       sql.NullString
			includeLocal sql.NullBool
		)
		if err := rows.Scan(&uid, &grants, &includeLocal); err != nil {
			return 0, fmt.Errorf("读取存量用户失败: %w", err)
		}
		scope, err := ParseGrants(grants.String)
		if err != nil {
			continue
		}
		scope.IncludePublic = !includeLocal.Valid || includeLocal.Bool
		if scope.NodeVisible(nctx, bound[uid], legacy[uid]) {
			ids = append(ids, uid)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("遍历存量用户失败: %w", err)
	}

	for _, uid := range ids {
		if _, err := db.ExecContext(ctx,
			"INSERT IGNORE INTO node_group_legacy (node_id, user_id) VALUES (?, ?)", nodeID, uid); err != nil {
			return 0, fmt.Errorf("写存量名单失败: %w", err)
		}
	}
	return int64(len(ids)), nil
}

func userNodeSet(ctx context.Context, db DBTX, nodeID int64) (map[int64]bool, error) {
	rows, err := db.QueryContext(ctx, "SELECT user_id FROM user_nodes WHERE node_id = ?", nodeID)
	if err != nil {
		return nil, fmt.Errorf("查询节点绑定失败: %w", err)
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("读取节点绑定失败: %w", err)
		}
		out[id] = true
	}
	return out, rows.Err()
}

// DeleteLegacyForUserInNodeRegion 删除某用户在 nodeID 所属地区的全部存量名单行。
//
// 一旦 user_nodes 绑定成功，该地区的可见性就只能由绑定决定：旧存量行如果留着，
// 用户会同时看到同组其它节点，「每人每组一台」和容量统计都会失真。分配、批量入组
// 都要在写入绑定的同一事务里调用它。
func DeleteLegacyForUserInNodeRegion(ctx context.Context, db DBTX, userID uint64, nodeID int64) error {
	_, err := db.ExecContext(ctx, `
		DELETE l FROM node_group_legacy l
		JOIN nodes n ON n.id = l.node_id
		JOIN nodes target ON target.id = ?
		WHERE l.user_id = ? AND n.region_id = target.region_id`, nodeID, userID)
	if err != nil {
		return fmt.Errorf("清理节点存量名单失败: %w", err)
	}
	return nil
}
