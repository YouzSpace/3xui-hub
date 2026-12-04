package nodeapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"controlhub-server/internal/groupdispatch"
	"controlhub-server/internal/protocol"
)

// 数据访问：与 Laravel 侧（Eloquent / Query Builder）逐条 SQL 对齐。
//
// 原则（contracts/data-contract.md §6 + MIGRATION.md §3.6）：
//   - driver_config 是 JSON 列，写入必须行锁 + 只 merge 自家键；
//     config_version 只由 bump 推进，不能被心跳回写覆盖；
//   - 时间列一律按库内字面量读写（DSN loc=UTC 打标签、不换算）；
//   - 不改 schema、不读 Laravel 的 jobs 表。

// Repo 是 nodeapi 模块的数据访问入口（*sql.DB 并发安全，可被所有请求共享）。
type Repo struct {
	DB *sql.DB
	// Now 可注入（测试固定时间用）；为 nil 时用 time.Now().UTC()。
	Now func() time.Time
}

// NewRepo 构造 Repo。
func NewRepo(db *sql.DB) *Repo { return &Repo{DB: db} }

func (r *Repo) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

// Node 是一个 xray 节点（鉴权与六端点需要的字段）。
type Node struct {
	ID           int64
	Name         string
	Host         string
	DriverType   string
	Status       string
	DriverConfig json.RawMessage // 原始 JSON 文本（NULL → nil）
	Enabled      bool
	// RegionID 是该节点的地区归属；nil = 未归属地区（仅用于展示 / 套餐地区过滤）。
	RegionID *int64
	// DispatchMode 是分发模式：full / group / inherit（默认）。决定下发是否按绑定分片。
	DispatchMode string
}

// 分发模式取值（nodes.dispatch_mode）。
const (
	DispatchFull    = "full"    // 全量下发（不看绑定）
	DispatchGroup   = "group"   // 仅下发绑到本节点的用户
	DispatchInherit = "inherit" // 跟随绑定：沿用各调用点升级前的原判据（老数据行为不变）
)

// ConfigObject 解析 driver_config 为保序对象。
func (n Node) ConfigObject() Object {
	o, err := ParseObject(n.DriverConfig)
	if err != nil {
		return Object{}
	}
	return o
}

// ConfigVersion 是 driver_config.config_version（缺省 0）。
func (n Node) ConfigVersion() int64 {
	v, ok := n.ConfigObject().Get("config_version")
	if !ok {
		return 0
	}
	return intOf(v)
}

// RoutingOptions 读 driver_config.xray_routing（缺省 AsIs / 空）。
func (n Node) RoutingOptions() RoutingOptions {
	s := toObject(mustGet(n.ConfigObject(), "xray_routing"))
	opts := RoutingOptions{}
	strategy, ok := s.Get("domainStrategy")
	if ok && stringOf(strategy) != "" {
		opts.DomainStrategy = stringOf(strategy)
	} else {
		opts.DomainStrategy = "AsIs"
	}
	matcher, ok := s.Get("domainMatcher")
	if ok {
		opts.DomainMatcher = stringOf(matcher)
	}
	return opts
}

