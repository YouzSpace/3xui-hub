package admin

// 中转规则下发：把面板侧的三层模型压平成 agent 能直接执行的 relay_apply 命令。
//
// 为什么在面板侧压平：
//   - agent 只需要「监听哪个端口、转发到哪、限几路连接」这三件事，
//     线路（Tunnel）的协议/倍率/探测目标是面板的记账概念，agent 不关心；
//   - 一条规则可能挂在多个入口节点上，压平后每个节点只收到与它有关的那些；
//   - agent 的转发器是「全量差量应用」语义（改一条不断其它），所以每次下发
//     都是该节点的完整列表，不需要增量协议。
//
// 什么时候下发：线路或规则的增删改之后，对受影响节点各投一条 relay_apply。
// 同一节点已有 pending 的 relay_apply 时合并成一条（不重复投递）。

import (
	"context"
	"database/sql"
	"fmt"
)

// relayApplyRule 是下发给 agent 的单条规则（字段与 agent/relay.go 的 RelayRule 对齐）。
type relayApplyRule struct {
	ForwardID         uint64
	Name              string
	ListenIP          string
	Port              int
	Target            string
	MaxConn           int
	IPMaxConn         int
	ProxyProtocolSend bool
}

// nodeRelayRules 读出某节点上「启用中的线路 + 启用中的规则」的全部转发。
//
// 停用的线路/规则不下发 —— 停用语义就是「让远端不要监听这个端口」，不下发即达成：
// agent 收到的新列表里没有它，差量应用会把对应 listener 关掉。
func (s *relaySQLStore) nodeRelayRules(ctx context.Context, nodeID uint64) ([]relayApplyRule, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.id, f.name, p.in_ip, p.port, f.remote_addr,
		       f.max_conn, f.ip_max_conn, f.proxy_protocol_send
		FROM relay_forward_ports p
		JOIN relay_forwards f ON f.id = p.forward_id
		JOIN relay_tunnels t ON t.id = f.tunnel_id
		WHERE p.node_id = ? AND f.status = 1 AND t.status = 1
		ORDER BY p.port ASC`, nodeID)
	if err != nil {
		return nil, fmt.Errorf("查询节点转发规则失败: %w", err)
	}
	defer rows.Close()

	var out []relayApplyRule
	for rows.Next() {
		var r relayApplyRule
		var ppSend int
		if err := rows.Scan(&r.ForwardID, &r.Name, &r.ListenIP, &r.Port, &r.Target,
			&r.MaxConn, &r.IPMaxConn, &ppSend); err != nil {
			return nil, err
		}
		r.ProxyProtocolSend = ppSend == 1
		out = append(out, r)
	}
	return out, rows.Err()
}

// affectedNodeIDs 返回某条线路下所有入口节点（用于下发）。
func (s *relaySQLStore) affectedNodeIDs(ctx context.Context, tunnelID uint64) ([]uint64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT p.node_id
		FROM relay_forward_ports p
		JOIN relay_forwards f ON f.id = p.forward_id
		WHERE f.tunnel_id = ?
		ORDER BY p.node_id`, tunnelID)
	if err != nil {
		return nil, fmt.Errorf("查询受影响节点失败: %w", err)
	}
	defer rows.Close()
	var out []uint64
	for rows.Next() {
		var id uint64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// forwardNodeIDs 返回单条规则涉及的入口节点。
func (s *relaySQLStore) forwardNodeIDs(ctx context.Context, forwardID uint64) ([]uint64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT node_id FROM relay_forward_ports WHERE forward_id = ?`, forwardID)
	if err != nil {
		return nil, fmt.Errorf("查询规则入口节点失败: %w", err)
	}
	defer rows.Close()
	var out []uint64
	for rows.Next() {
		var id uint64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// hasPendingRelayApply 判断该节点是不是已经有一条还没被取走的 relay_apply。
//
// 为什么要看：管理员可能连续点几次保存，每次都想下发。合并成一条既省指令队列，
// 也避免 agent 连续重启同一个 listener。
func (s *relaySQLStore) hasPendingRelayApply(ctx context.Context, nodeID uint64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM node_api_commands
		WHERE node_id = ? AND action = 'relay_apply' AND status = 'pending'`, nodeID).Scan(&n)
	if err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, err
	}
	return n > 0, nil
}

// SyncNodes 对一批节点下发当前生效的转发列表。
//
// 返回成功下发的节点数；单节点失败只记日志，不中断其它节点（一条线路挂在
// 五台机器上，不能因为第三台的表写不进去就不管剩下两台）。
func (d *RelayDomain) SyncNodes(ctx context.Context, nodeIDs []uint64) int {
	if len(nodeIDs) == 0 {
		return 0
	}
	if d.nodes == nil {
		d.logger.Printf("中转下发跳过：未注入 NodeStore")
		return 0
	}
	st, ok := d.store.(*relaySQLStore)
	if !ok {
		d.logger.Printf("中转下发跳过：store 不是 SQL 实现")
		return 0
	}

	seen := map[uint64]struct{}{}
	okCount := 0
	for _, nodeID := range nodeIDs {
		if _, dup := seen[nodeID]; dup {
			continue
		}
		seen[nodeID] = struct{}{}

		pending, err := st.hasPendingRelayApply(ctx, nodeID)
		if err != nil {
			d.logger.Printf("中转下发：查询节点 %d 待处理指令失败: %v", nodeID, err)
			continue
		}
		if pending {
			// 已有待取指令：agent 取走时拿到的就是最新列表，不必重复投递。
			okCount++
			continue
		}

		rules, err := st.nodeRelayRules(ctx, nodeID)
		if err != nil {
			d.logger.Printf("中转下发：读取节点 %d 规则失败: %v", nodeID, err)
			continue
		}

		arr := make(jsArr, 0, len(rules))
		for _, r := range rules {
			arr = append(arr, jo(
				"forward_id", r.ForwardID,
				"name", r.Name,
				"listen_ip", r.ListenIP,
				"port", r.Port,
				"target", r.Target,
				"max_conn", r.MaxConn,
				"ip_max_conn", r.IPMaxConn,
				"proxy_protocol_send", r.ProxyProtocolSend,
			))
		}
		payload := jo("rules", arr)

		if _, err := d.nodes.CreateCommand(ctx, nodeID, "relay_apply", payload); err != nil {
			d.logger.Printf("中转下发：向节点 %d 投递失败: %v", nodeID, err)
			continue
		}
		okCount++
	}
	return okCount
}

// syncTunnel 下发一条线路涉及的所有入口节点。
func (d *RelayDomain) syncTunnel(ctx context.Context, tunnelID uint64) {
	st, ok := d.store.(*relaySQLStore)
	if !ok {
		return
	}
	ids, err := st.affectedNodeIDs(ctx, tunnelID)
	if err != nil {
		d.logger.Printf("中转下发：取线路 %d 的入口节点失败: %v", tunnelID, err)
		return
	}
	d.SyncNodes(ctx, ids)
}

// syncForward 下发一条规则涉及的入口节点。
func (d *RelayDomain) syncForward(ctx context.Context, forwardID uint64) {
	st, ok := d.store.(*relaySQLStore)
	if !ok {
		return
	}
	ids, err := st.forwardNodeIDs(ctx, forwardID)
	if err != nil {
		d.logger.Printf("中转下发：取规则 %d 的入口节点失败: %v", forwardID, err)
		return
	}
	d.SyncNodes(ctx, ids)
}
