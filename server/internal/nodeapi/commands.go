package nodeapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"controlhub-server/internal/crypto"
)

// 指令队列：逐条对齐 app/Models/NodeApiCommand.php + app/Services/NodeApiCommandService.php。
//
// 核心不变量（behavior-contract.md §6）：认领必须是
//   UPDATE ... SET status='acknowledged' WHERE id=? AND status='pending'
// 只有 RowsAffected==1 才算抢到；WS 通道与 HTTP 长轮询并发时不会重复下发。

// 指令状态常量（与 PHP 一致）。
const (
	StatusPending      = "pending"
	StatusAcknowledged = "acknowledged"
	StatusSuccess      = "success"
	StatusFailed       = "failed"
)

// EncryptedResultPrefix 标记 result 是 APP_KEY 加密后的密文（读取侧据此解密）。
const EncryptedResultPrefix = "enc:v1:"

// 指令动作常量（与 NodeApiCommand 一致）。
const (
	ActionAddUser      = "adu"
	ActionRemoveUser   = "rmu"
	ActionUpgradeAgent = "upgrade"
	ActionRealityScan  = "reality_scan"
	ActionGeodataSync  = "geodata_sync"
	// ActionOutboundTest 是「出站连通性延时测试」（面板侧路由规则表的「延时」列）。
	//
	// 协议（面板 → agent）：
	//
	//	action  = "outbound_test"
	//	payload = {"targets":[{"tag":"hk-1","server":"1.2.3.4","port":443}, ...]}
	//
	// agent 逐个对 server:port 做 TCP 握手，回执 success 时 result 是 JSON 数组：
	//
	//	[{"tag":"hk-1","ok":true,"latency_ms":12,"error":""}, ...]
	//
	// 内置 direct/blocked、UDP 出站（wireguard/warp）由面板侧过滤，
	// 不会出现在 payload 里。agent 侧实现不在本仓（本任务只定义协议）。
	ActionOutboundTest = "test_outbound"

	// 以下是端口跳跃（HY2 udpHop，issue #94 R1–R3）的四个窄接口 action。
	//
	// 每个 action 的载荷都是白名单字段（面板侧拼好，agent 侧再校验一遍），
	// 面板不提供「下发任意 shell」的通道。
	//
	//	port_probe          {"pool":"20000-50000","count":200,"exclude":[443]}  → 只读
	//	firewall_hop_apply  {"inbound_id":7,"main_port":56123,"ports":"20000-20199","proto":"udp"}
	//	firewall_hop_remove {"inbound_id":7}
	//	firewall_hop_status {}                                                 → 只读
	//
	// 要求 agent ≥ 1.0.7（面板侧在入队前就拦掉老版本，见 admin.node_hop）。
	ActionPortProbe         = "port_probe"
	ActionFirewallHopApply  = "firewall_hop_apply"
	ActionFirewallHopRemove = "firewall_hop_remove"
	ActionFirewallHopStatus = "firewall_hop_status"

	// ActionSysctlApply 是系统调优（sysctl / BBR，issue #94 R4）。
	//
	//	payload = {"profile":"bbr"}                                  （预置：bbr / conntrack）
	//	payload = {"keys":{"net.ipv4.tcp_congestion_control":"bbr"}} （显式键值，白名单）
	//
	// 回执是 agent 读 /proc/sys 得到的实际值：{"applied":{...},"modules":[...],"path":"..."}。
	// 只写 /etc/sysctl.d/99-controlhub-tuning.conf，key 必须白名单（agent 侧复核）。
	// 与端口跳跃同一批加入 agent，版本门槛相同（见 admin.node_sysctl）。
	ActionSysctlApply = "sysctl_apply"

	// ── 裸内核（driver_type=xray）对账与证书签发（agent 1.1.x 起）──
	//
	// 三个 action 都由面板按**白名单字段**拼载荷，agent 侧再校验一遍：
	//
	//	client_list  {}                                          → 只读
	//	  result: {"inbounds":[{"inbound_id":7,"tag":"vless-443","port":443,"protocol":"vless",
	//	           "clients":[{"email":"ch_user_12","enable":true,"totalGB":107374182400,"expiryTime":0}]}]}
	//	cert_status  {"domain":"node.example.com"}                → 只读
	//	  result: {"exists":true,"not_after":"2027-01-01T00:00:00Z","remaining_days":41}
	//	cert_issue   {"domain":"node.example.com","method":"http-01","email":"ops@example.com"}
	//	  result: {"ok":true,"not_after":"2027-01-01T00:00:00Z","cert_path":"/root/cert/x.crt",
	//	           "key_path":"/root/cert/x.key"}
	//
	// client_list 是裸内核对账的唯一读法（xray 内核没有 3x-ui 那套 /inbounds/list）：
	// 面板拿回执与「面板意图」逐条比对，不一致就 bump config_version 让 agent 重拉配置。
	ActionClientList = "client_list"
	ActionCertStatus = "cert_status"
	ActionCertIssue  = "cert_issue"

	// 以上与 app/Models/NodeApiCommand.php 的常量逐字一致；本模块只用
	// ActionRealityScan / ActionOutboundTest / 端口跳跃四件套（决定回执截断上限），
	// 其余导出供后续 P9（WS 通道）复用。
)

