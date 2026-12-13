package collector

// 节点用户全量比对与兜底修复（users:reconcile-enable 的实现层）。
//
// 3x-ui 兼容层移除后，对账只走裸内核（driver_type=xray）：
//   - 读节点 client_list 指令回执，按「重拉配置后节点应该长什么样」比对；
//   - 缺人 / 该开被关 / 不该连却在 → 触发 config_version 重拉（见 reconcile_bare.go）；
//   - totalGB/expiryTime 漂移只报告，不触发重拉；
//   - 正在下发中、或刚下发完的用户本轮跳过，避免读到中间态。

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"controlhub-server/internal/groupdispatch"
)

// ReconcileReport 是一轮全量比对的统计（日志口径，字段名固定，改动要同步调用方）。
//
// 3x-ui 面板相关字段（Probed/Registered/Drift/...）保留零值仅为兼容既有日志与
// task 汇总代码；裸内核只看 Bare* 与通用计数。
type ReconcileReport struct {
	Nodes         int
	Users         int
	Probed        int
	Registered    int
	Fixed         int
	Drift         int
	DriftFixed    int
	DriftSafe     int
	DriftEarlyCut int
	DriftLoose    int
	Opened        int
	Closed        int
	Attached      int
	Unchanged     int
	Unknown       int
	Deferred      int
	Foreign       int
	ForeignNames  []string
	SnapshotBy    string
	OfflineNodes  []string
	ProbeFailed   int
	// ── 裸内核（driver_type=xray）对账（见 reconcile_bare.go）──
	BareNodes    int
	BareMismatch int
	BareBumped   int
	BareDrift    int
	BareStale    int
	ElapsedMs    int64
}

// reconcileUser 是比对用的最小用户视图（一次查库取齐，避免每用户单查）。
type reconcileUser struct {
	ID       int64
	Protocol string
	// UUID 是 users.uuid：裸内核对账按它识别 client。
	UUID   string
	Intent bool
	// AccountEnabled 是 users.enabled（账号级开关），与 Intent 分开：裸内核对账的基准是
	// 「重拉配置后节点应该长什么样」，判据只认 enabled + 套餐 + 无标记。
	AccountEnabled bool
	// Email 是 users.email（可空）：只用于漂移审计的可读文案，不参与任何判定。
	Email    string
	Limit    int64
	ExpiryMs int64
	FlagSet  bool
	// PlanIDValid 区分「有套餐但过期/超量」与「压根没套餐」：后者不参与任何关闭动作。
	PlanIDValid bool
	// SkipReason 非空表示本轮**不比对**这个用户（仍占位，避免被当成漂移/缺人）。
	SkipReason string
}

// nodeSnapshotEntry 是节点上一条 client 的比对视图（裸内核 client_list 复用）。
type nodeSnapshotEntry struct {
	Enable     bool
	TotalGB    int64
	ExpiryMs   int64
	Incomplete bool
	Inbounds   []int64
}

