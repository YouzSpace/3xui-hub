package admin

// std03-split: 由 node_sqlstore.go 按职责拆出（纯结构移动，未改 SQL / 签名 / 错误信息）。
// 职责：用户口径查询 + Xray 入站 / 证书。

import (
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"strings"
	"time"

	"controlhub-server/internal/clientmatrix"
	"controlhub-server/internal/crypto"
	"controlhub-server/internal/groupdispatch"
)

// ---- 用户口径 ----

// EligibleProtocolCounts 复刻 XrayConfigService::eligibleUsers() 的协议分布
// （present 里的 client_count：有套餐 + 启用 + 未被关闭流量）。
//
// nodeID > 0 时按节点统计，判据与 nodeapi.eligibleUsers / subscription / api / 对账完全一致
// （组级下发模型，见 internal/groupdispatch）：
//   - 裸机 / 显式 full → 全量；
//   - 默认组 → 只算 user_nodes 绑到本节点的用户 + 存量名单里的老用户；
//   - 严格组 → 只算套餐 plan_grants 勾了整组/整台/该入站的用户。
//   - 套餐有任意严格勾选 → 只算勾选内容（裸机/默认组不算）。
//
// nodeID <= 0 → 不过滤（全局面板口径）。
func (s *nodeSQLStore) EligibleProtocolCounts(ctx context.Context, nodeID int64) (map[string]int64, error) {
	// 有节点时一律拉 plan_grants 在 Go 侧逐用户判（JSON 勾选在 SQL 里筛不了），
	// 判定与下发/对账共用 groupdispatch.NodeVisible，避免同一套口径写第三份。
	where := "u.plan_id IS NOT NULL AND u.enabled = 1 AND u.traffic_disabled_at IS NULL "
	if nodeID > 0 {
		return s.countEligibleByNode(ctx, nodeID, where)
	}

	query := "SELECT u.protocol, COUNT(*) FROM users u LEFT JOIN plans p ON p.id = u.plan_id WHERE " +
		where + "GROUP BY u.protocol"
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var proto sql.NullString
		var n int64
		if err := rows.Scan(&proto, &n); err != nil {
			return nil, err
		}
		out[proto.String] = n
	}
	return out, rows.Err()
}

// countEligibleByNode 是「有节点」时的统计：逐用户按 groupdispatch.NodeVisible 判定后再按协议聚合。
//
// 与下发 / 对账共用同一套判定（不再在 SQL 里另写一份），所以节点页显示的 client_count
// 一定等于该节点真实注入的人数。
func (s *nodeSQLStore) countEligibleByNode(ctx context.Context, nodeID int64, where string) (map[string]int64, error) {
	var (
		regionID     sql.NullInt64
		dispatchMode sql.NullString
	)
	if err := s.db.QueryRowContext(ctx, "SELECT region_id, dispatch_mode FROM nodes WHERE id = ?", nodeID).
		Scan(&regionID, &dispatchMode); err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("节点 %d 不存在", nodeID)
		}
		return nil, err
	}

	var regionPtr *int64
	regionStrict := false
	if regionID.Valid {
		v := regionID.Int64
		regionPtr = &v
		isStrict, err := groupdispatch.RegionStrict(ctx, s.db, v)
		if err != nil {
			return nil, err
		}
		regionStrict = isStrict
	}
	nctx, err := groupdispatch.LoadNodeCtx(ctx, s.db, nodeID, regionPtr, regionStrict, dispatchMode.String == "full")
	if err != nil {
		return nil, err
	}

	useBindings := regionPtr != nil && !regionStrict && dispatchMode.String != "full"
	boundToNode := map[int64]bool{}
	legacyToNode := map[int64]bool{}
	if useBindings {
		if boundToNode, err = s.boundUserSet(ctx, "un.node_id = ?", nodeID); err != nil {
			return nil, err
		}
		if legacyToNode, err = groupdispatch.LegacyUserSet(ctx, s.db, nodeID); err != nil {
			return nil, err
		}
	}

	query := "SELECT u.id, u.protocol, COALESCE(p.plan_grants, '') FROM users u LEFT JOIN plans p ON p.id = u.plan_id WHERE " + where
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]int64{}
	for rows.Next() {
		var (
			uid    int64
			proto  sql.NullString
			grants sql.NullString
		)
		if err := rows.Scan(&uid, &proto, &grants); err != nil {
			return nil, err
		}
		scope, _ := groupdispatch.ParseGrants(grants.String)
		bt, bi := false, false
		if useBindings {
			bt, bi = boundToNode[uid], legacyToNode[uid]
		}
		if !scope.NodeVisible(nctx, bt, bi) {
			continue
		}
		out[proto.String]++
	}
	return out, rows.Err()
}