const (
	// maxCommandsPerClaim 是单次认领上限（PHP claimPending 默认 5）。
	maxCommandsPerClaim = 5

	// commandRetainDays 是终态回执保留天数（config/xray.php command_retain_days）。
	commandRetainDays = 30

	// staleClaimAfter 是「认领后多久没回执就允许重新投递」的阈值。
	//
	// 为什么必须有：ClaimPending 先把指令改成 acknowledged 再推送，如果推送那一步
	// 失败（WS 连接恰好断开、写 socket 出错），指令就永久停在 acknowledged ——
	// 既不会被再次 ClaimPending（只捞 pending），也不会被 pruneExpired 删掉
	// （只删 success/failed），成为谁都不管的孤儿。表现出来就是：
	//   - 该节点永远命中「已有升级指令在途」，升级再也不下发；
	//   - 节点页永远显示「指令执行中」；
	//   - 只能人工改库才能恢复。
	// 实测线上就发生过：一条 upgrade 指令停在 acknowledged 一个多小时，
	// 期间手动重跑 --upgrade-agents 一直被「在途」挡住。
	//
	// 阈值取 5 分钟：正常指令（含下载 9MB agent 二进制）都在秒级到几十秒内回执，
	// 5 分钟足够覆盖慢网络；又不会长到让用户等太久。
	staleClaimAfter = 5 * time.Minute

	// outputLimitDefault / outputLimitRealityScan 是回执落库截断长度（按 action 放宽）。
	outputLimitDefault     = 2000
	outputLimitRealityScan = 30000
	// outputLimitOutboundTest 是出站延时回执的截断长度：回执是每条出站一个对象的
	// JSON 数组（约 60 字节/条），默认 2000 只够 ~30 条，批量测试会截断成非法 JSON。
	outputLimitOutboundTest = 30000
	// outputLimitHop 是端口跳跃回执的截断长度：port_probe 会带 busy_udp/busy_tcp
	// （各至多 512 个端口）与至多 64 段 free_ranges，firewall_hop_status 会列出全部
	// HY2HOP-* 链及其规则 —— 都远超 2000，截断后就是非法 JSON。
	outputLimitHop = 30000
	// outputLimitSysctl 是 sysctl_apply 回执的截断长度：applied 至多 16 个 key 的原值
	// （tcp_rmem 这类三连值是长字符串），再加上 modules；默认 2000 在极端情况下会截断，
	// 截断后前端拿不到「实际生效值」。
	outputLimitSysctl = 4000
	// outputLimitClientList 是 client_list 回执的截断长度：一条回执要装下**该节点全部
	// 入站的全部 client**（每个 client 约 60 字节，几百人就是几十 KB）。
	// 默认 2000 会把回执截断成非法 JSON，对账侧只能一直判「回执解析失败」。
	//
	// 真正的上限不在这层：ack 上报校验是 output ≤ 40000 字符（payload.go ackOutputMaxLen），
	// 超了整条 ack 会被拒；agent 侧据此在 39000 处自行截断并标 truncated（面板按 UNKNOWN 处理）。
	// 所以落库截断取同一个 40000：比它更短会把「能过校验的合法回执」截成非法 JSON，
	// 再长也不会出现（校验先拦下）。
	outputLimitClientList = 40000
	// outputLimitCertIssue 是 cert_issue 回执的落库截断长度：PEM 证书链 + 私钥交给证书库，
	// 三段证书链加私钥通常 4–8 KB，默认 2000 会把 PEM 拦腰截断（前端拿到的证书直接不可用）。
	//
	// 上限取 30000 而不是 65536：result 列是 MySQL TEXT（最多 65535 字节），
	// 加密后按 base64 膨胀约 4/3，65536 字节的明文会超过列上限。证书+私钥实际远小于 30KB。
	outputLimitCertIssue = 30000
)

// Command 是下发给 agent 的一条指令。
type Command struct {
	ID      int64
	Action  string
	Payload json.RawMessage
}

