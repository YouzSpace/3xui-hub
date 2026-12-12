package collector

// 用户「可见节点」查询 —— 供 cmd/server 的用户下发（ProvisionUser）在推送 client 前过滤。

import (
	"context"
	"fmt"

	"controlhub-server/internal/groupdispatch"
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