// XrayNodes 返回全部 driver_type='xray' 的节点（NodeAuth 逐个比对密钥）。
//
// 对齐 Node::where('driver_type','xray')->get()：不按 enabled 过滤——
// PHP 侧同样不过滤，禁用节点仍能用旧密钥调接口（会在心跳里被写成 online，
// 这是现状，不在本次迁移中改变）。
func (r *Repo) XrayNodes(ctx context.Context) ([]Node, error) {
	rows, err := r.DB.QueryContext(ctx,
		"SELECT id, name, host, driver_type, status, driver_config, enabled, region_id, dispatch_mode FROM nodes WHERE driver_type = 'xray'")
	if err != nil {
		return nil, fmt.Errorf("查询 xray 节点失败: %w", err)
	}
	defer rows.Close()

	var out []Node
	for rows.Next() {
		var (
			n        Node
			cfg      sql.NullString
			enabled  int64
			regionID sql.NullInt64
		)
		if err := rows.Scan(&n.ID, &n.Name, &n.Host, &n.DriverType, &n.Status, &cfg, &enabled, &regionID, &n.DispatchMode); err != nil {
			return nil, fmt.Errorf("读取 xray 节点失败: %w", err)
		}
		if cfg.Valid {
			n.DriverConfig = json.RawMessage(cfg.String)
		}
		n.Enabled = enabled != 0
		if regionID.Valid {
			v := regionID.Int64
			n.RegionID = &v
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取 xray 节点失败: %w", err)
	}
	return out, nil
}

// NodeByID 重新读取节点（鉴权后取最新状态）。
func (r *Repo) NodeByID(ctx context.Context, id int64) (Node, error) {
	var (
		n        Node
		cfg      sql.NullString
		enabled  int64
		regionID sql.NullInt64
	)
	err := r.DB.QueryRowContext(ctx,
		"SELECT id, name, host, driver_type, status, driver_config, enabled, region_id, dispatch_mode FROM nodes WHERE id = ?", id).
		Scan(&n.ID, &n.Name, &n.Host, &n.DriverType, &n.Status, &cfg, &enabled, &regionID, &n.DispatchMode)
	if err != nil {
		return Node{}, fmt.Errorf("读取节点 #%d 失败: %w", id, err)
	}
	if cfg.Valid {
		n.DriverConfig = json.RawMessage(cfg.String)
	}
	n.Enabled = enabled != 0
	if regionID.Valid {
		v := regionID.Int64
		n.RegionID = &v
	}
	return n, nil
}

// MergeDriverConfig 复刻 Node::mergeDriverConfig()：
// 事务内 SELECT ... FOR UPDATE 重读最新值，再 array_replace_recursive 合并。
//
// 为什么必须行锁内重读：alive/register 与 bumpXrayConfigVersion 并发时，
// 用内存快照整块回写会把刚递增的 config_version 覆盖回旧值。
func (r *Repo) MergeDriverConfig(ctx context.Context, nodeID int64, patch Object) error {
	return r.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := lockDriverConfig(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		merged := mergeRecursive(cur, patch)
		return writeDriverConfig(ctx, tx, nodeID, merged)
	})
}

// MergeDriverConfigAndMarkOnline 复刻 `mergeDriverConfig($cfg)` + `forceFill([
// 'status'=>'online','last_check_at'=>now()])->save()`：同一事务内完成，
// 避免中途失败时只写了一半。
func (r *Repo) MergeDriverConfigAndMarkOnline(ctx context.Context, nodeID int64, patch Object) error {
	return r.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := lockDriverConfig(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		merged := mergeRecursive(cur, patch)
		if err := writeDriverConfig(ctx, tx, nodeID, merged); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			"UPDATE nodes SET status = 'online', last_check_at = ?, updated_at = ? WHERE id = ?",
			dbDateTime(r.now()), dbDateTime(r.now()), nodeID)
		if err != nil {
			return fmt.Errorf("更新节点在线状态失败: %w", err)
		}
		return nil
	})
}

// MarkOnline 复刻 register 的 `forceFill(['status'=>'online','last_check_at'=>now()])->save()`。
func (r *Repo) MarkOnline(ctx context.Context, nodeID int64) error {
	now := dbDateTime(r.now())
	if _, err := r.DB.ExecContext(ctx,
		"UPDATE nodes SET status = 'online', last_check_at = ?, updated_at = ? WHERE id = ?",
		now, now, nodeID); err != nil {
		return fmt.Errorf("更新节点在线状态失败: %w", err)
	}
	return nil
}

// SetHostIfEmpty 复刻 register 里的「host 为空则用来源公网 IP 回填」。
//
// 只回填公网地址：内网/回环无法用于客户端连接。返回是否写入。
func (r *Repo) SetHostIfEmpty(ctx context.Context, nodeID int64, host string) (bool, error) {
	res, err := r.DB.ExecContext(ctx,
		"UPDATE nodes SET host = ?, updated_at = ? WHERE id = ? AND (host = '' OR host IS NULL)",
		host, dbDateTime(r.now()), nodeID)
	if err != nil {
		return false, fmt.Errorf("回填节点主机地址失败: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func lockDriverConfig(ctx context.Context, tx *sql.Tx, nodeID int64) (Object, error) {
	var cfg sql.NullString
	err := tx.QueryRowContext(ctx,
		"SELECT driver_config FROM nodes WHERE id = ? FOR UPDATE", nodeID).Scan(&cfg)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("节点 #%d 不存在", nodeID)
	}
	if err != nil {
		return nil, fmt.Errorf("锁定节点 #%d 的 driver_config 失败: %w", nodeID, err)
	}
	if !cfg.Valid || cfg.String == "" {
		return Object{}, nil
	}
	o, err := ParseObject([]byte(cfg.String))
	if err != nil {
		// 库里的 JSON 损坏：按空对象起步（与 PHP 的 ?? [] 一致），不吞掉原始错误源。
		return Object{}, nil
	}
	return o, nil
}

func writeDriverConfig(ctx context.Context, tx *sql.Tx, nodeID int64, cfg Object) error {
	raw, err := MarshalValue(cfg)
	if err != nil {
		return fmt.Errorf("序列化 driver_config 失败: %w", err)
	}
	_, err = tx.ExecContext(ctx,
		"UPDATE nodes SET driver_config = ?, updated_at = ? WHERE id = ?",
		string(raw), dbDateTime(time.Now().UTC()), nodeID)
	if err != nil {
		return fmt.Errorf("写入 driver_config 失败: %w", err)
	}
	return nil
}

func (r *Repo) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交事务失败: %w", err)
	}
	return nil
}