// ReclaimStale 把「认领了但长时间没回执」的指令退回 pending，让它们能被重新投递。
//
// 只处理 acknowledged 且 acknowledged_at 早于 staleClaimAfter 的行。退回时把
// acknowledged_at 清空 —— 下一次 ClaimPending 会重新写时间，避免「刚退回又被判超时」
// 的死循环。
//
// 安全性：退回 pending 意味着同一指令可能被执行两次。这在本系统的指令语义下是
// 可接受的（都是幂等操作：adu/rmu 是声明式、upgrade 有 sha256 幂等判断、
// 证书/端口探测都是只读），且远好于「永久卡死、只能人工改库」。
//
// 返回退回的条数（供日志观察）。
func (r *Repo) ReclaimStale(ctx context.Context, nodeID int64) (int64, error) {
	cutoff := dbDateTime(r.now().Add(-staleClaimAfter))
	res, err := r.DB.ExecContext(ctx,
		"UPDATE node_api_commands SET status = 'pending', acknowledged_at = NULL, updated_at = ? "+
			"WHERE node_id = ? AND status = 'acknowledged' AND (acknowledged_at IS NULL OR acknowledged_at < ?)",
		dbDateTime(r.now()), nodeID, cutoff)
	if err != nil {
		return 0, fmt.Errorf("回收超时未回执指令失败: %w", err)
	}
	return res.RowsAffected()
}

// ClaimPending 复刻 NodeApiCommandService::claimPending()：
// 先按 (node_id, status='pending') 取前 N 条，再逐条原子 UPDATE 认领。
//
// 为什么不是一条 UPDATE ... LIMIT：需要把 payload 一起返回，且必须逐条确认
// 「确实是我抢到的」（并发通道可能先一步），所以沿用 PHP 的两步式。
func (r *Repo) ClaimPending(ctx context.Context, nodeID int64, limit int) ([]Command, error) {
	if limit <= 0 {
		limit = maxCommandsPerClaim
	}
	rows, err := r.DB.QueryContext(ctx,
		"SELECT id, action, payload FROM node_api_commands "+
			"WHERE node_id = ? AND status = 'pending' ORDER BY id LIMIT ?", nodeID, limit)
	if err != nil {
		return nil, fmt.Errorf("查询 pending 指令失败: %w", err)
	}

	type candidate struct {
		id      int64
		action  string
		payload sql.NullString
	}
	var cands []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.action, &c.payload); err != nil {
			rows.Close()
			return nil, fmt.Errorf("读取 pending 指令失败: %w", err)
		}
		cands = append(cands, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取 pending 指令失败: %w", err)
	}

	out := make([]Command, 0, len(cands))
	for _, c := range cands {
		claimed, err := r.acknowledge(ctx, c.id)
		if err != nil {
			return nil, err
		}
		if !claimed {
			continue // 并发下被另一条通道抢走
		}
		cmd := Command{ID: c.id, Action: c.action}
		if c.payload.Valid && c.payload.String != "" {
			cmd.Payload = json.RawMessage(c.payload.String)
		}
		out = append(out, cmd)
	}
	return out, nil
}

