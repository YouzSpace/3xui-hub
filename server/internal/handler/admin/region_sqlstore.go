package admin

// regionSQLStore 是 RegionStore 的 database/sql 实现。
//
// 统计全部在 SQL 里做（COUNT/SUM 子查询），不把整表拉回 Go 再算：
// 节点数是 O(节点)，绑定表可能上百万行，任何一次列表请求都不该扫它两遍。

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"controlhub-server/internal/groupdispatch"
	"controlhub-server/internal/metrics"
)

// NewRegionSQLStore 用已有连接池构造地区域 Store。
func NewRegionSQLStore(db *sql.DB) RegionStore {
	return &regionSQLStore{db: db}
}

type regionSQLStore struct {
	db *sql.DB
}

// RegionList 返回全部地区 + 四项统计（sort 升序，同 sort 按 id 升序）。
//
// 两个子查询分别聚合「节点」「绑定」，再按 region_id LEFT JOIN 回地区：
// 没有节点的地区统计全是 0（COALESCE），不会因为 INNER JOIN 丢行。
//
// 绑定口径与 NodeTotals / 告警 / 分配一致：只数「有效套餐用户」的绑定
// （groupdispatch.UsableUserWhere），过期/禁用/软删/超量用户不算容量。
func (s *regionSQLStore) RegionList(ctx context.Context) ([]RegionSummary, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, r.name, r.sort, r.strict,
		       COALESCE(n.node_count, 0), COALESCE(n.capacity_total, 0),
		       COALESCE(u.user_count, 0), COALESCE(u.bound_count, 0)
		FROM regions r
		LEFT JOIN (
			SELECT region_id, COUNT(*) AS node_count, SUM(capacity) AS capacity_total
			FROM nodes WHERE region_id IS NOT NULL GROUP BY region_id
		) n ON n.region_id = r.id
		LEFT JOIN (
			SELECT nd.region_id, COUNT(DISTINCT un.user_id) AS user_count, COUNT(*) AS bound_count
			FROM nodes nd INNER JOIN user_nodes un ON un.node_id = nd.id
			JOIN users u ON u.id = un.user_id
			WHERE nd.region_id IS NOT NULL AND `+groupdispatch.UsableUserWhere+`
			GROUP BY nd.region_id
		) u ON u.region_id = r.id
		ORDER BY r.sort ASC, r.id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []RegionSummary{}
	for rows.Next() {
		var (
			r                    RegionSummary
			capacityTotal, bound sql.NullInt64
		)
		if err := rows.Scan(&r.ID, &r.Name, &r.Sort, &r.Strict,
			&r.NodeCount, &capacityTotal, &r.UserCount, &bound); err != nil {
			return nil, err
		}
		r.CapacityTotal = capacityTotal.Int64
		r.CapacityUsed = bound.Int64
		out = append(out, r)
	}
	return out, rows.Err()
}