// boundUserSet 取「满足条件的 user_id 集合」（默认组组内跟随的绑定判定用）。
func (s *nodeSQLStore) boundUserSet(ctx context.Context, where string, args ...any) (map[int64]bool, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT DISTINCT un.user_id FROM user_nodes un WHERE "+where, args...)
	if err != nil {
		return nil, fmt.Errorf("查询绑定用户集合失败: %w", err)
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

// AllUserIDs 返回**套餐现在还能用**的用户 id（建号任务的候选集）。
//
// 「还能用」= 有套餐 + 未过期 + 总量未超 + 当月未超，与封禁扫描器 banReasonAt 同判据。
// 以前这里取全部用户：几万个过期/无套餐的人也被拆成 item 派下去，每个都要一次建号判断，
// 白白浪费队列吞吐（线上表现为「新接节点初始化要跑很久」）。
// 现在只取真正会建号的人；用户续费/重置流量后再跑初始化仍会被重新算进来。
func (s *nodeSQLStore) AllUserIDs(ctx context.Context) ([]uint64, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id FROM users WHERE plan_id IS NOT NULL AND enabled = 1 "+
			"AND (expired_at IS NULL OR expired_at > NOW()) "+
			"AND (monthly_traffic_limit = 0 OR monthly_traffic_used < monthly_traffic_limit) "+
			"AND (traffic_limit = 0 OR traffic_used < traffic_limit) "+
			"ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []uint64{}
	for rows.Next() {
		var id uint64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *nodeSQLStore) UserIDsWithPlanByProtocols(ctx context.Context, protocols []string) ([]uint64, error) {
	// 有套餐的人全都要同步到新入站：用户全协议通用，不再按 protocol 过滤
	// （按协议过滤会让「新加的 hy2 入站」只同步 vless 用户，其余人永远缺挂载）。
	rows, err := s.db.QueryContext(ctx,
		"SELECT id FROM users WHERE plan_id IS NOT NULL ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []uint64{}
	for rows.Next() {
		var id uint64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ---- xray 入站 ----

const xrayInboundColumns = `id, node_id, region_id, client_targets, tag, remark, protocol, port, listen, client_host, client_port, settings, stream_settings,
	sniffing, reality_private_key, salamander_password, enabled, sort, created_at, updated_at`

func (s *nodeSQLStore) scanXrayInbound(row interface{ Scan(...any) error }) (*XrayInboundRecord, error) {
	return s.scanXrayInboundExtra(row)
}

// scanXrayInboundExtra 在 scanXrayInbound 的列之后继续扫 extra 目标（跨节点分页要一并取
// 节点名 / 在线状态 / 中转标记，见 AllXrayInboundsPage）。
func (s *nodeSQLStore) scanXrayInboundExtra(row interface{ Scan(...any) error }, extra ...any) (*XrayInboundRecord, error) {
	var ib XrayInboundRecord
	var remark, clientHost, settings, stream, sniffing, privateKey, salamander sql.NullString
	var clientTargets sql.NullString
	var clientPort sql.NullInt64
	var regionID sql.NullInt64
	var enabled int
	var createdAt, updatedAt sql.NullTime
	dest := []any{&ib.ID, &ib.NodeID, &regionID, &clientTargets, &ib.Tag, &remark, &ib.Protocol, &ib.Port, &ib.Listen,
		&clientHost, &clientPort, &settings, &stream, &sniffing, &privateKey, &salamander, &enabled, &ib.Sort, &createdAt, &updatedAt}
	dest = append(dest, extra...)
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	if regionID.Valid {
		v := uint64(regionID.Int64)
		ib.RegionID = &v
	}
	ib.ClientTargets = decodeClientTargets(clientTargets.String)
	ib.Remark = nullStrPtr(remark)
	ib.ClientHost = nullStrPtr(clientHost)
	if clientPort.Valid {
		v := clientPort.Int64
		ib.ClientPort = &v
	}
	ib.Settings = rawBytesOf(settings)
	ib.StreamSettings = rawBytesOf(stream)
	ib.Sniffing = rawBytesOf(sniffing)
	ib.RealityPrivateKey = s.decryptOrRaw(privateKey)
	ib.SalamanderPassword = s.decryptOrRaw(salamander)
	ib.Enabled = enabled != 0
	ib.CreatedAt = nullTimePtr(createdAt)
	ib.UpdatedAt = nullTimePtr(updatedAt)
	return &ib, nil
}

func (s *nodeSQLStore) XrayInboundsByNode(ctx context.Context, nodeID uint64) ([]XrayInboundRecord, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+xrayInboundColumns+
		" FROM xray_inbounds WHERE node_id = ? ORDER BY sort, id", nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []XrayInboundRecord{}
	for rows.Next() {
		ib, err := s.scanXrayInbound(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *ib)
	}
	return out, rows.Err()
}

// XrayInboundNodeIn 是跨节点列表查询要一并取的节点侧字段（入站行 + 所在节点状态）。
type XrayInboundNodeIn struct {
	Inbound *XrayInboundRecord
	// NodeName / NodeOnline 来自 nodes 表：列表要显示「服务器」列和按节点状态算运行态。
	NodeName   string
	NodeOnline bool
	// Relayed：存在任一启用的中转出站把 (本行 node, 本行入站) 当作落地目标。
	// 由同一条 SQL 里 EXISTS 现算，不让前端逐台拉出站再自己拼。
	Relayed bool
}

// XrayInboundPageFilter 是跨节点入站分页的筛选条件；零值 = 不过滤（与旧版行为一致）。
//
// status 口径必须与前端 components/admin/inbound/inboundDisplay.js 的 statusOf() 一致：
// 面板没有逐入站探活，运行态只看「入站 enabled」+「所在节点在线」两个输入。
type XrayInboundPageFilter struct {
	// Query 关键词：tag / remark / 端口 / 协议展示名 / 节点名，子串匹配、不区分大小写。
	Query string
	// Protocol 协议精确匹配（vless / vmess / ...）。
	Protocol string
	// Status 运行态：running / issue / disabled；其余取值忽略。
	Status string
	// RegionID 入站归属地区 id（优先于 RegionName）。
	RegionID *uint64
	// RegionName 入站归属地区名称（前端地区下拉的 value 就是名称）。
	RegionName string
}

// XrayInboundPageQuery 是跨节点入站分页的完整查询条件。
type XrayInboundPageQuery struct {
	// NodeIDs 为空表示所有 xray 节点，否则只取这几台。
	NodeIDs []uint64
	Filter  XrayInboundPageFilter
	Page    int64
	PerPage int64
}

// xrayInboundProtocolLabelSQL 把协议映射成前端的展示名（inboundDisplay.js 的 PROTOCOL_LABEL），
// 关键词搜索要能像前端一样用「HY2」「VLESS」这类展示名命中。
const xrayInboundProtocolLabelSQL = `CASE i.protocol
		WHEN 'vless' THEN 'VLESS'
		WHEN 'vmess' THEN 'VMess'
		WHEN 'trojan' THEN 'Trojan'
		WHEN 'shadowsocks' THEN 'SS'
		WHEN 'hysteria' THEN 'HY2'
		WHEN 'socks' THEN 'SOCKS'
		WHEN 'http' THEN 'HTTP'
		WHEN 'tunnel' THEN 'Tunnel'
		WHEN 'wireguard' THEN 'WG'
		ELSE i.protocol END`

// escapeLike 转义 LIKE 通配符（`!` 作转义符，避开 sql_mode=NO_BACKSLASH_ESCAPES 的坑）。
// 关键词仍然走 ? 占位，这里只处理通配符本身。
func escapeLike(s string) string {
	return strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(s)
}

// xrayInboundPageWhere 拼跨节点入站分页的 WHERE 与参数：COUNT 与取页共用同一份条件，
// 保证 total 与当页行永远一致。
func xrayInboundPageWhere(nodeIDs []uint64, f XrayInboundPageFilter) (string, []any) {
	var b strings.Builder
	b.WriteString(" WHERE n.driver_type = 'xray'")
	args := []any{}
	if len(nodeIDs) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(nodeIDs)), ",")
		b.WriteString(" AND i.node_id IN (" + placeholders + ")")
		for _, id := range nodeIDs {
			args = append(args, id)
		}
	}
	if f.Protocol != "" {
		b.WriteString(" AND i.protocol = ?")
		args = append(args, f.Protocol)
	}
	if f.RegionID != nil {
		b.WriteString(" AND i.region_id = ?")
		args = append(args, *f.RegionID)
	} else if f.RegionName != "" {
		b.WriteString(" AND EXISTS (SELECT 1 FROM regions rg WHERE rg.id = i.region_id AND rg.name = ?)")
		args = append(args, f.RegionName)
	}
	// 与前端 statusOf() 同口径：disabled 只看 enabled；running = 启用且节点在线；
	// issue = 启用但节点不在线。`<=>` 是 NULL 安全的等值比较，与 JS 的 `n.status === 'online'`
	// 一致（status 为 NULL 时算「不在线」= issue，而不是被 SQL 三值逻辑悄悄丢掉）。
	switch f.Status {
	case "disabled":
		b.WriteString(" AND i.enabled = 0")
	case "running":
		b.WriteString(" AND i.enabled = 1 AND n.status <=> 'online'")
	case "issue":
		b.WriteString(" AND i.enabled = 1 AND NOT (n.status <=> 'online')")
	}
	if f.Query != "" {
		// 搜索口径与前端 haystack 对齐：tag / remark / 端口 / 协议展示名 / 节点名。
		b.WriteString(" AND LOWER(CONCAT_WS(' ', i.tag, COALESCE(i.remark, ''), CAST(i.port AS CHAR), ")
		b.WriteString(xrayInboundProtocolLabelSQL)
		b.WriteString(", n.name)) LIKE LOWER(?) ESCAPE '!'")
		args = append(args, "%"+escapeLike(f.Query)+"%")
	}
	return b.String(), args
}

// AllXrayInboundsPage 跨节点扁平分页：按 node_id, sort, id 排序后取一页，返回当页行与总行数。
//
// 只查 xray_inbounds + nodes + xray_outbounds（+ 地区筛选时的 regions 子查询）：
// 入站分页是列表页的主路径，不能按「节点数」放大成 N 次查询。
func (s *nodeSQLStore) AllXrayInboundsPage(ctx context.Context, q XrayInboundPageQuery) ([]XrayInboundNodeIn, int64, error) {
	where, args := xrayInboundPageWhere(q.NodeIDs, q.Filter)
	page, perPage := q.Page, q.PerPage
	if perPage < 1 {
		perPage = xrayInboundPagePerPage
	}

	var total int64
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM xray_inbounds i JOIN nodes n ON n.id = i.node_id"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if total == 0 {
		return []XrayInboundNodeIn{}, 0, nil
	}

	if page < 1 {
		page = 1
	}
	lastPage := (total + perPage - 1) / perPage
	if lastPage < 1 {
		lastPage = 1
	}
	if page > lastPage {
		page = lastPage
	}

	query := "SELECT " + inboundNodeColumns +
		" FROM xray_inbounds i JOIN nodes n ON n.id = i.node_id" + where +
		" ORDER BY i.node_id, i.sort, i.id LIMIT ? OFFSET ?"
	args = append(args, perPage, (page-1)*perPage)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := []XrayInboundNodeIn{}
	for rows.Next() {
		var entry XrayInboundNodeIn
		var nodeOnline, relayed int
		ib, err := s.scanXrayInboundExtra(rows, &entry.NodeName, &nodeOnline, &relayed)
		if err != nil {
			return nil, 0, err
		}
		entry.Inbound = ib
		entry.NodeOnline = nodeOnline != 0
		entry.Relayed = relayed != 0
		out = append(out, entry)
	}
	return out, total, rows.Err()
}

// inboundNodeColumns 是跨节点分页的整段 SELECT 列表（入站列 + 节点名/在线/中转标记）。
// 入站列必须与 xrayInboundColumns 顺序一致（scanXrayInboundExtra 按同一顺序扫描）。
const inboundNodeColumns = `i.id, i.node_id, i.region_id, i.client_targets, i.tag, i.remark, i.protocol,
	i.port, i.listen, i.client_host, i.client_port, i.settings, i.stream_settings, i.sniffing, i.reality_private_key,
	i.salamander_password, i.enabled, i.sort, i.created_at, i.updated_at,
	n.name, (n.status = 'online'), ` +
	`EXISTS (SELECT 1 FROM xray_outbounds o WHERE o.enabled = 1
		AND o.relay_target_node_id = i.node_id AND o.relay_target_inbound_id = i.id)`

func (s *nodeSQLStore) XrayInboundByID(ctx context.Context, nodeID, id uint64) (*XrayInboundRecord, error) {
	return s.scanXrayInbound(s.db.QueryRowContext(ctx, "SELECT "+xrayInboundColumns+
		" FROM xray_inbounds WHERE node_id = ? AND id = ?", nodeID, id))
}

// RegionExists 判断入站归属的地区是否存在（入站表单的 region_id 校验）。
// 与地区域 Store 的同名方法口径一致：只查 regions 表，不存在返回 false。
func (s *nodeSQLStore) RegionExists(ctx context.Context, id uint64) (bool, error) {
	var n int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM regions WHERE id = ?", id).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// RegionStrict 判断该地区是不是严格组；地区不存在按「非严格」处理（与老数据兼容）。
func (s *nodeSQLStore) RegionStrict(ctx context.Context, id uint64) (bool, error) {
	var strict bool
	err := s.db.QueryRowContext(ctx, "SELECT strict FROM regions WHERE id = ?", id).Scan(&strict)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return strict, nil
}

func (s *nodeSQLStore) XrayInboundTagTaken(ctx context.Context, nodeID uint64, tag string, excludeID *uint64) (bool, error) {
	query := "SELECT COUNT(*) FROM xray_inbounds WHERE node_id = ? AND tag = ?"
	args := []any{nodeID, tag}
	if excludeID != nil {
		query += " AND id <> ?"
		args = append(args, *excludeID)
	}
	var n int64
	err := s.db.QueryRowContext(ctx, query, args...).Scan(&n)
	return n > 0, err
}

// XrayInboundPortTaken 判断同节点内「传输族有交集」的启用入站是否已占用该端口。
//
// 必须按 TCP/UDP 分家：443/tcp 的 vless 与 443/udp 的 hysteria 在同一个 socket 空间里
// 互不冲突（内核各绑各的协议栈），只比端口数字会误报「端口已被占用」。
// 反过来，tunnel 的 settings.network=tcp,udp 会同时占两族，只比单族会漏报。
func (s *nodeSQLStore) XrayInboundPortTaken(ctx context.Context, nodeID uint64, port int64, families []string, excludeID *uint64) (bool, error) {
	query := "SELECT protocol, settings FROM xray_inbounds WHERE node_id = ? AND port = ? AND enabled = 1"
	args := []any{nodeID, port}
	if excludeID != nil {
		query += " AND id <> ?"
		args = append(args, *excludeID)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			protocol string
			settings sql.NullString
		)
		if err := rows.Scan(&protocol, &settings); err != nil {
			return false, err
		}
		occupied := inboundFamilies(protocol, settings.String)
		for _, family := range families {
			for _, has := range occupied {
				if has == family {
					return true, nil
				}
			}
		}
	}
	return false, rows.Err()
}

// inboundFamilies 返回入站在内核里实际占用的传输族（tcp / udp，可能两个都占）。
//
//   - hysteria / wireguard / amneziawg 恒为 UDP（QUIC / 自有 UDP 栈，与 streamSettings.network 无关）；
//   - tunnel 是 dokodemo-door，L4 网络在 settings.network（tcp / udp / tcp,udp）——
//     写进 streamSettings.network 会被内核直接拒（unknown transport protocol: udp）；
//   - 其余（vless / vmess / trojan / shadowsocks / socks / http）走 TCP。
func inboundFamilies(protocol, settings string) []string {
	network := ""
	if protocol == "tunnel" {
		var s struct {
			Network string `json:"network"`
		}
		if err := json.Unmarshal([]byte(settings), &s); err == nil {
			network = s.Network
		}
	}
	return inboundFamiliesOf(protocol, network)
}

// inboundFamiliesOf 是 family 判定的纯函数版：network 只对 tunnel 有意义
// （建入站时取负载里的 tunnel_network）。
func inboundFamiliesOf(protocol, network string) []string {
	switch protocol {
	case "hysteria", "wireguard", "amneziawg":
		return []string{"udp"}
	case "tunnel":
		switch network {
		case "udp":
			return []string{"udp"}
		case "tcp,udp", "udp,tcp":
			return []string{"tcp", "udp"}
		default:
			return []string{"tcp"}
		}
	default:
		return []string{"tcp"}
	}
}

// XrayCertificates 读 TLS 证书库全表（证书库是人工维护的小表）。
func (s *nodeSQLStore) XrayCertificates(ctx context.Context) ([]XrayCertificate, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, name, domain, method, cert_pem, key_enc, dns_token_enc, not_after FROM xray_certificates ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []XrayCertificate{}
	for rows.Next() {
		var (
			c        XrayCertificate
			domain   sql.NullString
			certPEM  sql.NullString
			keyEnc   sql.NullString
			dnsEnc   sql.NullString
			notAfter sql.NullTime
		)
		if err := rows.Scan(&c.ID, &c.Name, &domain, &c.Method, &certPEM, &keyEnc, &dnsEnc, &notAfter); err != nil {
			return nil, err
		}
		c.Domain = nullStrPtr(domain)
		c.CertPEM = certPEM.String
		c.KeyEnc = keyEnc.String
		c.DNSTokenEnc = dnsEnc.String
		if notAfter.Valid {
			t := notAfter.Time
			c.NotAfter = &t
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// XrayCertificatePEM 读一条证书的解密 PEM（cert_pem 原样 + key_enc 解密成私钥明文）。
//
// 私钥解密口径与节点密码 accessor 一致：解密失败时返回原文（兼容早期手工写库的明文行）。
// 找不到返回 sql.ErrNoRows，由 handler 翻成 404。
func (s *nodeSQLStore) XrayCertificatePEM(ctx context.Context, id uint64) (*XrayCertificatePEM, error) {
	var (
		out      XrayCertificatePEM
		domain   sql.NullString
		certPEM  sql.NullString
		keyEnc   sql.NullString
		notAfter sql.NullTime
	)
	err := s.db.QueryRowContext(ctx,
		"SELECT id, name, domain, cert_pem, key_enc, not_after FROM xray_certificates WHERE id = ?", id).
		Scan(&out.ID, &out.Name, &domain, &certPEM, &keyEnc, &notAfter)
	if err != nil {
		return nil, err
	}
	out.Domain = nullStrPtr(domain)
	out.CertPEM = certPEM.String
	if keyEnc.Valid && keyEnc.String != "" {
		if plain, derr := crypto.DecryptString(keyEnc.String, s.appKey); derr == nil {
			out.KeyPEM = plain
		} else {
			out.KeyPEM = keyEnc.String
		}
	}
	if notAfter.Valid {
		t := notAfter.Time
		out.NotAfter = &t
	}
	return &out, nil
}

// SetXrayCertificateDNSToken 保存/清除 DNS-01 Token（空值写 NULL）。
func (s *nodeSQLStore) SetXrayCertificateDNSToken(ctx context.Context, id uint64, token *string) error {
	var enc any
	if token != nil {
		t := strings.TrimSpace(*token)
		if t != "" {
			e, err := s.encryptString(t)
			if err != nil {
				return err
			}
			enc = e
		}
	}
	_, err := s.db.ExecContext(ctx,
		"UPDATE xray_certificates SET dns_token_enc = ?, updated_at = ? WHERE id = ?",
		enc, s.now().UTC().Truncate(time.Second), id)
	return err
}

// XrayCertificateDNSToken 读某张证书的 DNS-01 Token 明文。
//
// 解密失败时按原文返回（兼容早期手工写库的明文行），与 key_enc 的处理口径一致。
func (s *nodeSQLStore) XrayCertificateDNSToken(ctx context.Context, id uint64) (string, error) {
	var enc sql.NullString
	if err := s.db.QueryRowContext(ctx,
		"SELECT dns_token_enc FROM xray_certificates WHERE id = ?", id).Scan(&enc); err != nil {
		return "", err
	}
	if !enc.Valid || enc.String == "" {
		return "", nil
	}
	if plain, err := crypto.DecryptString(enc.String, s.appKey); err == nil {
		return plain, nil
	}
	return enc.String, nil
}

// certMethod 归一化证书的 ACME 验证方式：空值补 http-01（老调用方语义不变）。
func certMethod(m string) string {
	m = strings.ToLower(strings.TrimSpace(m))
	if m == "" {
		return "http-01"
	}
	return m
}

// CreateXrayCertificate 写一条证书（私钥加密落 key_enc）。
//
// not_after 由 cert_pem 解析得出（页面上显示「还剩 N 天」）；解析不了就留空，
// 不阻塞保存 —— 证书链里第一张叶子证书才是有效期来源。
func (s *nodeSQLStore) CreateXrayCertificate(ctx context.Context, in XrayCertificateInput) (*XrayCertificate, error) {
	keyEnc, err := s.encryptString(in.KeyPEM)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC().Truncate(time.Second)
	var notAfter any
	if t := certificateNotAfter(in.CertPEM); t != nil {
		notAfter = t.UTC().Truncate(time.Second)
	}
	res, err := s.db.ExecContext(ctx,
		"INSERT INTO xray_certificates (name, domain, method, cert_pem, key_enc, not_after, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		in.Name, nullStrValue(in.Domain), certMethod(in.Method), in.CertPEM, keyEnc, notAfter, now, now)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	all, err := s.XrayCertificates(ctx)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].ID == uint64(id) {
			return &all[i], nil
		}
	}
	return nil, sql.ErrNoRows
}

// UpdateXrayCertificate 覆盖一条证书的 PEM 与 not_after（本机目录同步用）。
//
// 私钥同样重新加密写 key_enc（换证书就是换私钥，不能留着旧密文）；
// domain 传 nil 时保持原值（COALESCE），免得「只想刷新 PEM」把域名抹掉。
func (s *nodeSQLStore) UpdateXrayCertificate(ctx context.Context, id uint64, in XrayCertificateInput) error {
	keyEnc, err := s.encryptString(in.KeyPEM)
	if err != nil {
		return err
	}
	now := s.now().UTC().Truncate(time.Second)
	var notAfter any
	if t := certificateNotAfter(in.CertPEM); t != nil {
		notAfter = t.UTC().Truncate(time.Second)
	}
	_, err = s.db.ExecContext(ctx,
		"UPDATE xray_certificates SET domain = COALESCE(?, domain), "+
			"method = COALESCE(NULLIF(?, ''), method), cert_pem = ?, key_enc = ?, "+
			"not_after = ?, updated_at = ? WHERE id = ?",
		nullStrValue(in.Domain), strings.TrimSpace(in.Method), in.CertPEM, keyEnc, notAfter, now, id)
	return err
}

func (s *nodeSQLStore) DeleteXrayCertificate(ctx context.Context, id uint64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM xray_certificates WHERE id = ?", id)
	return err
}

// certificateNotAfter 取 PEM 里第一张证书的 NotAfter；解析失败 → nil。
func certificateNotAfter(pemText string) *time.Time {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil || block.Type != "CERTIFICATE" {
		return nil
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil
	}
	t := cert.NotAfter
	return &t
}

func (s *nodeSQLStore) XrayInboundTags(ctx context.Context, nodeID uint64, excludeID *uint64) ([]string, error) {
	query := "SELECT tag FROM xray_inbounds WHERE node_id = ?"
	args := []any{nodeID}
	if excludeID != nil {
		query += " AND id <> ?"
		args = append(args, *excludeID)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return nil, err
		}
		out = append(out, tag)
	}
	return out, rows.Err()
}

func (s *nodeSQLStore) CreateXrayInbound(ctx context.Context, in XrayInboundInput) (*XrayInboundRecord, error) {
	now := s.now().UTC().Truncate(time.Second)
	enabled := 1
	if in.Enabled != nil {
		enabled = boolToInt(*in.Enabled)
	}
	var sortVal int64
	if in.Sort != nil {
		sortVal = *in.Sort
	}
	encryptedKey, err := s.encryptOptional(in.RealityPrivateKey)
	if err != nil {
		return nil, err
	}
	encryptedSalamander, err := s.encryptOptional(in.SalamanderPassword)
	if err != nil {
		return nil, err
	}

	res, err := s.db.ExecContext(ctx,
		"INSERT INTO xray_inbounds (node_id, region_id, client_targets, tag, remark, protocol, port, listen, client_host, client_port, settings, stream_settings, "+
			"sniffing, reality_private_key, salamander_password, enabled, sort, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		in.NodeID, nullableUint(in.RegionID), encodeClientTargets(in.ClientTargets), in.Tag, nullStrValue(in.Remark), in.Protocol, in.Port, in.Listen,
		nullStrValue(in.ClientHost), nullableInt(in.ClientPort),
		jsonTextValue(in.Settings), jsonTextValue(in.StreamSettings), jsonTextValue(in.Sniffing),
		nullStrValue(encryptedKey), nullStrValue(encryptedSalamander), enabled, sortVal, now, now)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return s.XrayInboundByID(ctx, in.NodeID, uint64(id))
}

func (s *nodeSQLStore) UpdateXrayInbound(ctx context.Context, id uint64, in XrayInboundInput) (*XrayInboundRecord, error) {
	sets := []string{"tag = ?", "remark = ?", "protocol = ?", "port = ?", "listen = ?",
		"client_host = ?", "settings = ?", "stream_settings = ?", "sniffing = ?"}
	args := []any{in.Tag, nullStrValue(in.Remark), in.Protocol, in.Port, in.Listen,
		nullStrValue(in.ClientHost),
		jsonTextValue(in.Settings), jsonTextValue(in.StreamSettings), jsonTextValue(in.Sniffing)}

	// 对外端口（入口网关 / CDN 前置端口）：没带字段 = 保持原值；带了 null = 清空（回落入站 port）。
	if in.ClientPortSet {
		sets = append(sets, "client_port = ?")
		args = append(args, nullableInt(in.ClientPort))
	}

	if in.RealityKeySet {
		encryptedKey, err := s.encryptOptional(in.RealityPrivateKey)
		if err != nil {
			return nil, err
		}
		sets = append(sets, "reality_private_key = ?")
		args = append(args, nullStrValue(encryptedKey))
	}
	if in.SalamanderPasswordSet {
		encryptedSalamander, err := s.encryptOptional(in.SalamanderPassword)
		if err != nil {
			return nil, err
		}
		sets = append(sets, "salamander_password = ?")
		args = append(args, nullStrValue(encryptedSalamander))
	}
	// 入站归属地区（#入站级分组）：没带字段 = 保持原值；带了 null = 清空（跟随节点）。
	if in.RegionIDSet {
		sets = append(sets, "region_id = ?")
		args = append(args, nullableUint(in.RegionID))
	}
	// 下发客户端（issue #152）：没带字段 = 保持原值；带了空数组 = 公共组（清空限制）。
	if in.ClientTargetsSet {
		sets = append(sets, "client_targets = ?")
		args = append(args, encodeClientTargets(in.ClientTargets))
	}
	if in.Enabled != nil {
		sets = append(sets, "enabled = ?")
		args = append(args, boolToInt(*in.Enabled))
	}
	if in.Sort != nil {
		sets = append(sets, "sort = ?")
		args = append(args, *in.Sort)
	}
	sets = append(sets, "updated_at = ?")
	args = append(args, s.now().UTC().Truncate(time.Second), id)

	if _, err := s.db.ExecContext(ctx, "UPDATE xray_inbounds SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...); err != nil {
		return nil, err
	}
	var nodeID uint64
	if err := s.db.QueryRowContext(ctx, "SELECT node_id FROM xray_inbounds WHERE id = ?", id).Scan(&nodeID); err != nil {
		return nil, err
	}
	return s.XrayInboundByID(ctx, nodeID, id)
}

func (s *nodeSQLStore) DeleteXrayInbound(ctx context.Context, id uint64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM xray_inbounds WHERE id = ?", id)
	return err
}

// jsonTextValue 把 JSON 字节转成列值（空 → NULL，与 PHP 的 null 列一致）。
func jsonTextValue(raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	return string(raw)
}

// encodeClientTargets 把下发客户端列表转成列值（issue #152）。
//
// 归一化后为空 = 公共组 → 存 NULL（不存 '[]'）：库里只有一种「不限制」的写法，
// 订阅侧只需判空，面板回显也不用处理两种空值。
func encodeClientTargets(targets []string) any {
	normalized := clientmatrix.Normalize(targets)
	if len(normalized) == 0 {
		return nil
	}
	raw, err := json.Marshal(normalized)
	if err != nil {
		return nil
	}
	return string(raw)
}

// decodeClientTargets 读列值 → 下发客户端列表（坏 JSON / 空 → nil = 公共组）。
//
// 解析失败按「不限制」处理而不是「一个都不发」：一条列值写坏不该让入站从所有订阅里消失。
func decodeClientTargets(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var list []string
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil
	}
	return clientmatrix.Normalize(list)
}