// acknowledge 复刻 NodeApiCommand::acknowledge()：pending → acknowledged。
func (r *Repo) acknowledge(ctx context.Context, id int64) (bool, error) {
	res, err := r.DB.ExecContext(ctx,
		"UPDATE node_api_commands SET status = 'acknowledged', acknowledged_at = ?, updated_at = ? "+
			"WHERE id = ? AND status = 'pending'",
		dbDateTime(r.now()), dbDateTime(r.now()), id)
	if err != nil {
		return false, fmt.Errorf("认领指令 #%d 失败: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("认领指令 #%d 失败: %w", id, err)
	}
	return n > 0, nil
}

// ApplyAcks 复刻 NodeApiCommandService::applyAck()：
// 逐条按 (id, node_id) 定位 → 写终态 + 截断后的输出 → 计数。
//
// 越权保护：回执只能改自己节点的指令（where node_id = ?）。
func (r *Repo) ApplyAcks(ctx context.Context, nodeID int64, results []AckResult) (int, error) {
	updated := 0
	for _, row := range results {
		ok, err := r.applyAck(ctx, nodeID, row)
		if err != nil {
			return updated, err
		}
		if ok {
			updated++
		}
	}
	// 顺带清理过期终态（懒删除，失败只影响清理本身）。
	_ = r.pruneExpired(ctx)
	return updated, nil
}

func (r *Repo) applyAck(ctx context.Context, nodeID int64, row AckResult) (bool, error) {
	var (
		action  string
		current sql.NullString
	)
	err := r.DB.QueryRowContext(ctx,
		"SELECT action, status FROM node_api_commands WHERE id = ? AND node_id = ?",
		row.ID, nodeID).Scan(&action, &current)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("查询指令 #%d 失败: %w", row.ID, err)
	}

	limit := outputLimitFor(action)
	// PHP：isset($row['output']) ? mb_substr(...) : null；空串会写成 ""（不是 null）。
	var result any
	if row.Output != "" || row.OutputSet {
		text, err := r.sealResult(action, runeTruncate(row.Output, limit))
		if err != nil {
			return false, fmt.Errorf("加密指令 #%d 回执失败: %w", row.ID, err)
		}
		result = text
	}

	status := StatusFailed
	if row.Success {
		status = StatusSuccess
	}
	_, err = r.DB.ExecContext(ctx,
		"UPDATE node_api_commands SET status = ?, result = ?, executed_at = ?, updated_at = ? WHERE id = ? AND node_id = ?",
		status, result, dbDateTime(r.now()), dbDateTime(r.now()), row.ID, nodeID)
	if err != nil {
		return false, fmt.Errorf("写入指令 #%d 回执失败: %w", row.ID, err)
	}
	// cert_issue 的 payload 里有 Cloudflare Token（DNS-01 必需，节点认领时要读），
	// 但一旦进了终态就不再需要保留：清掉 payload，缩短凭据在库里的停留时间。
	if action == ActionCertIssue {
		_, _ = r.DB.ExecContext(ctx,
			"UPDATE node_api_commands SET payload = NULL WHERE id = ? AND node_id = ?", row.ID, nodeID)
	}
	return true, nil
}

// sealResult 加密需要保护的指令回执。
//
// 目前只有 cert_issue：回执里的 key_pem 是节点证书私钥。明文存 30 天，任何能只读
// node_api_commands 的人都拿到了节点私钥。未注入 ResultKey 时保持明文（测试/旧调用）。
func (r *Repo) sealResult(action, text string) (string, error) {
	if action != ActionCertIssue || len(r.ResultKey) == 0 {
		return text, nil
	}
	enc, err := crypto.EncryptString(text, r.ResultKey)
	if err != nil {
		return "", err
	}
	return EncryptedResultPrefix + enc, nil
}

// outputLimitFor 返回某 action 回执的落库截断长度。
//
// 默认 2000 字符是给 xray 命令输出用的；reality_scan 与 outbound_test 的回执是
// JSON（逐目标一个对象），批量时会远超默认上限，必须单独放宽，否则落库即截断成
// 非法 JSON，面板侧只能报「回执解析失败」。
func outputLimitFor(action string) int {
	switch action {
	case ActionRealityScan:
		return outputLimitRealityScan
	case ActionOutboundTest:
		return outputLimitOutboundTest
	case ActionPortProbe, ActionFirewallHopApply, ActionFirewallHopRemove, ActionFirewallHopStatus:
		return outputLimitHop
	case ActionSysctlApply:
		return outputLimitSysctl
	case ActionClientList:
		return outputLimitClientList
	case ActionCertIssue:
		return outputLimitCertIssue
	}
	return outputLimitDefault
}

// pruneExpired 复刻 pruneExpired()：只删 success/failed 且「上次写入超过保留期」的行。
func (r *Repo) pruneExpired(ctx context.Context) error {
	cutoff := dbDateTime(r.now().AddDate(0, 0, -commandRetainDays))
	_, err := r.DB.ExecContext(ctx,
		"DELETE FROM node_api_commands WHERE status IN ('success','failed') AND updated_at < ? LIMIT 5000", cutoff)
	return err
}

// InFlightCount 是某节点未终态的指令数（0 = agent 可安全全量兜底同步）。
//
// 与 ReclaimStale 同一口径：超过 staleClaimAfter 还没回执的 acknowledged 不算在途。
// 否则一条孤儿指令会让该节点永远「有在途」—— 全量兜底同步被永久挡住。
func (r *Repo) InFlightCount(ctx context.Context, nodeID int64) (int, error) {
	var n int
	err := r.DB.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM node_api_commands WHERE node_id = ? AND "+
			"(status = 'pending' OR (status = 'acknowledged' AND acknowledged_at >= ?))",
		nodeID, dbDateTime(r.now().Add(-staleClaimAfter))).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("统计在途指令失败: %w", err)
	}
	return n, nil
}

// commandWaitEnqueued 在长轮询里用于等待新指令的轮询间隔（PHP sleep(2)）。
const commandPollInterval = 2 * time.Second
