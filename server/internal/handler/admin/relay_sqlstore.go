package admin

// relaySQLStore 是中转域 RelayStore 的 database/sql 实现。
//
// 与 regionSQLStore 同一个思路：统计尽量在 SQL 里做，列表不把明细表整表拉回来。
// 但中转的量级和地区不同 —— 一个面板通常几条线路、几十条规则，直接 JOIN 更清楚，
// 所以这里用 LEFT JOIN 聚合而不是相关子查询。

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// NewRelaySQLStore 用已有连接池构造中转域 Store。
func NewRelaySQLStore(db *sql.DB) RelayStore {
	return &relaySQLStore{db: db}
}

type relaySQLStore struct {
	db *sql.DB
}

const relayTunnelColumns = `id, name, protocol, engine, ip_preference,
	probe_target_host, probe_target_port, traffic_ratio, in_flow, out_flow,
	status, sort, created_at, updated_at`

const relayForwardColumns = `id, tunnel_id, name, remote_addr, strategy,
	in_flow, out_flow, speed_id, ip_speed_id, max_conn, ip_max_conn,
	proxy_protocol, proxy_protocol_receive, proxy_protocol_send,
	status, created_at, updated_at`

func scanRelayTunnel(sc interface{ Scan(...any) error }) (*RelayTunnel, error) {
	var t RelayTunnel
	err := sc.Scan(&t.ID, &t.Name, &t.Protocol, &t.Engine, &t.IPPreference,
		&t.ProbeTargetHost, &t.ProbeTargetPort, &t.TrafficRatio, &t.InFlow, &t.OutFlow,
		&t.Status, &t.Sort, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func scanRelayForward(sc interface{ Scan(...any) error }) (*RelayForward, error) {
	var f RelayForward
	var speedID, ipSpeedID sql.NullInt64
	err := sc.Scan(&f.ID, &f.TunnelID, &f.Name, &f.RemoteAddr, &f.Strategy,
		&f.InFlow, &f.OutFlow, &speedID, &ipSpeedID, &f.MaxConn, &f.IPMaxConn,
		&f.ProxyProtocol, &f.ProxyProtocolReceive, &f.ProxyProtocolSend,
		&f.Status, &f.CreatedAt, &f.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if speedID.Valid {
		v := uint64(speedID.Int64)
		f.SpeedID = &v
	}
	if ipSpeedID.Valid {
		v := uint64(ipSpeedID.Int64)
		f.IPSpeedID = &v
	}
	return &f, nil
}

// RelayTunnelList 返回全部线路 + 规则数 + 入口节点 id（sort 升序，同 sort 按 id）。
//
// 入口节点是「这条线路下所有规则的所有入口端口」去重后的节点集合 —— 一条线路
// 可以在多台机器上开入口，这是它和「单机转发」的本质区别。
func (s *relaySQLStore) RelayTunnelList(ctx context.Context) ([]RelayTunnelView, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+relayTunnelColumns+`
		FROM relay_tunnels
		ORDER BY sort ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("查询中转线路失败: %w", err)
	}
	defer rows.Close()

	var out []RelayTunnelView
	ids := make([]uint64, 0, 16)
	for rows.Next() {
		t, err := scanRelayTunnel(rows)
		if err != nil {
			return nil, fmt.Errorf("扫描中转线路失败: %w", err)
		}
		out = append(out, RelayTunnelView{RelayTunnel: *t})
		ids = append(ids, t.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}

	// 一次查出所有线路的规则数与入口节点，再在 Go 里归组（避免 N+1）。
	counts, nodes, err := s.tunnelAggregates(ctx, ids)
	if err != nil {
		return nil, err
	}
	names, err := s.nodeNames(ctx, nodes)
	if err != nil {
		return nil, err
	}
	for i := range out {
		id := out[i].ID
		out[i].ForwardCount = counts[id]
		entry := nodes[id]
		out[i].EntryNodes = entry
		for _, nid := range entry {
			if n, ok := names[nid]; ok {
				out[i].EntryNames = append(out[i].EntryNames, n)
			}
		}
	}
	return out, nil
}

// tunnelAggregates 返回 tunnelID → 规则数、tunnelID → 去重入口节点 id。
func (s *relaySQLStore) tunnelAggregates(ctx context.Context, tunnelIDs []uint64) (map[uint64]int, map[uint64][]uint64, error) {
	counts := map[uint64]int{}
	entry := map[uint64][]uint64{}
	if len(tunnelIDs) == 0 {
		return counts, entry, nil
	}
	args := make([]any, len(tunnelIDs))
	for i, id := range tunnelIDs {
		args[i] = id
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(tunnelIDs)), ",")

	// 规则数
	rows, err := s.db.QueryContext(ctx, `
		SELECT tunnel_id, COUNT(*) FROM relay_forwards
		WHERE tunnel_id IN (`+ph+`) GROUP BY tunnel_id`, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("统计线路规则数失败: %w", err)
	}
	for rows.Next() {
		var tid uint64
		var n int
		if err := rows.Scan(&tid, &n); err != nil {
			rows.Close()
			return nil, nil, err
		}
		counts[tid] = n
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, err
	}
	rows.Close()

	// 入口节点（去重，保持稳定顺序）
	rows, err = s.db.QueryContext(ctx, `
		SELECT DISTINCT f.tunnel_id, p.node_id
		FROM relay_forwards f
		JOIN relay_forward_ports p ON p.forward_id = f.id
		WHERE f.tunnel_id IN (`+ph+`)
		ORDER BY f.tunnel_id, p.node_id`, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("统计线路入口节点失败: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var tid, nid uint64
		if err := rows.Scan(&tid, &nid); err != nil {
			return nil, nil, err
		}
		entry[tid] = append(entry[tid], nid)
	}
	return counts, entry, rows.Err()
}

// nodeNames 返回节点 id → 名称（节点表叫 nodes，字段 name）。
func (s *relaySQLStore) nodeNames(ctx context.Context, perTunnel map[uint64][]uint64) (map[uint64]string, error) {
	seen := map[uint64]struct{}{}
	var ids []any
	for _, list := range perTunnel {
		for _, id := range list {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	names := map[uint64]string{}
	if len(ids) == 0 {
		return names, nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	rows, err := s.db.QueryContext(ctx, `SELECT id, name FROM nodes WHERE id IN (`+ph+`)`, ids...)
	if err != nil {
		return nil, fmt.Errorf("查询入口节点名称失败: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id uint64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		names[id] = name
	}
	return names, rows.Err()
}

func (s *relaySQLStore) RelayTunnelByID(ctx context.Context, id uint64) (*RelayTunnel, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+relayTunnelColumns+` FROM relay_tunnels WHERE id = ?`, id)
	return scanRelayTunnel(row)
}

func (s *relaySQLStore) RelayTunnelNameTaken(ctx context.Context, name string, excludeID uint64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM relay_tunnels WHERE name = ? AND id <> ?`,
		strings.TrimSpace(name), excludeID).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *relaySQLStore) RelayTunnelCreate(ctx context.Context, in RelayTunnelInput) (*RelayTunnel, error) {
	now := time.Now()
	name := strOr(in.Name, "")
	protocol := strOr(in.Protocol, "tls")
	engine := strOr(in.Engine, "")
	ipPref := strOr(in.IPPreference, "")
	probeHost := strOr(in.ProbeTargetHost, "")
	probePort := intOr(in.ProbeTargetPort, 0)
	ratio := floatOr(in.TrafficRatio, 1)
	status := intOr(in.Status, 1)
	sort := intOr(in.Sort, 0)

	res, err := s.db.ExecContext(ctx, `
		INSERT INTO relay_tunnels
			(name, protocol, engine, ip_preference, probe_target_host, probe_target_port,
			 traffic_ratio, status, sort, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		name, protocol, engine, ipPref, probeHost, probePort, ratio, status, sort, now, now)
	if err != nil {
		return nil, fmt.Errorf("新建中转线路失败: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return s.RelayTunnelByID(ctx, uint64(id))
}

// RelayTunnelUpdate 只改传入的非 nil 字段。
func (s *relaySQLStore) RelayTunnelUpdate(ctx context.Context, id uint64, in RelayTunnelInput) (*RelayTunnel, error) {
	sets := []string{}
	args := []any{}
	add := func(col string, val any) {
		sets = append(sets, col+" = ?")
		args = append(args, val)
	}
	if in.Name != nil {
		add("name", strings.TrimSpace(*in.Name))
	}
	if in.Protocol != nil {
		add("protocol", *in.Protocol)
	}
	if in.Engine != nil {
		add("engine", *in.Engine)
	}
	if in.IPPreference != nil {
		add("ip_preference", *in.IPPreference)
	}
	if in.ProbeTargetHost != nil {
		add("probe_target_host", *in.ProbeTargetHost)
	}
	if in.ProbeTargetPort != nil {
		add("probe_target_port", *in.ProbeTargetPort)
	}
	if in.TrafficRatio != nil {
		add("traffic_ratio", *in.TrafficRatio)
	}
	if in.Status != nil {
		add("status", *in.Status)
	}
	if in.Sort != nil {
		add("sort", *in.Sort)
	}
	if len(sets) == 0 {
		return s.RelayTunnelByID(ctx, id)
	}
	add("updated_at", time.Now())
	args = append(args, id)
	res, err := s.db.ExecContext(ctx,
		`UPDATE relay_tunnels SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("更新中转线路失败: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, sql.ErrNoRows
	}
	return s.RelayTunnelByID(ctx, id)
}

// RelayTunnelDelete 连带删掉它下面的规则与入口端口（事务里做）。
func (s *relaySQLStore) RelayTunnelDelete(ctx context.Context, id uint64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `DELETE FROM relay_tunnels WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("删除中转线路失败: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE p FROM relay_forward_ports p
		JOIN relay_forwards f ON f.id = p.forward_id
		WHERE f.tunnel_id = ?`, id); err != nil {
		return fmt.Errorf("删除线路的入口端口失败: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM relay_forwards WHERE tunnel_id = ?`, id); err != nil {
		return fmt.Errorf("删除线路的转发规则失败: %w", err)
	}
	return tx.Commit()
}

// RelayForwardList 返回某条线路下的规则（tunnelID=0 表示全部），带入口端口。
func (s *relaySQLStore) RelayForwardList(ctx context.Context, tunnelID uint64) ([]RelayForwardView, error) {
	q := `SELECT ` + relayForwardColumns + ` FROM relay_forwards`
	args := []any{}
	if tunnelID > 0 {
		q += ` WHERE tunnel_id = ?`
		args = append(args, tunnelID)
	}
	q += ` ORDER BY id ASC`

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("查询转发规则失败: %w", err)
	}
	defer rows.Close()

	var out []RelayForwardView
	var ids []uint64
	for rows.Next() {
		f, err := scanRelayForward(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, RelayForwardView{RelayForward: *f})
		ids = append(ids, f.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}

	ports, err := s.portsFor(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Ports = ports[out[i].ID]
		for _, p := range out[i].Ports {
			out[i].NodeNames = append(out[i].NodeNames, p.InIP)
		}
	}
	return out, nil
}

// portsFor 返回 forwardID → 入口端口列表。
func (s *relaySQLStore) portsFor(ctx context.Context, forwardIDs []uint64) (map[uint64][]RelayForwardPort, error) {
	out := map[uint64][]RelayForwardPort{}
	if len(forwardIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(forwardIDs))
	for i, id := range forwardIDs {
		args[i] = id
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(forwardIDs)), ",")
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, forward_id, node_id, port, in_ip
		FROM relay_forward_ports WHERE forward_id IN (`+ph+`)
		ORDER BY forward_id, id`, args...)
	if err != nil {
		return nil, fmt.Errorf("查询入口端口失败: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var p RelayForwardPort
		if err := rows.Scan(&p.ID, &p.ForwardID, &p.NodeID, &p.Port, &p.InIP); err != nil {
			return nil, err
		}
		out[p.ForwardID] = append(out[p.ForwardID], p)
	}
	return out, rows.Err()
}

func (s *relaySQLStore) RelayForwardByID(ctx context.Context, id uint64) (*RelayForwardView, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+relayForwardColumns+` FROM relay_forwards WHERE id = ?`, id)
	f, err := scanRelayForward(row)
	if err != nil {
		return nil, err
	}
	ports, err := s.portsFor(ctx, []uint64{id})
	if err != nil {
		return nil, err
	}
	view := &RelayForwardView{RelayForward: *f, Ports: ports[id]}
	var tunnelName string
	if err := s.db.QueryRowContext(ctx,
		`SELECT name FROM relay_tunnels WHERE id = ?`, f.TunnelID).Scan(&tunnelName); err == nil {
		view.TunnelName = tunnelName
	}
	return view, nil
}

func (s *relaySQLStore) RelayForwardCreate(ctx context.Context, in RelayForwardInput) (*RelayForward, error) {
	now := time.Now()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO relay_forwards
			(tunnel_id, name, remote_addr, strategy, speed_id, ip_speed_id,
			 max_conn, ip_max_conn, proxy_protocol, proxy_protocol_receive,
			 proxy_protocol_send, status, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		uintOr(in.TunnelID, 0), strOr(in.Name, ""), strOr(in.RemoteAddr, ""),
		strOr(in.Strategy, "fifo"), nullUint(in.SpeedID), nullUint(in.IPSpeedID),
		intOr(in.MaxConn, 0), intOr(in.IPMaxConn, 0),
		intOr(in.ProxyProtocol, 0), intOr(in.ProxyProtocolReceive, 0),
		intOr(in.ProxyProtocolSend, 0), intOr(in.Status, 1), now, now)
	if err != nil {
		return nil, fmt.Errorf("新建转发规则失败: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	if len(in.Ports) > 0 {
		if err := s.RelayForwardSetPorts(ctx, uint64(id), toRelayPorts(in.Ports)); err != nil {
			return nil, err
		}
	}
	return s.forwardRow(ctx, uint64(id))
}

func (s *relaySQLStore) forwardRow(ctx context.Context, id uint64) (*RelayForward, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+relayForwardColumns+` FROM relay_forwards WHERE id = ?`, id)
	return scanRelayForward(row)
}

// RelayForwardUpdate 只改传入的非 nil 字段；带 Ports 时整体替换入口端口。
func (s *relaySQLStore) RelayForwardUpdate(ctx context.Context, id uint64, in RelayForwardInput) (*RelayForward, error) {
	sets := []string{}
	args := []any{}
	add := func(col string, val any) {
		sets = append(sets, col+" = ?")
		args = append(args, val)
	}
	if in.TunnelID != nil {
		add("tunnel_id", *in.TunnelID)
	}
	if in.Name != nil {
		add("name", strings.TrimSpace(*in.Name))
	}
	if in.RemoteAddr != nil {
		add("remote_addr", strings.TrimSpace(*in.RemoteAddr))
	}
	if in.Strategy != nil {
		add("strategy", *in.Strategy)
	}
	if in.SpeedID != nil {
		add("speed_id", *in.SpeedID)
	}
	if in.IPSpeedID != nil {
		add("ip_speed_id", *in.IPSpeedID)
	}
	if in.MaxConn != nil {
		add("max_conn", *in.MaxConn)
	}
	if in.IPMaxConn != nil {
		add("ip_max_conn", *in.IPMaxConn)
	}
	if in.ProxyProtocol != nil {
		add("proxy_protocol", *in.ProxyProtocol)
	}
	if in.ProxyProtocolReceive != nil {
		add("proxy_protocol_receive", *in.ProxyProtocolReceive)
	}
	if in.ProxyProtocolSend != nil {
		add("proxy_protocol_send", *in.ProxyProtocolSend)
	}
	if in.Status != nil {
		add("status", *in.Status)
	}
	if len(sets) > 0 {
		add("updated_at", time.Now())
		args = append(args, id)
		res, err := s.db.ExecContext(ctx,
			`UPDATE relay_forwards SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
		if err != nil {
			return nil, fmt.Errorf("更新转发规则失败: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, sql.ErrNoRows
		}
	}
	if in.Ports != nil {
		if err := s.RelayForwardSetPorts(ctx, id, toRelayPorts(in.Ports)); err != nil {
			return nil, err
		}
	}
	return s.forwardRow(ctx, id)
}

// RelayForwardSetPorts 整体替换入口端口：先删后插，放在一个事务里。
//
// 为什么整体替换而不是差量算：入口端口永远跟着「规则 + 节点 + 端口」三件事走，
// 前端提交的就是完整列表，差量反而要多一轮比对、还容易在并发下算错。
func (s *relaySQLStore) RelayForwardSetPorts(ctx context.Context, forwardID uint64, ports []RelayForwardPort) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM relay_forward_ports WHERE forward_id = ?`, forwardID); err != nil {
		return fmt.Errorf("清空入口端口失败: %w", err)
	}
	for _, p := range ports {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO relay_forward_ports (forward_id, node_id, port, in_ip)
			VALUES (?,?,?,?)`, forwardID, p.NodeID, p.Port, p.InIP); err != nil {
			return fmt.Errorf("写入入口端口失败: %w", err)
		}
	}
	return tx.Commit()
}