// PullInterval 读 site_configs.xray_pull_interval（缺省 30，<5 也用 30）。
func (r *Repo) PullInterval(ctx context.Context) int {
	var value sql.NullString
	err := r.DB.QueryRowContext(ctx,
		"SELECT value FROM site_configs WHERE `key` = 'xray_pull_interval' LIMIT 1").Scan(&value)
	if err != nil || !value.Valid {
		return 30
	}
	v := intOf(value.String)
	if v >= 5 {
		return int(v)
	}
	return 30
}

// ── 渲染数据装配 ─────────────────────────────────────────────

// LoadRenderData 一次取齐 render() 所需的全部数据。
//
// SQL 与 PHP 侧逐条对应：
//   - eligibleUserRows(): plan_id 非空 + enabled + traffic_disabled_at 为空，**无 ORDER BY**
//   - XrayInbound/Outbound/Balancer/RoutingRule::enabledFor(): sort, id
//   - XrayOutboundSubscription::enabledFor(): priority, id
//   - XrayRelayClient::forInbound(): id
func (r *Repo) LoadRenderData(ctx context.Context, node Node) (*RenderData, error) {
	d := &RenderData{
		Node: RenderNode{
			ID:          node.ID,
			Name:        node.Name,
			Host:        node.Host,
			DriverType:  node.DriverType,
			ConfigRaw:   node.DriverConfig,
			ConfigVer:   node.ConfigVersion(),
			RoutingOpts: node.RoutingOptions(),
		},
	}

	users, err := r.eligibleUsers(ctx, node)
	if err != nil {
		return nil, err
	}
	d.Users = users

	inbounds, err := r.enabledInbounds(ctx, node.ID)
	if err != nil {
		return nil, err
	}
	d.Inbounds = inbounds

	// 按入站再筛一遍人（返工说明 2.3）：同机器上的入站可能分属不同严格组。
	if err := r.fillInboundUsers(ctx, node, d); err != nil {
		return nil, err
	}

	outbounds, err := r.enabledOutbounds(ctx, node.ID)
	if err != nil {
		return nil, err
	}
	d.Outbounds = outbounds

	balancers, err := r.enabledBalancers(ctx, node.ID)
	if err != nil {
		return nil, err
	}
	d.Balancers = balancers

	rules, err := r.enabledRoutingRules(ctx, node.ID)
	if err != nil {
		return nil, err
	}
	d.RoutingRules = rules

	subs, err := r.enabledSubscriptions(ctx, node.ID)
	if err != nil {
		return nil, err
	}
	d.Subscriptions = subs

	relays, err := r.relayClientsForInbounds(ctx, inboundIDs(inbounds))
	if err != nil {
		return nil, err
	}
	d.RelayClients = relays

	certs, err := r.enabledCertificates(ctx)
	if err != nil {
		return nil, err
	}
	d.Certificates = certs

	return d, nil
}

// enabledCertificates 读 TLS 证书库并按 id 索引（私钥解密）。
//
// 只有入站 streamSettings.tlsSettings.tlsCertId 引用到的证书才会被渲染使用；
// 这里一次性读全表 —— 证书库是人工维护的小表，没必要按 id 过滤。
func (r *Repo) enabledCertificates(ctx context.Context) (map[int64]Certificate, error) {
	rows, err := r.DB.QueryContext(ctx, "SELECT id, cert_pem, key_enc FROM xray_certificates")
	if err != nil {
		return nil, fmt.Errorf("查询证书库失败: %w", err)
	}
	defer rows.Close()

	out := map[int64]Certificate{}
	for rows.Next() {
		var (
			c      Certificate
			cert   sql.NullString
			keyEnc sql.NullString
		)
		if err := rows.Scan(&c.ID, &cert, &keyEnc); err != nil {
			return nil, fmt.Errorf("读证书失败: %w", err)
		}
		c.CertPEM = cert.String
		// 私钥保持密文，渲染时用 APP_KEY 解（本层不持有密钥）。
		c.KeyEnc = keyEnc.String
		out[c.ID] = c
	}
	return out, rows.Err()
}

