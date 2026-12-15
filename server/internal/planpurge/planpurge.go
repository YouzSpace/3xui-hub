// Package planpurge 清理「管理员已软删除、且已经没有任何用户引用」的套餐。
//
// 套餐软删除后仍要服务已购用户（套餐文字展示、流量重置、周期自动重置都要读到它），
// 所以只能等最后一个用户也不再引用（users.plan_id 不指向它）时，才物理删除套餐行。
// 过期、停用、软删的账号都算引用：只要用户行还挂着这个 plan_id，套餐就还要留着。
//
// 删除套餐前先把历史订单的套餐名抄进快照、plan_id 置空：
// orders.plan_id 的外键是 ON DELETE CASCADE，直接删套餐会把历史订单一起删掉。
package planpurge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// PurgeIfUnused 尝试物理删除一个已软删除的套餐；返回是否真的删除了。
//
// 只有同时满足以下条件才删除：
//   - plans.deleted_at 非空（没软删除的套餐不动）；
//   - users 里没有任何一行 plan_id 指向它（过期/停用/软删账号都算引用）。
//   - 没有任何状态为 pending 的订单还指向它（待支付单还要靠套餐行完成开通/重置；
//     历史 paid/failed/expired 订单不算引用，会被保留并写入套餐名快照）。
//
// 事务内先锁套餐行再数引用，避免与「给用户分配/切换套餐」并发时把仍被引用的套餐删掉。
// 未删除、已被别的请求删掉、或仍有用户引用时返回 (false, nil)。
func PurgeIfUnused(ctx context.Context, db *sql.DB, planID uint64) (bool, error) {
	if db == nil || planID == 0 {
		return false, nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("开启套餐清理事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var name string
	err = tx.QueryRowContext(ctx,
		`SELECT name FROM plans WHERE id = ? AND deleted_at IS NOT NULL FOR UPDATE`, planID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("读取待清理套餐失败: %w", err)
	}

	var refs int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM users WHERE plan_id = ?`, planID).Scan(&refs); err != nil {
		return false, fmt.Errorf("统计套餐引用用户失败: %w", err)
	}
	if refs > 0 {
		return false, nil
	}

	var pendingOrders int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM orders WHERE plan_id = ? AND status = 'pending'`, planID).Scan(&pendingOrders); err != nil {
		return false, fmt.Errorf("统计待支付订单失败: %w", err)
	}
	if pendingOrders > 0 {
		return false, nil
	}

	// 先把订单与套餐解绑并留下名称快照，再删套餐（外键才不会级联删订单）。
	if _, err := tx.ExecContext(ctx,
		`UPDATE orders SET plan_name_snapshot = ?, plan_id = NULL WHERE plan_id = ?`,
		name, planID); err != nil {
		return false, fmt.Errorf("保留套餐历史订单失败: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`DELETE FROM plans WHERE id = ? AND deleted_at IS NOT NULL`, planID)
	if err != nil {
		return false, fmt.Errorf("删除套餐失败: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return false, fmt.Errorf("读取删除套餐结果失败: %w", err)
	} else if n == 0 {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("提交套餐清理事务失败: %w", err)
	}
	return true, nil
}