func (s *relaySQLStore) RelayForwardDelete(ctx context.Context, id uint64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `DELETE FROM relay_forwards WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("删除转发规则失败: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM relay_forward_ports WHERE forward_id = ?`, id); err != nil {
		return fmt.Errorf("删除入口端口失败: %w", err)
	}
	return tx.Commit()
}

// ── 小工具 ────────────────────────────────────────────────────────

func strOr(p *string, def string) string {
	if p == nil {
		return def
	}
	return strings.TrimSpace(*p)
}

func intOr(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

func uintOr(p *uint64, def uint64) uint64 {
	if p == nil {
		return def
	}
	return *p
}

func floatOr(p *float64, def float64) float64 {
	if p == nil {
		return def
	}
	return *p
}

// nullUint 把 *uint64 转成可空 SQL 参数（nil = NULL，不是 0）。
func nullUint(p *uint64) any {
	if p == nil {
		return nil
	}
	return *p
}

func toRelayPorts(in []RelayForwardPortIn) []RelayForwardPort {
	out := make([]RelayForwardPort, 0, len(in))
	for _, p := range in {
		out = append(out, RelayForwardPort{
			NodeID: p.NodeID,
			Port:   p.Port,
			InIP:   strings.TrimSpace(p.InIP),
		})
	}
	return out
}