// ReconcileNodes 做一轮「节点全量比对 + 兜底修复」。dry=true 只报告不动手。
func (c *Collector) ReconcileNodes(ctx context.Context, dry bool, maxWritesPerNode int) (ReconcileReport, error) {
	start := time.Now()
	var rep ReconcileReport
	_ = maxWritesPerNode // 裸内核一轮全量重拉，没有面板式写入上限

	nodes, err := c.enabledNodes(ctx)
	if err != nil {
		return rep, err
	}
	rep.Nodes = len(nodes)

	// 用户**按节点**取：绑定过滤后，节点只比对本节点应有的用户。
	recentDelivery, _ := c.pendingOrRecentDeliveryUsers(ctx)

	nodeUsers := make([][]reconcileUser, len(nodes))
	seenUser := make(map[int64]bool)
	for i := range nodes {
		us, err := c.reconcileUsers(ctx, nodes[i].ID)
		if err != nil {
			return rep, err
		}
		for j := range us {
			if recentDelivery[us[j].ID] {
				us[j].SkipReason = "delivery"
			}
		}
		nodeUsers[i] = us
		for _, u := range us {
			seenUser[u.ID] = true
		}
	}
	rep.Users = len(seenUser)

	needOpen := map[int64]bool{}
	needClose := map[int64]bool{}
	markIfContradictory := func(u reconcileUser) {
		if u.Intent && u.FlagSet {
			needOpen[u.ID] = true
		}
		// 无套餐的人不参与关闭：摘了只会造成「建号→被摘→分配套餐又建回来」的抖动。
		if u.PlanIDValid && !u.Intent && !u.FlagSet {
			needClose[u.ID] = true
		}
	}

	sources := map[string]bool{}
	type nodeResult struct {
		node nodeRow
		out  nodeOutcome
		err  error
	}
	results := make([]nodeResult, len(nodes))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, node := range nodes {
		users := nodeUsers[i]

		// 健康检查已判离线的节点直接放弃，不发任何请求；下一轮再来。
		if strings.EqualFold(node.Status, "offline") {
			results[i] = nodeResult{node: node, err: fmt.Errorf("节点离线（health-check 判定）")}
			continue
		}

		wg.Add(1)
		go func(i int, node nodeRow, users []reconcileUser) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out, err := c.reconcileBareOnNode(ctx, node, users, dry)
			results[i] = nodeResult{node: node, out: out, err: err}
		}(i, node, users)
	}
	wg.Wait()

	for i, r := range results {
		users := nodeUsers[i]
		if r.err != nil {
			rep.OfflineNodes = append(rep.OfflineNodes, fmt.Sprintf("%s(%v)", r.node.Name, r.err))
			rep.Unknown += len(users)
			continue
		}
		out := r.out
		rep.BareNodes++
		rep.BareMismatch += out.BareMismatch
		rep.BareBumped += out.BareBumped
		rep.BareDrift += out.BareDrift
		rep.BareStale += out.BareStale
		for _, u := range users {
			markIfContradictory(u)
		}
		if out.Source != "" {
			sources[out.Source] = true
		}
		if len(out.SampleKeys) > 0 {
			c.logf_("[reconcile] %s 快照字段读不全（%s），样本键名=[%s] —— 需要按它补字段映射",
				r.node.Name, out.Source, strings.Join(out.SampleKeys, ","))
		}
		rep.Probed += out.Probed
		rep.Unchanged += out.Unchanged
		rep.Unknown += out.Unknown
		rep.Foreign += out.Foreign
		for _, email := range out.ForeignNames {
			if len(rep.ForeignNames) < 10 {
				rep.ForeignNames = append(rep.ForeignNames, r.node.Name+":"+email)
			}
		}
		for _, id := range out.NeedOpen {
			needOpen[id] = true
		}
		for _, id := range out.NeedClose {
			needClose[id] = true
		}
	}

	switch {
	case len(sources) == 0:
		rep.SnapshotBy = "none"
	case len(sources) == 1:
		for k := range sources {
			rep.SnapshotBy = k
		}
	default:
		rep.SnapshotBy = "mixed"
	}

	// xray 侧 + users.traffic_disabled_at 的记账：统一交给 ToggleClient（全部节点确认才算）。
	if !dry {
		for id := range needOpen {
			if ok, err := c.ToggleClient(ctx, id, true); err != nil || !ok {
				c.logf_("[reconcile] 打开未全部确认 user=%d err=%v applied=%v", id, err, ok)
			}
		}
		for id := range needClose {
			if ok, err := c.ToggleClient(ctx, id, false); err != nil || !ok {
				c.logf_("[reconcile] 关闭未全部确认 user=%d err=%v applied=%v", id, err, ok)
			}
		}
	}

	rep.ElapsedMs = time.Since(start).Milliseconds()
	return rep, nil
}