func inboundIDs(inbounds []RenderInbound) []int64 {
	ids := make([]int64, 0, len(inbounds))
	for _, ib := range inbounds {
		ids = append(ids, ib.ID)
	}
	return ids
}

// eligibleUsers 取当前节点要注入 xray 配置的用户。
//
// 判据与 PHP 侧 eligibleUserRows() 一致：plan_id 非空 + enabled + traffic_disabled_at 为空，
// **无 ORDER BY**（渲染顺序由调用方 payload 决定，不能在这里引入排序）。
//
// 分发模式（nodes.dispatch_mode，分组分发）：
//   - full → 全量下发，注入全部合格用户；
//   - group → 只下发绑到本节点的用户（缺绑定的用户在该节点配置里不出现，这是分片本意）；
//   - inherit（默认，老数据）→ 本节点一条绑定都没有 → 全量；否则只下发绑定到本节点的用户
//     （本函数的原判据，空表 / 没归组的老机器升级后行为逐字节一致）。
//
// 为什么不再用「节点有没有归属地区」判断：没归地区的老机器 region_id 全是 NULL，
// 按它判空会让它们升级后对所有人全量下发，绑定形同作废。
func (r *Repo) eligibleUsers(ctx context.Context, node Node) ([]RenderUser, error) {
	// 组级下发模型：谁该注入这台裸内核由 groupdispatch.NodeVisible 统一决定。
	//
	// 注意**不能**用「裸机就全量注入」的快路径：套餐一旦勾了严格勾选，裸机与默认组
	// 对该用户也要停发（返工说明 2.1「隔离只发隔离」），所以必须逐用户按 plan_grants 判。
	nodeRegion, nodeStrict, err := r.nodeGroupState(ctx, node.ID)
	if err != nil {
		return nil, err
	}
	nctx, err := groupdispatch.LoadNodeCtx(ctx, r.DB, node.ID, nodeRegion, nodeStrict, node.DispatchMode == "full")
	if err != nil {
		return nil, err
	}

	// 绑定集合只有「默认组 + 非 full」的组内跟随才用得到；其它情况不必查。
	boundToNode := map[int64]bool{}
	boundInRegion := map[int64]bool{}
	if nodeRegion != nil && !nodeStrict && node.DispatchMode != "full" {
		if boundToNode, err = r.boundUserSet(ctx, "un.node_id = ?", node.ID); err != nil {
			return nil, err
		}
		if boundInRegion, err = r.boundUserSet(ctx,
			"un.node_id IN (SELECT id FROM nodes WHERE region_id = ?)", *nodeRegion); err != nil {
			return nil, err
		}
	}

	const base = "SELECT u.id, u.uuid, u.protocol, u.traffic_limit, u.expired_at, COALESCE(p.plan_grants, '') " +
		"FROM users u LEFT JOIN plans p ON p.id = u.plan_id " +
		"WHERE u.plan_id IS NOT NULL AND u.enabled = 1 AND u.traffic_disabled_at IS NULL"
	rows, err := r.DB.QueryContext(ctx, base)
	if err != nil {
		return nil, fmt.Errorf("查询渲染用户失败: %w", err)
	}
	defer rows.Close()

	var out []RenderUser
	for rows.Next() {
		var (
			u     RenderUser
			ex    sql.NullTime
			grant sql.NullString
		)
		if err := rows.Scan(&u.ID, &u.UUID, &u.Protocol, &u.TrafficLimit, &ex, &grant); err != nil {
			return nil, fmt.Errorf("读取渲染用户失败: %w", err)
		}
		scope, _ := groupdispatch.ParseGrants(grant.String)
		if !scope.NodeVisible(nctx, boundToNode[u.ID], boundInRegion[u.ID]) {
			continue
		}
		u.Grants = scope
		if ex.Valid {
			t := ex.Time
			u.ExpiredAt = &t
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// fillInboundUsers 按**入站**再筛一遍该注入谁（设计说明 §4）。
//
// 为什么不能只用节点级结果：一台机器上的入站可以分属不同严格组。只按节点注入会把
// 「只买了 A 组」的用户写进 B 组的入站里 —— 订阅里看不到，但拿到地址就能连（越权）。
//
// 判定与订阅同源（groupdispatch.InboundVisible），所以不会出现「看得到连不上」。
func (r *Repo) fillInboundUsers(ctx context.Context, node Node, d *RenderData) error {
	strictMap, err := groupdispatch.RegionStrictMap(ctx, r.DB)
	if err != nil {
		return err
	}
	nodeRegion, nodeStrict, err := r.nodeGroupState(ctx, node.ID)
	if err != nil {
		return err
	}
	_ = nodeStrict // 节点自身严格与否不影响逐入站判定（入站有效归属才算数）

	explicitFull := node.DispatchMode == "full"
	out := make(map[int64][]RenderUser, len(d.Inbounds))
	for _, ib := range d.Inbounds {
		list := make([]RenderUser, 0, len(d.Users))
		for _, u := range d.Users {
			scope := u.Grants
			if scope == nil {
				scope = groupdispatch.UnrestrictedScope()
			}
			if groupdispatch.InboundVisible(scope, nodeRegion, node.ID, ib.RegionID, strictMap, ib.ID, explicitFull) {
				list = append(list, u)
			}
		}
		out[ib.ID] = list
	}
	d.UsersByInbound = out
	return nil
}

// boundUserSet 取「满足条件的 user_id 集合」（用于组内跟随的绑定判定）。
func (r *Repo) boundUserSet(ctx context.Context, where string, args ...any) (map[int64]bool, error) {
	rows, err := r.DB.QueryContext(ctx, "SELECT DISTINCT un.user_id FROM user_nodes un WHERE "+where, args...)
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

// queryEligibleUsers 是全量注入路径（裸机 / 默认组 / 显式 full）。
func (r *Repo) queryEligibleUsers(ctx context.Context, extraWhere string) ([]RenderUser, error) {
	const base = "SELECT u.id, u.uuid, u.protocol, u.traffic_limit, u.expired_at FROM users u " +
		"WHERE u.plan_id IS NOT NULL AND u.enabled = 1 AND u.traffic_disabled_at IS NULL "
	rows, err := r.DB.QueryContext(ctx, base+extraWhere)
	if err != nil {
		return nil, fmt.Errorf("查询渲染用户失败: %w", err)
	}
	defer rows.Close()

	var out []RenderUser
	for rows.Next() {
		var (
			u  RenderUser
			ex sql.NullTime
		)
		if err := rows.Scan(&u.ID, &u.UUID, &u.Protocol, &u.TrafficLimit, &ex); err != nil {
			return nil, fmt.Errorf("读取渲染用户失败: %w", err)
		}
		if ex.Valid {
			t := ex.Time
			u.ExpiredAt = &t
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// nodeGroupState 读节点的「组状态」：region_id 与所属地区是否严格（未归组 nodeRegion=nil）。
func (r *Repo) nodeGroupState(ctx context.Context, nodeID int64) (regionID *int64, strict bool, err error) {
	var rid sql.NullInt64
	if err := r.DB.QueryRowContext(ctx, "SELECT region_id FROM nodes WHERE id = ?", nodeID).Scan(&rid); err != nil {
		return nil, false, fmt.Errorf("查询节点地区失败: %w", err)
	}
	if !rid.Valid {
		return nil, false, nil
	}
	v := rid.Int64
	strict, err = groupdispatch.RegionStrict(ctx, r.DB, v)
	if err != nil {
		return nil, false, err
	}
	return &v, strict, nil
}

// enabledInboundIDs 取节点上启用的入站 id（严格组单入站勾选判断用）。
func (r *Repo) enabledInboundIDs(ctx context.Context, nodeID int64) ([]int64, error) {
	rows, err := r.DB.QueryContext(ctx, "SELECT id FROM xray_inbounds WHERE node_id = ? AND enabled = 1", nodeID)
	if err != nil {
		return nil, fmt.Errorf("查询入站 id 失败: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (r *Repo) enabledInbounds(ctx context.Context, nodeID int64) ([]RenderInbound, error) {
	rows, err := r.DB.QueryContext(ctx,
		"SELECT id, region_id, tag, remark, protocol, port, listen, settings, stream_settings, sniffing, reality_private_key, salamander_password "+
			"FROM xray_inbounds WHERE node_id = ? AND enabled = 1 ORDER BY sort, id", nodeID)
	if err != nil {
		return nil, fmt.Errorf("查询入站失败: %w", err)
	}
	defer rows.Close()

	var out []RenderInbound
	for rows.Next() {
		var (
			ib                              RenderInbound
			regionID                        sql.NullInt64
			remark, settings, stream, sniff sql.NullString
			privKey, salamander             sql.NullString
		)
		if err := rows.Scan(&ib.ID, &regionID, &ib.Tag, &remark, &ib.Protocol, &ib.Port, &ib.Listen,
			&settings, &stream, &sniff, &privKey, &salamander); err != nil {
			return nil, fmt.Errorf("读入站失败: %w", err)
		}
		if regionID.Valid {
			v := regionID.Int64
			ib.RegionID = &v
		}
		if remark.Valid {
			v := remark.String
			ib.Remark = &v
		}
		ib.Settings = rawOrNilString(settings)
		ib.StreamSettings = rawOrNilString(stream)
		ib.Sniffing = rawOrNilString(sniff)
		if privKey.Valid {
			v := privKey.String
			ib.RealityPrivateKey = &v
		}
		if salamander.Valid {
			v := salamander.String
			ib.SalamanderPassword = &v
		}
		out = append(out, ib)
	}
	return out, rows.Err()
}

func rawOrNilString(s sql.NullString) json.RawMessage {
	if !s.Valid {
		return nil
	}
	return json.RawMessage(s.String)
}

func (r *Repo) enabledOutbounds(ctx context.Context, nodeID int64) ([]RenderOutbound, error) {
	rows, err := r.DB.QueryContext(ctx,
		"SELECT tag, protocol, settings, stream_settings, secret_key, udp_support, udp_probe_target "+
			"FROM xray_outbounds WHERE node_id = ? AND enabled = 1 ORDER BY sort, id", nodeID)
	if err != nil {
		return nil, fmt.Errorf("查询出站失败: %w", err)
	}
	defer rows.Close()

	var out []RenderOutbound
	for rows.Next() {
		var (
			ob                  RenderOutbound
			settings, stream, s sql.NullString
			udpSupport          sql.NullBool
			probeTarget         sql.NullString
		)
		if err := rows.Scan(&ob.Tag, &ob.Protocol, &settings, &stream, &s, &udpSupport, &probeTarget); err != nil {
			return nil, fmt.Errorf("读取出站失败: %w", err)
		}
		ob.Settings = rawOrNilString(settings)
		ob.StreamSettings = rawOrNilString(stream)
		if s.Valid {
			v := s.String
			ob.SecretKey = &v
		}
		var support *bool
		if udpSupport.Valid {
			v := udpSupport.Bool
			support = &v
		}
		var target *string
		if probeTarget.Valid {
			v := probeTarget.String
			target = &v
		}
		// 指纹失配 → nil（未知 → 路由护栏按不支持兜底），与管理员预览口径同源。
		ob.UDPCapability = protocol.OutboundUDPCapability(ob.Protocol, ob.Settings, support, target)
		out = append(out, ob)
	}
	return out, rows.Err()
}

func (r *Repo) enabledBalancers(ctx context.Context, nodeID int64) ([]RenderBalancer, error) {
	rows, err := r.DB.QueryContext(ctx,
		"SELECT tag, selectors, strategy, fallback_tag FROM xray_balancers "+
			"WHERE node_id = ? AND enabled = 1 ORDER BY sort, id", nodeID)
	if err != nil {
		return nil, fmt.Errorf("查询负载均衡失败: %w", err)
	}
	defer rows.Close()

	var out []RenderBalancer
	for rows.Next() {
		var (
			b         RenderBalancer
			selectors sql.NullString
			fallback  sql.NullString
		)
		if err := rows.Scan(&b.Tag, &selectors, &b.Strategy, &fallback); err != nil {
			return nil, fmt.Errorf("读取负载均衡失败: %w", err)
		}
		b.Selectors = rawOrNilString(selectors)
		if fallback.Valid {
			v := fallback.String
			b.FallbackTag = &v
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (r *Repo) enabledRoutingRules(ctx context.Context, nodeID int64) ([]RenderRoutingRule, error) {
	rows, err := r.DB.QueryContext(ctx,
		"SELECT domains, ips, port, network, protocol, inbound_tag, outbound_tag "+
			"FROM xray_routing_rules WHERE node_id = ? AND enabled = 1 ORDER BY sort, id", nodeID)
	if err != nil {
		return nil, fmt.Errorf("查询路由规则失败: %w", err)
	}
	defer rows.Close()

	var out []RenderRoutingRule
	for rows.Next() {
		var (
			rule                          RenderRoutingRule
			domains, ips                  sql.NullString
			port, network, proto, inbound sql.NullString
		)
		if err := rows.Scan(&domains, &ips, &port, &network, &proto, &inbound, &rule.OutboundTag); err != nil {
			return nil, fmt.Errorf("读取路由规则失败: %w", err)
		}
		rule.Domains = rawOrNilString(domains)
		rule.IPs = rawOrNilString(ips)
		rule.Port = nullStringPtr(port)
		rule.Network = nullStringPtr(network)
		rule.Protocol = nullStringPtr(proto)
		rule.InboundTag = nullStringPtr(inbound)
		out = append(out, rule)
	}
	return out, rows.Err()
}

func nullStringPtr(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	v := s.String
	return &v
}

func (r *Repo) enabledSubscriptions(ctx context.Context, nodeID int64) ([]RenderSubscription, error) {
	rows, err := r.DB.QueryContext(ctx,
		"SELECT prepend, fetched FROM xray_outbound_subscriptions "+
			"WHERE node_id = ? AND enabled = 1 ORDER BY priority, id", nodeID)
	if err != nil {
		return nil, fmt.Errorf("查询出站订阅失败: %w", err)
	}
	defer rows.Close()

	var out []RenderSubscription
	for rows.Next() {
		var (
			sub     RenderSubscription
			prepend int64
			fetched sql.NullString
		)
		if err := rows.Scan(&prepend, &fetched); err != nil {
			return nil, fmt.Errorf("读取出站订阅失败: %w", err)
		}
		sub.Prepend = prepend != 0
		sub.Fetched = rawOrNilString(fetched)
		out = append(out, sub)
	}
	return out, rows.Err()
}

func (r *Repo) relayClientsForInbounds(ctx context.Context, ids []int64) ([]RenderRelayClient, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := r.DB.QueryContext(ctx,
		"SELECT inbound_id, client_id FROM xray_relay_clients WHERE inbound_id IN ("+placeholders+") ORDER BY id", args...)
	if err != nil {
		return nil, fmt.Errorf("查询中转凭据失败: %w", err)
	}
	defer rows.Close()

	var out []RenderRelayClient
	for rows.Next() {
		var rc RenderRelayClient
		if err := rows.Scan(&rc.InboundID, &rc.ClientID); err != nil {
			return nil, fmt.Errorf("读取中转凭据失败: %w", err)
		}
		out = append(out, rc)
	}
	return out, rows.Err()
}

// ── 指纹 ─────────────────────────────────────────────────────

// LoadFingerprint 复刻 XrayConfigService::fingerprint() 的全部查询。
func (r *Repo) LoadFingerprint(ctx context.Context, node Node) (*FingerprintData, error) {
	fd := &FingerprintData{
		ConfigVersion:  node.ConfigVersion(),
		RoutingOptions: node.RoutingOptions(),
	}

	for _, t := range fingerprintTables {
		stamp, err := r.tableStamp(ctx, t.Table, t.Col, node.ID)
		if err != nil {
			return nil, err
		}
		fd.Stamps = append(fd.Stamps, stamp)
	}

	relay, err := r.relayStamp(ctx, node.ID)
	if err != nil {
		return nil, err
	}
	fd.Relay = relay

	certStamp, err := r.certificateStamp(ctx)
	if err != nil {
		return nil, err
	}
	fd.CertStamp = certStamp

	if err := r.usersPlansSummary(ctx, fd); err != nil {
		return nil, err
	}
	return fd, nil
}

func (r *Repo) tableStamp(ctx context.Context, table, col string, nodeID int64) (Stamp, error) {
	var (
		maxUpdated sql.NullString
		count      int64
	)
	q := fmt.Sprintf("SELECT MAX(updated_at), COUNT(*) FROM `%s` WHERE `%s` = ?", table, col)
	if err := r.DB.QueryRowContext(ctx, q, nodeID).Scan(&maxUpdated, &count); err != nil {
		return Stamp{}, fmt.Errorf("指纹查询 %s 失败: %w", table, err)
	}
	stamp := Stamp{Label: table, Count: count}
	if maxUpdated.Valid {
		stamp.MaxUpdatedAt = maxUpdated.String
	}
	return stamp, nil
}

func (r *Repo) relayStamp(ctx context.Context, nodeID int64) (Stamp, error) {
	var (
		maxUpdated sql.NullString
		count      int64
	)
	err := r.DB.QueryRowContext(ctx,
		"SELECT MAX(updated_at), COUNT(*) FROM xray_relay_clients WHERE node_id = ? OR source_node_id = ?",
		nodeID, nodeID).Scan(&maxUpdated, &count)
	if err != nil {
		return Stamp{}, fmt.Errorf("指纹查询 xray_relay_clients 失败: %w", err)
	}
	stamp := Stamp{Label: "relay", Count: count}
	if maxUpdated.Valid {
		stamp.MaxUpdatedAt = maxUpdated.String
	}
	return stamp, nil
}

// certificateStamp 是 TLS 证书库的聚合摘要（全表，不按节点）。
//
// 表由 cmd/server 的 ensureSchema 幂等建，服务启动即存在。
func (r *Repo) certificateStamp(ctx context.Context) (Stamp, error) {
	var (
		maxUpdated sql.NullString
		count      int64
	)
	err := r.DB.QueryRowContext(ctx,
		"SELECT MAX(updated_at), COUNT(*) FROM xray_certificates").Scan(&maxUpdated, &count)
	if err != nil {
		return Stamp{}, fmt.Errorf("指纹查询 xray_certificates 失败: %w", err)
	}
	stamp := Stamp{Label: "certificates", Count: count}
	if maxUpdated.Valid {
		stamp.MaxUpdatedAt = maxUpdated.String
	}
	return stamp, nil
}

// usersPlansSummary 复刻 fingerprint() 里 users / plans 的内容摘要。
//
// 原实现是对全表每行算 CRC32 再求和（COUNT + SUM(CRC32(CONCAT_WS(...)))）：
// 百万用户时单次 79 秒以上，而 agent 每 pull_interval（默认 30 秒）就要拉一次配置，
// 等于让数据库持续跑全表扫描，实测会把 2 核机器压到 load 5+ 并拖死面板。
//
// 这里改用 COUNT(*) + MAX(updated_at)，两者都走索引，百万级仍是个位数毫秒。
// 正确性依据（已逐一核对写路径）：
//   - users.updated_at 没有 ON UPDATE CURRENT_TIMESTAMP，只有显式赋值才会变
//   - admin 编辑 users 时显式写 updated_at（user_sqlstore.go 的 UpdateUser）
//   - 封禁/解封写 updated_at（collector/ban.go）
//   - 购买/续费写 updated_at（payment_sqlstore.go）
//   - 高频流量累加（collector/traffic.go、nodeapi/trafficsync.go 的 applyDeltaChunk）
//     刻意不带 updated_at —— 流量变化本来就不影响节点配置，不该触发重渲染
//   - 用户被删除不会改 updated_at，由 COUNT(*) 兜住；新增会带 created_at/updated_at
//   - plans 同理（plan_sqlstore.go 的 UpdatePlan 显式写 updated_at）
func (r *Repo) usersPlansSummary(ctx context.Context, fd *FingerprintData) error {
	usersSQL := "SELECT COUNT(*), COALESCE(UNIX_TIMESTAMP(MAX(updated_at)), 0) FROM users"
	if err := r.DB.QueryRowContext(ctx, usersSQL).Scan(&fd.UsersCount, &fd.UsersSum); err != nil {
		return fmt.Errorf("指纹查询 users 失败: %w", err)
	}

	plansSQL := "SELECT COUNT(*), COALESCE(UNIX_TIMESTAMP(MAX(updated_at)), 0) FROM plans"
	if err := r.DB.QueryRowContext(ctx, plansSQL).Scan(&fd.PlansCount, &fd.PlansSum); err != nil {
		return fmt.Errorf("指纹查询 plans 失败: %w", err)
	}
	return nil
}

// ConfigChangedAt 读 driver_config.config_changed_at（RFC3339 字符串）。
func (n Node) ConfigChangedAt() (time.Time, bool) {
	v, ok := n.ConfigObject().Get("config_changed_at")
	if !ok {
		return time.Time{}, false
	}
	s := stringOf(v)
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}
