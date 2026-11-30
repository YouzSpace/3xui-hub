package nodeapi

import (
	"context"
	"database/sql"
	"fmt"
)

// 断崖保护（issue #163 建议 A，返工说明 3.1）。
//
// 事故形态：面板的「下发意图」被算错（例如节点被误切成 group 模式、或套餐勾选配置错），
// 渲染结果从「上百个客户端」直接掉到 0；内核重启后所有人被踢。
//
// 保护方式：记录该节点**上一次成功下发的客户端数**（nodes.render_clients）。
// 若这次要发 0 个、而上次 > 0 → 拒绝下发（HTTP 500，节点继续用旧配置跑），并打告警日志。
//
// 为什么判据不能是「简单 0」：严格组入站合法可以为 0 个客户端（没有套餐勾它）。
// 只有「上一版确实有客户端」时才说明这是断崖，而不是正常的新机器/空组。

// renderClientsUnknown 表示「还没有成功下发过」（列默认值）。
const renderClientsUnknown = -1

// countInjectedClients 数出这次渲染真正注入到各入站的客户端总数。
func countInjectedClients(d *RenderData) int {
	if d == nil {
		return 0
	}
	if d.UsersByInbound != nil {
		n := 0
		for _, users := range d.UsersByInbound {
			n += len(users)
		}
		return n
	}
	// 没有按入站拆分时退化成节点级人数（预览路径 / 老路径）。
	return len(d.Users)
}

// shouldBlockCliff 判断是否该因「客户端数断崖」拒绝下发。
//
// prev 是上次成功下发的客户端数（-1 = 从未下发过）；now 是本次要发的数量。
func shouldBlockCliff(prev, now int) bool {
	return prev > 0 && now == 0
}

// renderClientsOf 读该节点上次成功下发的客户端数（-1 = 未知/从未下发）。
func (r *Repo) renderClientsOf(ctx context.Context, nodeID int64) (int, error) {
	var n sql.NullInt64
	err := r.DB.QueryRowContext(ctx, "SELECT render_clients FROM nodes WHERE id = ?", nodeID).Scan(&n)
	if err != nil {
		if err == sql.ErrNoRows {
			return renderClientsUnknown, nil
		}
		return renderClientsUnknown, fmt.Errorf("查询节点 %d 上次下发客户端数失败: %w", nodeID, err)
	}
	if !n.Valid {
		return renderClientsUnknown, nil
	}
	return int(n.Int64), nil
}

// setRenderClients 记录本次成功下发的客户端数（只在真下发时写，拒绝下发时不写）。
func (r *Repo) setRenderClients(ctx context.Context, nodeID int64, clients int) error {
	if _, err := r.DB.ExecContext(ctx, "UPDATE nodes SET render_clients = ? WHERE id = ?", clients, nodeID); err != nil {
		return fmt.Errorf("记录节点 %d 下发客户端数失败: %w", nodeID, err)
	}
	return nil
}