// nodeOutcome 是单台节点一轮比对的产出（并发执行，各节点独立统计，最后由主 goroutine 合并）。
type nodeOutcome struct {
	Source        string
	SampleKeys    []string
	Probed        int
	ProbeFailed   int
	Registered    int
	Fixed         int
	Drift         int
	DriftFixed    int
	DriftSafe     int
	DriftEarlyCut int
	DriftLoose    int
	Opened        int
	Closed        int
	Attached      int
	Unchanged     int
	Unknown       int
	Deferred      int
	Foreign       int
	ForeignNames  []string
	NeedOpen      []int64
	NeedClose     []int64
	BareMismatch  int
	BareMissing   int
	BareDisabled  int
	BareExtra     int
	BareDrift     int
	BareStale     int
	BareBumped    int
}

func deliveryGraceSeconds() int {
	if n := envInt("RECONCILE_DELIVERY_GRACE_SECONDS", 120); n > 0 {
		return n
	}
	return 120
}

// pendingOrRecentDeliveryUsers 返回「当前在途、或最近 deliveryGraceSeconds 秒内刚完成下发」的用户 id。
func (c *Collector) pendingOrRecentDeliveryUsers(ctx context.Context) (map[int64]bool, error) {
	rows, err := c.db.QueryContext(ctx,
		"SELECT DISTINCT subject_id FROM async_tasks "+
			"WHERE type = 'user_delivery' AND subject_type = 'user' AND subject_id IS NOT NULL "+
			"AND (status IN ('pending','running') "+
			"OR COALESCE(finished_at, updated_at) >= ?)",
		dbDateTime(c.now().Add(-time.Duration(deliveryGraceSeconds())*time.Second)))
	if err != nil {
		return nil, err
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

// boundUserSet 取「满足条件的 user_id 集合」（默认组组内跟随的绑定判定用）。
func (c *Collector) boundUserSet(ctx context.Context, where string, args ...any) (map[int64]bool, error) {
	rows, err := c.db.QueryContext(ctx, "SELECT DISTINCT un.user_id FROM user_nodes un WHERE "+where, args...)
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

// reconcileUsers 取「参与本节点比对」的用户（意图在 Go 侧算）。
//
// 判据与 nodeapi.eligibleUsers / subscription / api 完全一致：直接调 groupdispatch 的
// 同一套判定（NodeVisible），不再在 SQL 里另写一份口径。
func (c *Collector) reconcileUsers(ctx context.Context, nodeID int64) ([]reconcileUser, error) {
	query := "SELECT u.id, u.uuid, u.protocol, u.enabled, u.traffic_disabled_at, u.expired_at, u.traffic_limit, " +
		"u.traffic_used, u.monthly_traffic_used, u.monthly_traffic_limit, u.plan_id, p.type, u.email, COALESCE(p.plan_grants, '') " +
		"FROM users u LEFT JOIN plans p ON p.id = u.plan_id "

	var (
		nctx         groupdispatch.NodeCtx
		boundToNode  = map[int64]bool{}
		legacyToNode = map[int64]bool{}
		useBindings  bool
	)
	if nodeID > 0 {
		var (
			regionID     sql.NullInt64
			dispatchMode sql.NullString
		)
		if err := c.db.QueryRowContext(ctx, "SELECT region_id, dispatch_mode FROM nodes WHERE id = ?", nodeID).
			Scan(&regionID, &dispatchMode); err != nil {
			if err == sql.ErrNoRows {
				return nil, fmt.Errorf("节点 %d 不存在", nodeID)
			}
			return nil, fmt.Errorf("查询节点组状态失败: %w", err)
		}
		var regionPtr *int64
		regionStrict := false
		if regionID.Valid {
			v := regionID.Int64
			regionPtr = &v
			isStrict, serr := groupdispatch.RegionStrict(ctx, c.db, v)
			if serr != nil {
				return nil, serr
			}
			regionStrict = isStrict
		}
		var err error
		nctx, err = groupdispatch.LoadNodeCtx(ctx, c.db, nodeID, regionPtr, regionStrict, dispatchMode.String == "full")
		if err != nil {
			return nil, err
		}
		useBindings = regionPtr != nil && !regionStrict && dispatchMode.String != "full"
		if useBindings {
			if boundToNode, err = c.boundUserSet(ctx, "un.node_id = ?", nodeID); err != nil {
				return nil, err
			}
			if legacyToNode, err = groupdispatch.LegacyUserSet(ctx, c.db, nodeID); err != nil {
				return nil, err
			}
		}
	}

	query += "ORDER BY u.id"

	rows, err := c.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("查询对账用户失败: %w", err)
	}
	defer rows.Close()

	now := c.now()
	var out []reconcileUser
	for rows.Next() {
		var (
			u        reconcileUser
			enabled  int64
			flagAt   sql.NullTime
			expired  sql.NullTime
			planID   sql.NullInt64
			planType sql.NullString
			email    sql.NullString
			used     int64
			monthly  int64
			monthLim int64
			grantRaw sql.NullString
		)
		if err := rows.Scan(&u.ID, &u.UUID, &u.Protocol, &enabled, &flagAt, &expired, &u.Limit,
			&used, &monthly, &monthLim, &planID, &planType, &email, &grantRaw); err != nil {
			return nil, fmt.Errorf("读取对账用户失败: %w", err)
		}
		if nodeID > 0 {
			scope, _ := groupdispatch.ParseGrants(grantRaw.String)
			bt, bi := false, false
			if useBindings {
				bt, bi = boundToNode[u.ID], legacyToNode[u.ID]
			}
			if !scope.NodeVisible(nctx, bt, bi) {
				continue
			}
		}
		u.Email = email.String
		row := userRow{
			ID:                 u.ID,
			Enabled:            enabled != 0,
			ExpiredAt:          expired,
			TrafficLimit:       u.Limit,
			TrafficUsed:        used,
			MonthlyTrafficUsed: monthly,
			MonthlyLimit:       monthLim,
			PlanID:             planID,
		}
		u.AccountEnabled = enabled != 0
		row.Period = planType.Valid && planType.String == "period"
		if expired.Valid {
			u.ExpiryMs = expired.Time.UnixMilli()
		}
		u.Intent = row.Enabled && row.PlanID.Valid && banReasonAt(row, now) == ""
		u.PlanIDValid = row.PlanID.Valid
		u.FlagSet = flagAt.Valid
		out = append(out, u)
	}
	return out, rows.Err()
}

// ── 小工具 ───────────────────────────────────────────────────

// truthyField 读取布尔字段（兼容 xray client_list 的 true/1 两种形态）。
func truthyField(obj map[string]any, key string) (bool, bool) {
	v, ok := obj[key]
	if !ok || v == nil {
		return false, false
	}
	switch t := v.(type) {
	case bool:
		return t, true
	case float64:
		return t != 0, true
	case int64:
		return t != 0, true
	case int:
		return t != 0, true
	case json.Number:
		if f, err := t.Float64(); err == nil {
			return f != 0, true
		}
		return false, false
	case string:
		s := strings.TrimSpace(strings.ToLower(t))
		return s == "true" || s == "1", true
	default:
		return false, false
	}
}

// firstIntField 依次尝试多个键名取整数值（兼容 camelCase / snake_case）。
func firstIntField(obj map[string]any, keys ...string) (int64, bool) {
	for _, k := range keys {
		if v, ok := asInt64(obj[k]); ok {
			return v, true
		}
	}
	return 0, false
}

// asInt64 兼容 JSON 数字与字符串两种形态。
func asInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case nil:
		return 0, false
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, true
		}
		if f, err := n.Float64(); err == nil {
			return int64(f), true
		}
		return 0, false
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	case string:
		s := strings.TrimSpace(n)
		if s == "" {
			return 0, false
		}
		var f float64
		if _, err := fmt.Sscanf(s, "%g", &f); err != nil {
			return 0, false
		}
		return int64(f), true
	default:
		return 0, false
	}
}

// stringOf 宽松取字符串。
func stringOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return fmt.Sprintf("%v", v)
}

// objKeyNames 返回对象的键名（排序后），用于诊断「字段读不全」时把真实命名打出来。
func objKeyNames(obj map[string]any) []string {
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) > 24 {
		keys = keys[:24]
	}
	return keys
}