// RegionByID 查单个地区；不存在返回 sql.ErrNoRows。
func (s *regionSQLStore) RegionByID(ctx context.Context, id uint64) (*RegionRecord, error) {
	var r RegionRecord
	err := s.db.QueryRowContext(ctx, "SELECT id, name, sort FROM regions WHERE id = ?", id).
		Scan(&r.ID, &r.Name, &r.Sort)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// RegionCreate 新建地区；重名翻译成 ErrRegionNameTaken（并发下靠唯一键兜底）。
func (s *regionSQLStore) RegionCreate(ctx context.Context, name string, sort int64) (*RegionRecord, error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		"INSERT INTO regions (name, sort, created_at, updated_at) VALUES (?, ?, ?, ?)",
		name, sort, now, now)
	if err != nil {
		if isDuplicateKey(err) {
			return nil, ErrRegionNameTaken
		}
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &RegionRecord{ID: uint64(id), Name: name, Sort: sort}, nil
}

// RegionUpdate 只改传入的字段（nil = 不动），返回改后的整行。
//
// 新旧值完全相同时 MySQL 的 RowsAffected 是 0（默认非 FOUND_ROWS 模式），
// 不能用它判断「地区不存在」—— 0 行时再查一次，查不到才回 sql.ErrNoRows。
func (s *regionSQLStore) RegionUpdate(ctx context.Context, id uint64, name *string, sort *int64) (*RegionRecord, error) {
	sets := make([]string, 0, 2)
	args := make([]any, 0, 3)
	if name != nil {
		sets = append(sets, "name = ?")
		args = append(args, *name)
	}
	if sort != nil {
		sets = append(sets, "sort = ?")
		args = append(args, *sort)
	}
	if len(sets) == 0 {
		return s.RegionByID(ctx, id)
	}
	sets = append(sets, "updated_at = ?")
	args = append(args, time.Now().UTC(), id)

	if _, err := s.db.ExecContext(ctx,
		"UPDATE regions SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...); err != nil {
		if isDuplicateKey(err) {
			return nil, ErrRegionNameTaken
		}
		return nil, err
	}
	return s.RegionByID(ctx, id)
}

// RegionDelete 删除地区；地区不存在返回 sql.ErrNoRows。
// 「有节点不能删」的守卫在 handler（先查 RegionNodeCount 拿明确文案）。
func (s *regionSQLStore) RegionDelete(ctx context.Context, id uint64) error {
	res, err := s.db.ExecContext(ctx, "DELETE FROM regions WHERE id = ?", id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// RegionExists 判断地区 id 是否存在。
func (s *regionSQLStore) RegionExists(ctx context.Context, id uint64) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, "SELECT 1 FROM regions WHERE id = ?", id).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// RegionNames 返回「地区 id → 名称」（一次查全表；地区数量小，不做分页）。
func (s *regionSQLStore) RegionNames(ctx context.Context) (map[uint64]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, name FROM regions")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[uint64]string{}
	for rows.Next() {
		var (
			id   uint64
			name string
		)
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

// RegionNameTaken 判断名称是否被别的地区占用（excludeID=0 表示新建场景）。
//
// 大小写敏感性跟随列的 collation（utf8mb4_unicode_ci → 不分大小写），
// 与唯一键 regions_name_unique 的判定一致。
func (s *regionSQLStore) RegionNameTaken(ctx context.Context, name string, excludeID uint64) (bool, error) {
	var n int64
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM regions WHERE name = ? AND id <> ?", name, excludeID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// RegionNodeCount 是地区下的节点数（删除守卫）。
func (s *regionSQLStore) RegionNodeCount(ctx context.Context, id uint64) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM nodes WHERE region_id = ?", id).Scan(&n)
	return n, err
}

// RegionInboundCount 是「直接归到该地区的入站」条数（删组守卫生用）。
func (s *regionSQLStore) RegionInboundCount(ctx context.Context, id uint64) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM xray_inbounds WHERE region_id = ?", id).Scan(&n)
	return n, err
}

// RegionPorts 返回「直接归属到这个组的端口」。
//
// 与 RegionNodes 的区别：这里按**入站**的 region_id 查，不要求机器本身在该组。
// 所以「机器归 A 组、某个端口单独归 B 组」时，B 组的端口列表里能看到它 —— 套餐
// 按端口勾选（plan_grants.inbounds）就靠这份数据。
func (s *regionSQLStore) RegionPorts(ctx context.Context, id uint64) ([]RegionPort, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT xi.id, xi.node_id, n.name, xi.tag, xi.remark, xi.protocol, xi.port, xi.enabled
		FROM xray_inbounds xi
		INNER JOIN nodes n ON n.id = xi.node_id
		WHERE xi.region_id = ?
		ORDER BY n.id ASC, xi.sort ASC, xi.id ASC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []RegionPort{}
	for rows.Next() {
		var (
			p      RegionPort
			remark sql.NullString
		)
		if err := rows.Scan(&p.ID, &p.NodeID, &p.NodeName, &p.Tag, &remark, &p.Protocol, &p.Port, &p.Enabled); err != nil {
			return nil, err
		}
		p.Remark = remark.String
		out = append(out, p)
	}
	return out, rows.Err()
}

// regionNodeQuery 是「地区节点 / 未归属节点」共用的列与统计口径。
const regionNodeQuery = `
	SELECT n.id, n.name, n.host, n.driver_type, n.status, n.capacity, n.region_id, n.dispatch_mode,
	       (SELECT COUNT(*) FROM user_nodes un JOIN users u ON u.id = un.user_id
	        WHERE un.node_id = n.id AND ` + groupdispatch.UsableUserWhere + `) AS bound_users
	FROM nodes n`

// RegionNodes 返回某地区的节点（id 升序），并带上每个节点上的入站及其归属。
func (s *regionSQLStore) RegionNodes(ctx context.Context, id uint64) ([]RegionNode, error) {
	nodes, err := s.queryRegionNodes(ctx, regionNodeQuery+" WHERE n.region_id = ? ORDER BY n.id ASC", id)
	if err != nil {
		return nil, err
	}
	if err := s.attachRegionInbounds(ctx, nodes); err != nil {
		return nil, err
	}
	return nodes, nil
}

// regionInboundQuery 读指定节点的入站并把「有效归属」解析出来：入站自己归属了地区就用它，
// 否则显示节点地区（跟随）。region_name 用 LEFT JOIN 取；没有地区时为 NULL。
const regionInboundQuery = `
	SELECT xi.id, xi.node_id, xi.tag, xi.protocol, xi.port, xi.enabled,
	       COALESCE(xi.region_id, n.region_id) AS eff_region_id, r.name
	FROM xray_inbounds xi
	INNER JOIN nodes n ON n.id = xi.node_id
	LEFT JOIN regions r ON r.id = COALESCE(xi.region_id, n.region_id)
	WHERE xi.node_id IN (%s)
	ORDER BY xi.node_id ASC, xi.sort ASC, xi.id ASC`

// attachRegionInbounds 一次性把 nodes 上挂的入站读出来（避免 N+1）。
func (s *regionSQLStore) attachRegionInbounds(ctx context.Context, nodes []RegionNode) error {
	if len(nodes) == 0 {
		return nil
	}
	ids := make([]any, len(nodes))
	placeholders := make([]string, len(nodes))
	index := make(map[uint64]int, len(nodes))
	for i := range nodes {
		ids[i] = nodes[i].ID
		placeholders[i] = "?"
		index[nodes[i].ID] = i
	}
	query := fmt.Sprintf(regionInboundQuery, strings.Join(placeholders, ","))
	rows, err := s.db.QueryContext(ctx, query, ids...)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			in     RegionInbound
			nodeID uint64
			effID  sql.NullInt64
			name   sql.NullString
		)
		if err := rows.Scan(&in.ID, &nodeID, &in.Tag, &in.Protocol, &in.Port, &in.Enabled,
			&effID, &name); err != nil {
			return err
		}
		if effID.Valid {
			v := uint64(effID.Int64)
			in.RegionID = &v
		}
		if name.Valid {
			n := name.String
			in.RegionName = &n
		}
		if i, ok := index[nodeID]; ok {
			nodes[i].Inbounds = append(nodes[i].Inbounds, in)
		}
	}
	return rows.Err()
}

// UnassignedNodes 返回 region_id IS NULL 的节点（全量下发）。
func (s *regionSQLStore) UnassignedNodes(ctx context.Context) ([]RegionNode, error) {
	return s.queryRegionNodes(ctx, regionNodeQuery+" WHERE n.region_id IS NULL ORDER BY n.id ASC")
}

func (s *regionSQLStore) queryRegionNodes(ctx context.Context, query string, args ...any) ([]RegionNode, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []RegionNode{}
	for rows.Next() {
		var (
			n        RegionNode
			capacity sql.NullInt64
			regionID sql.NullInt64
		)
		if err := rows.Scan(&n.ID, &n.Name, &n.Host, &n.DriverType, &n.Status,
			&capacity, &regionID, &n.DispatchMode, &n.BoundUsers); err != nil {
			return nil, err
		}
		if capacity.Valid {
			v := capacity.Int64
			n.Capacity = &v
		}
		if regionID.Valid {
			v := uint64(regionID.Int64)
			n.RegionID = &v
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// NodeTotals 返回全局合计：节点数、有上限节点的容量合计、这些节点上的绑定席位、
// 去重绑定用户数、以及无上限（capacity 为 NULL）的节点数。
//
// 席位与去重用户分开：capacity_used 只数「有上限节点上的绑定行数」，分母是同一批节点的
// 容量合计 —— 两者范围一致，使用率才有意义；不限容量节点上的绑定不计入使用率，
// 否则分子大、分母小，比例虚高。bound_users 是去重人数（一个用户绑多个地区只算 1 人），
// 别拿绑定行数当人数 —— 那会把同一个人按地区重复计。
func (s *regionSQLStore) NodeTotals(ctx context.Context) (nodes, capacityTotal, capacityUsed, userCount, unlimitedNodes int64, err error) {
	var capacity sql.NullInt64
	err = s.db.QueryRowContext(ctx, `
		SELECT (SELECT COUNT(*) FROM nodes),
		       (SELECT SUM(capacity) FROM nodes),
		       (SELECT COUNT(*) FROM user_nodes un INNER JOIN nodes n ON n.id = un.node_id
		         JOIN users u ON u.id = un.user_id
		         WHERE n.capacity IS NOT NULL AND `+groupdispatch.UsableUserWhere+`),
		       (SELECT COUNT(DISTINCT un.user_id) FROM user_nodes un INNER JOIN nodes n ON n.id = un.node_id
		         JOIN users u ON u.id = un.user_id WHERE `+groupdispatch.UsableUserWhere+`),
		       (SELECT COUNT(*) FROM nodes WHERE capacity IS NULL)`).
		Scan(&nodes, &capacity, &capacityUsed, &userCount, &unlimitedNodes)
	if err != nil {
		return 0, 0, 0, 0, 0, err
	}
	return nodes, capacity.Int64, capacityUsed, userCount, unlimitedNodes, nil
}

// Alerts 计算当前容量告警（节点级 + 地区级，实时算，不落库）。
//
// 算法在 internal/metrics.ComputeAlerts：告警是「容量水位」的函数，不属于地区 CRUD 语义，
// 所以不往 RegionStore 接口里加方法 —— 这里只把连接池递过去，handler 按可选能力
// （alertSource）取用，fake store 不必跟着实现。
func (s *regionSQLStore) Alerts(ctx context.Context) ([]metrics.Alert, error) {
	return metrics.ComputeAlerts(ctx, s.db)
}

// NodeBinding 读节点当前归属；节点不存在返回 sql.ErrNoRows。
func (s *regionSQLStore) NodeBinding(ctx context.Context, nodeID uint64) (regionID *uint64, capacity *int64, err error) {
	var (
		region      sql.NullInt64
		capacityCol sql.NullInt64
	)
	if err := s.db.QueryRowContext(ctx,
		"SELECT region_id, capacity FROM nodes WHERE id = ?", nodeID).Scan(&region, &capacityCol); err != nil {
		return nil, nil, err
	}
	if region.Valid {
		v := uint64(region.Int64)
		regionID = &v
	}
	if capacityCol.Valid {
		v := capacityCol.Int64
		capacity = &v
	}
	return regionID, capacity, nil
}

// NodeSetRegion 设置节点归属（nil = 移出地区）。
//
// ⚠️ 组级下发模型：这里**不再顺带改 dispatch_mode**。
// 旧实现「归入地区就置 group / 移出就置 full」正是「改地区顺手把节点切成 group、
// 又因零绑定渲染 0 客户端导致整节点用户全断」的事故根因（issue #163）。下发与否
// 现在只由「组是否严格 + 套餐勾选」决定，节点归到哪个组不再改变它的下发口径。
// 绑定（user_nodes）仍保留：重新归组做均衡时接着用。
func (s *regionSQLStore) NodeSetRegion(ctx context.Context, nodeID uint64, regionID *uint64) error {
	if err := s.snapshotIfEnteringDefault(ctx, s.db, nodeID, regionID); err != nil {
		return err
	}
	return s.execNodeUpdate(ctx, "UPDATE nodes SET region_id = ? WHERE id = ?", nodeValue(regionID), nodeID)
}

// snapshotIfEnteringDefault：节点归进默认组（strict=0）前，把它当前的可见用户
// 写入存量名单，保证老用户订阅不变。新建节点没有存量行，默认 0 人可见。
func (s *regionSQLStore) snapshotIfEnteringDefault(ctx context.Context, q groupdispatch.DBTX, nodeID uint64, regionID *uint64) error {
	if regionID == nil {
		return nil
	}
	var strict bool
	if err := q.QueryRowContext(ctx, "SELECT strict FROM regions WHERE id = ?", *regionID).Scan(&strict); err != nil {
		if err == sql.ErrNoRows {
			return nil // 地区不存在由上层校验返回 422
		}
		return fmt.Errorf("查询地区严格模式失败: %w", err)
	}
	if strict {
		return nil
	}
	if _, err := groupdispatch.SnapshotNodeViewers(ctx, q, int64(nodeID), int64(*regionID)); err != nil {
		return fmt.Errorf("生成节点存量名单失败: %w", err)
	}
	return nil
}

// NodeSetRegionAndUnbind 设置节点归属；移出地区（regionID=nil）时，同一事务里
// 解绑该节点的全部 user_nodes，返回解绑条数。
//
// 为什么移出要解绑：节点不归组时是全量下发，user_nodes 里的旧绑定不再有任何可见性
// 语义（订阅渲染不看它），留着只会在删除节点时触发「还有 N 个用户绑定」的假护栏
// （issue #167，线上节点 37 有 5 条孤儿绑定）。归入地区（regionID!=nil）不动绑定，
// 重新归组做均衡时接着用。
//
// 不能改 NodeSetRegion 的签名（其它调用方还在用），所以单独一个方法。
func (s *regionSQLStore) NodeSetRegionAndUnbind(ctx context.Context, nodeID uint64, regionID *uint64) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := s.snapshotIfEnteringDefault(ctx, tx, nodeID, regionID); err != nil {
		return 0, err
	}

	res, err := tx.ExecContext(ctx, "UPDATE nodes SET region_id = ? WHERE id = ?", nodeValue(regionID), nodeID)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n == 0 {
		// 与 execNodeUpdate 同口径：0 行可能是「值本来就这样」，也可能是节点不存在。
		var one int
		switch err := tx.QueryRowContext(ctx, "SELECT 1 FROM nodes WHERE id = ?", nodeID).Scan(&one); {
		case err == sql.ErrNoRows:
			return 0, sql.ErrNoRows
		case err != nil:
			return 0, err
		}
	}

	if regionID != nil {
		// 归入地区：绑定保留（组级均衡还要用）。
		if err := tx.Commit(); err != nil {
			return 0, err
		}
		return 0, nil
	}

	del, err := tx.ExecContext(ctx, "DELETE FROM user_nodes WHERE node_id = ?", nodeID)
	if err != nil {
		return 0, err
	}
	unbound, err := del.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return unbound, nil
}

// NodeSetCapacity 设置节点容量（nil = 不限）。
func (s *regionSQLStore) NodeSetCapacity(ctx context.Context, nodeID uint64, capacity *int64) error {
	return s.execNodeUpdate(ctx, "UPDATE nodes SET capacity = ? WHERE id = ?", nodeValue(capacity), nodeID)
}

// RegionSetStrict 设置分组严格模式（true = 隔离组：默认不下发，要套餐勾选才给）。
//
// 不能复用 execNodeUpdate：那个函数在 0 行时查的是 nodes 表，这里要查 regions。
func (s *regionSQLStore) RegionSetStrict(ctx context.Context, id uint64, strict bool) error {
	res, err := s.db.ExecContext(ctx, "UPDATE regions SET strict = ? WHERE id = ?", strict, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	var one int
	switch err := s.db.QueryRowContext(ctx, "SELECT 1 FROM regions WHERE id = ?", id).Scan(&one); {
	case err == sql.ErrNoRows:
		return sql.ErrNoRows
	case err != nil:
		return err
	}
	return nil
}

// execNodeUpdate 执行单列更新并在 0 行时区分「改了但值相同」与「节点不存在」。
func (s *regionSQLStore) execNodeUpdate(ctx context.Context, query string, args ...any) error {
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	var one int
	switch err := s.db.QueryRowContext(ctx, "SELECT 1 FROM nodes WHERE id = ?", args[len(args)-1]).Scan(&one); {
	case err == sql.ErrNoRows:
		return sql.ErrNoRows
	case err != nil:
		return err
	}
	return nil
}

// nodeValue 把可空指针转成驱动能接受的参数（nil → SQL NULL）。
func nodeValue[T any](v *T) any {
	if v == nil {
		return nil
	}
	return *v
}
