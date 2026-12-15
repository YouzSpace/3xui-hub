// Package groupdispatch 是「组级下发模型」的唯一口径。
//
// 设计目标：把「一个用户能不能用到某台服务器 / 某个入站」这件事，从原来的
// 「每台服务器手选 dispatch_mode（full/group/inherit）」收敛成**只由组决定**，
// 避免同组内模式混搭、以及改地区顺手改下发模式导致整节点停发的事故。
//
// 三类归属，一套判定：
//
//   - 裸机（节点 region_id IS NULL）        → 全量下发，人人可用；
//   - 默认组（region.strict = 0）           → 默认不下发；只发 user_nodes 绑定到本机的用户
//     和 node_group_legacy 存量名单（没绑定但订阅里实际有该节点的老用户）；
//   - 严格组（region.strict = 1）           → 默认不下发，套餐勾选（整组 / 整台 / 单个入站）才下发，勾多少给多少。
//
// 叠加而非互斥：严格勾选是「附加品」，公共线路按「本地节点」开关独立决定 ——
// include_local=1 + 勾严格组 = 公共线路 + 勾选内容合并下发；include_local=0 + 勾严格组 = 只发勾选内容。
//
// 粒度：默认组只有「整台」概念（均衡按整台算，所以默认组不接受单独加入站）；
// 严格组可以按整组、按整台服务器、或按单个入站勾选。
//
// 兼容：旧的 nodes.dispatch_mode 里显式 full 的节点，仍按「全量下发」处理（见 explicitFull），
// 让升级前把某台设成 full 的用法不丢；其余旧值（group/inherit）在组级模型下不再有特殊含义。
//
// # 产品硬口径（2026-12-13 最终确认）
//
//   - 均衡组默认不下发：新节点直接建在均衡组 → 0 人可见；
//   - 可见 = user_nodes 绑定到本机 ∪ node_group_legacy 存量名单；
//   - 存量 = 没有绑定、但订阅里实际已经有该节点的老用户；存量名单手工导入/迁移快照；
//   - 新用户建号 / 换套餐时才绑 1 台；裸机全量、严格组按套餐勾选，两者不变。
//
// # 附加语义（2026-12-14 最终确认，替代旧「隔离只发隔离」两态模型）
//
//   - 严格勾选是**附加品**：勾选内容永远下发，不受「本地节点」开关影响；
//   - 公共线路（裸机 / full / 默认组）只由 plans.include_local 决定，勾了严格组也照发 ——
//     「面板节点 + 家宽」= include_local=1 + 勾家宽（合并）；「只卖家宽」= include_local=0 + 勾家宽；
//   - 纯严格套餐（有勾选且 include_local=0）不发公共线路、不参与默认组分配/回填（不占容量）；
//   - 合并套餐（有勾选且 include_local=1）的默认组口径与普通套餐完全一致（绑定 / 存量名单）。
package groupdispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// 套餐勾选里的三种粒度（与 plans 的新列取值一致）。
const (
	KindRegion  = "region"  // 勾整个严格组
	KindNode    = "node"    // 勾整台服务器
	KindInbound = "inbound" // 勾单个入站（端口）
)

// Scope 是一个用户当前套餐的「组级下发范围」（plans.plan_grants 解析结果）。
//
// 只描述「套餐额外勾了哪些严格控制」，不描述用户绑定：默认组的「每人 1 台」由
// user_nodes 的组内跟随现算（见 UserSeesNode 的 userBoundToNode / userHasBindingInGroup）。
type Scope struct {
	// AnyGrants 表示套餐是否有任何「严格控制」勾选。勾选内容是**附加品**：永远下发。
	AnyGrants bool
	// IncludePublic 对应套餐的「本地节点（面板自有）」开关（plans.include_local）。
	//
	// **它只管公共线路**（裸机 + 显式 full + 默认组）；严格勾选内容永远下发，不受它影响。
	// 「只卖家宽」= IncludePublic=false + 勾家宽；
	// 「面板节点 + 家宽」= IncludePublic=true + 勾家宽（合并下发，2026-12-14 口径：
	// 勾严格组不再关闭公共线路 —— 旧「隔离只发隔离」两态模型已废弃）。
	IncludePublic bool
	// AllNodes 是「全节点下发」**调试开关**（users.dispatch_all=1）：无视组级均衡与
	// 严格勾选，所有启用节点都可见。仅供后台临时测试/排障，默认关；不是产品功能。
	AllNodes bool
	// StrictRegions 是套餐勾选的完整严格组（region id）。
	StrictRegions map[int64]bool
	// StrictNodes 是套餐勾选的整台服务器（node id）。
	StrictNodes map[int64]bool
	// StrictInbounds 是套餐勾选的单个入站（xray_inbounds.id）。
	StrictInbounds map[int64]bool
}

func newScope() *Scope {
	return &Scope{
		IncludePublic:  true, // 默认含公共线路（老套餐 include_local=1 的行为）
		StrictRegions:  map[int64]bool{},
		StrictNodes:    map[int64]bool{},
		StrictInbounds: map[int64]bool{},
	}
}

// UnrestrictedScope 返回「没有任何严格勾选」的范围（裸机 + 默认组）。
func UnrestrictedScope() *Scope { return newScope() }

// grant 记录一条严格勾选（ParseGrants 内部用；id<=0 视为无效忽略）。
func (g *Scope) grant(kind string, id int64) {
	if id <= 0 {
		return
	}
	g.AnyGrants = true
	switch kind {
	case KindRegion:
		g.StrictRegions[id] = true
	case KindNode:
		g.StrictNodes[id] = true
	case KindInbound:
		g.StrictInbounds[id] = true
	}
}

// NodeCtx 是一台服务器「与组有关」的全部信息，一次查好供判定函数使用。
//
// 之所以打包成一个结构：可见性判定要同时看「节点属于哪个组」「这台机器上有哪些入站」
// 「这些入站里有没有归到严格组的」——散着传参迟早漏一个，而漏一个就会变成越权下发。
type NodeCtx struct {
	NodeID int64
	// RegionID 是节点归属的组；nil = 裸机。
	RegionID *int64
	// RegionStrict 是「节点所在组是否严格组」；RegionID 为 nil 时无意义。
	RegionStrict bool
	// ExplicitFull 是旧 dispatch_mode='full' 的兼容标记。
	ExplicitFull bool
	// InboundIDs 是这台机器上启用的入站 id（用于 StrictInbounds 命中判定）。
	InboundIDs []int64
	// StrictInboundRegions 是这台机器上「归到严格组的入站」所属的严格组 id（去重）。
	//
	// 为什么需要它：用户可能在默认组里早有绑定（于是这台机器「不是他那一台」），
	// 但这台机器上挂着「他套餐勾了的严格组」的入站。此时节点必须放行，之后由
	// InboundVisible 逐入站过滤 —— 否则那个严格组的入口永远看不到（返工说明 2.2）。
	StrictInboundRegions []int64
	// DefaultInboundCount 是这台机器上「有效归属不是严格组」的启用入站条数。
	//
	// 与 StrictInboundRegions 一起表达「端口归严格组就一律按严格组」：
	// 机器上的端口若全被严格组占走，它对默认组用户没有任何可用入口 —— 不该再参与
	// 默认组的均衡（不写 user_nodes）与用户注册（不注入默认用户）。
	DefaultInboundCount int
	// HasXrayInbounds 表示这台机器在 xray_inbounds 里有启用入站（用于区分「没有端口」
	// 和「端口全归严格组」：前者保持老行为不排除，后者要从默认路径摘掉）。
	HasXrayInbounds bool
}

// ServesDefaultUsers 判断这台机器对「默认组 / 裸机」用户是否还有可用入口。
//
// 规则：端口全部归严格组 → 默认组件（裸机/普通组）不再对它放行；机器上压根没有
// xray 入站（例如 3x-ui 节点、或刚建还没配端口）→ 保持老行为（返回 true），
// 否则会把正常机器从默认路径里误摘掉。
func (n NodeCtx) ServesDefaultUsers() bool {
	if !n.HasXrayInbounds {
		return true
	}
	return n.DefaultInboundCount > 0
}

// NodeVisible 判断「按这个勾选范围，这台服务器对该用户是否可见」。
//
// 这是**唯一**的「按用户问节点」口径，多处共用：裸内核注入（nodeapi.eligibleUsers）、
// 对账（collector.reconcileUsers）、节点页协议分布（admin.EligibleProtocolCounts）。
// 节点列表 / 订阅的批量筛选用 NodeVisibilityFilter（同一套语义压成 SQL），不要另写一份。
//
// **附加模型**（2026-12-14 产品口径，替代旧「隔离只发隔离」两态模型）：
//
//	严格勾选内容 → 永远下发（勾多少给多少），不受「本地节点」开关影响
//	公共线路（裸机 / full / 默认组）→ 只由「本地节点」开关（IncludePublic）决定，
//	    勾了严格组也照发 —— 「面板节点 + 家宽」= 两者合并下发
//	严格组但套餐没勾它 → 永远不可见
//	默认组（均衡组）→ 默认不下发；只发已绑定到本机的用户、或存量名单里的老用户。
func (g *Scope) NodeVisible(n NodeCtx, userBoundToNode, userInLegacy bool) bool {
	// 全节点下发调试开关：无视组级均衡与严格勾选，所有节点都可见（后台调试用，默认关）。
	if g.AllNodes {
		return true
	}
	// 严格勾选命中：整组 / 整台 / 该机入站 / 该机挂着被勾组的入站 → 节点放行，入站层再筛。
	// 不命中也不 return：公共线路由 IncludePublic 独立决定（附加语义）。
	if g.AnyGrants {
		// ① 整组被勾
		if n.RegionID != nil && n.RegionStrict && g.StrictRegions[*n.RegionID] {
			return true
		}
		// ② 整台被勾
		if g.StrictNodes[n.NodeID] {
			return true
		}
		// ③ 这台机器上某个入站被勾
		for _, ib := range n.InboundIDs {
			if g.StrictInbounds[ib] {
				return true
			}
		}
		// ④ 这台机器上挂着「被勾的严格组」的入站 → 放行节点，入站层再筛（§3.4 #16）
		for _, rid := range n.StrictInboundRegions {
			if g.StrictRegions[rid] {
				return true
			}
		}
	}

	// 公共线路：只由「本地节点」开关决定，与是否勾了严格组无关（2026-12-14 附加语义）。
	//
	// 但「端口全部归严格组」的机器对默认组用户没有任何可用入口 → 不参与默认路径
	//（既不注入、也不被分配绑定），一律按严格组处理。
	if !g.IncludePublic || !n.ServesDefaultUsers() {
		return false
	}
	if n.ExplicitFull || n.RegionID == nil {
		return true
	}
	if !n.RegionStrict {
		// 默认组（均衡组）：默认不下发。
		//
		// 可见性 = user_nodes 绑定到本机 ∪ 存量名单（没绑定但订阅里实际有该节点的
		// 老用户）。新节点直接建在均衡组时两者都为空 → 0 人可见；新用户建号 /
		// 换套餐时由 scheduler.Assign 绑 1 台，之后才可见。
		return userBoundToNode || userInLegacy
	}
	// 严格组但没勾它 → 不发。
	return false
}

// InboundVisible 判断「这台服务器上的某个入站」对用户是否可见（订阅逐入站过滤用）。
//
// 与 NodeVisible 的分工：节点级可见性已由 NodeVisibilityFilter 在 SQL 层筛过，这里只补
// 「同一台机器上、属于别的组 / 未被勾选的入站」这一层。有效归属 = COALESCE(入站, 节点)。
//
// userDefaultAccess：该用户是否通过默认组(均衡组)的 user_nodes 绑定或 node_group_legacy
// 存量名单拥有这台节点。默认组的普通入站只给这类用户（默认组每人每组 1 台）；
// 节点可能是被「这台机器上挂着被勾严格组的入站」放行（NodeVisible ④）才进来的 ——
// 那种情况只该看到严格命中那些入站，不能把同机的普通入站也当公共线路发出去。
func InboundVisible(grants *Scope, nodeRegion *int64, nodeID int64, inboundRegion *int64, strictMap map[int64]bool, inboundID int64, explicitFull bool, userDefaultAccess bool) bool {
	// 全节点下发调试开关：所有入站都可见（含严格组、未归组）——与 NodeVisible 同口径。
	if grants.AllNodes {
		return true
	}
	eff := nodeRegion
	if inboundRegion != nil {
		eff = inboundRegion
	}
	effStrict := eff != nil && strictMap[*eff]

	// 严格勾选命中：整组 / 整台 / 该入站 → 可见。
	// **不受「本地节点」开关限制**：严格组只由套餐勾选决定。
	if effStrict && grants.StrictRegions[*eff] {
		return true
	}
	if grants.StrictNodes[nodeID] {
		return true
	}
	if grants.StrictInbounds[inboundID] {
		return true
	}

	// 公共线路（裸机 / full / 默认组）：只由「本地节点」开关决定 —— 2026-12-14 附加语义：
	// 勾了严格组的套餐也照发公共线路（合并下发），不勾本地 = 只发勾选内容。
	// （旧「隔离套餐只发勾选内容」的 AnyGrants 短路已废弃。）
	if !grants.IncludePublic {
		return false
	}
	if explicitFull || eff == nil {
		return true
	}
	if effStrict {
		return false
	}
	// 默认组（均衡组）的普通入站：只给 user_nodes 绑定 / node_group_legacy 存量名单里的用户。
	// 不能简单 return true：节点级 Query 里「该机挂着被勾严格组的入站」也会把节点放进来
	// （NodeVisible ④），那时若无条件 true，同机普通入站会跟着漏出去 → 同组两台全发。
	return userDefaultAccess
}

// LoadNodeCtx 读一台服务器的组上下文：启用入站 id + 「归到严格组的入站」所属组 id。
//
// 一次查询搞定（不要分两次，几十台机器 × 两台查询会明显拖慢订阅渲染）。
// regionID / regionStrict / explicitFull 由调用方已经查到的节点行传入，避免重复读 nodes。
func LoadNodeCtx(ctx context.Context, db DBTX, nodeID int64, regionID *int64, regionStrict, explicitFull bool) (NodeCtx, error) {
	n := NodeCtx{
		NodeID:       nodeID,
		RegionID:     regionID,
		RegionStrict: regionStrict,
		ExplicitFull: explicitFull,
	}
	rows, err := db.QueryContext(ctx, `
		SELECT xi.id, xi.region_id, COALESCE(r.strict, 0)
		FROM xray_inbounds xi
		LEFT JOIN regions r ON r.id = xi.region_id
		WHERE xi.node_id = ? AND xi.enabled = 1`, nodeID)
	if err != nil {
		return n, fmt.Errorf("查询节点入站归属失败: %w", err)
	}
	defer rows.Close()

	seen := map[int64]bool{}
	for rows.Next() {
		var (
			id     int64
			region sql.NullInt64
			strict bool
		)
		if err := rows.Scan(&id, &region, &strict); err != nil {
			return n, err
		}
		n.InboundIDs = append(n.InboundIDs, id)
		n.HasXrayInbounds = true
		if region.Valid && strict {
			if !seen[region.Int64] {
				seen[region.Int64] = true
				n.StrictInboundRegions = append(n.StrictInboundRegions, region.Int64)
			}
			continue // 归严格组的端口不参与默认组
		}
		// 有效归属不是严格组（含跟随节点）→ 它服务默认组用户。
		n.DefaultInboundCount++
	}
	return n, rows.Err()
}

// ---- DB 层：读一个用户的套餐范围；读一个地区是否严格 ----

// LoadScope 读用户当前套餐的组级勾选范围（plans.plan_grants）。
//
// 用户没有套餐 / 套餐行不存在 / 没有任何勾选 → 返回「不受限范围」（裸机 + 默认组）。
func LoadScope(ctx context.Context, db *sql.DB, userID uint64) (*Scope, error) {
	var (
		raw          sql.NullString
		includeLocal sql.NullBool
	)
	err := db.QueryRowContext(ctx, `
		SELECT p.plan_grants, p.include_local
		FROM users u
		JOIN plans p ON p.id = u.plan_id
		WHERE u.id = ?`, userID).Scan(&raw, &includeLocal)
	var scope *Scope
	switch {
	case err == sql.ErrNoRows:
		scope = UnrestrictedScope()
	case err != nil:
		return nil, fmt.Errorf("查询套餐组级范围失败: %w", err)
	default:
		s, perr := ParseGrants(raw.String)
		if perr != nil {
			return nil, perr
		}
		// 「本地节点」开关只管公共线路；严格组永远由勾选决定（见 Scope.IncludePublic）。
		s.IncludePublic = includeLocal.Valid && includeLocal.Bool
		scope = s
	}
	// 全节点下发调试开关（users.dispatch_all）：单独读一次，列不存在 / 读失败都按 false。
	// 这样旧库或最小测试 DDL 没这列时，行为与升级前一致（不进组级判定的任何改变）。
	var dispatchAll sql.NullBool
	if e := db.QueryRowContext(ctx, `SELECT dispatch_all FROM users WHERE id = ?`, userID).Scan(&dispatchAll); e == nil {
		scope.AllNodes = dispatchAll.Valid && dispatchAll.Bool
	}
	return scope, nil
}

// ParseGrants 解析 plans.plan_grants（JSON：{"regions":[],"nodes":[],"inbounds":[]}）。
//
// 空串 / "null" / 解析失败 / 三个数组都空 → 不受限范围（宁可多给，不能因脏数据让人看不到节点）。
func ParseGrants(text string) (*Scope, error) {
	s := newScope()
	text = strings.TrimSpace(text)
	if text == "" || text == "null" {
		return s, nil
	}
	var raw struct {
		Regions  []int64 `json:"regions"`
		Nodes    []int64 `json:"nodes"`
		Inbounds []int64 `json:"inbounds"`
	}
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		// 脏数据按不受限处理，不让一个坏 JSON 把用户节点全弄没。
		return newScope(), nil //nolint:nilerr
	}
	for _, id := range raw.Regions {
		s.grant(KindRegion, id)
	}
	for _, id := range raw.Nodes {
		s.grant(KindNode, id)
	}
	for _, id := range raw.Inbounds {
		s.grant(KindInbound, id)
	}
	return s, nil
}

// RegionStrictMap 返回 regions 的「id → 是否严格」。地区数量小，一次读全表。
func RegionStrictMap(ctx context.Context, db *sql.DB) (map[int64]bool, error) {
	rows, err := db.QueryContext(ctx, "SELECT id, strict FROM regions")
	if err != nil {
		return nil, fmt.Errorf("查询地区严格模式失败: %w", err)
	}
	defer rows.Close()

	out := map[int64]bool{}
	for rows.Next() {
		var (
			id     int64
			strict bool
		)
		if err := rows.Scan(&id, &strict); err != nil {
			return nil, err
		}
		out[id] = strict
	}
	return out, rows.Err()
}

// RegionStrict 判断单个地区是否严格；地区不存在按「非严格」处理（与老数据兼容）。
func RegionStrict(ctx context.Context, db *sql.DB, regionID int64) (bool, error) {
	var strict bool
	err := db.QueryRowContext(ctx, "SELECT strict FROM regions WHERE id = ?", regionID).Scan(&strict)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("查询地区严格模式失败: %w", err)
	}
	return strict, nil
}

// NodeVisibilityFilter 生成「这台服务器/它某个入站，对该用户是否可能可见」的 SQL 谓词。
//
// 约束：nodes 的表别名必须是 n。返回的谓词**永远非空**。
// 返回的 args 需由调用方按顺序并进自己的 args（先把谓词参数并进去再拼后续条件）。
//
// strictRegions 是「region id → 是否严格」（RegionStrictMap 的结果）。userID 用于默认组的
// 「组内跟随」判定。
//
// 两条**相加**的路径（2026-12-14 附加语义，替代旧「隔离只发隔离」两态模型）：
//
//	严格勾选（不受「本地节点」开关限制，勾多少给多少）：
//	  · 勾整组      n.region_id IN (严格组ids)
//	  · 勾整台      n.id IN (整台ids)
//	  · 勾单入站    EXISTS(xi.id IN (入站ids))
//	  · 2.2：该机器上挂着「被勾的严格组」的入站
//	                 EXISTS(xi.region_id IN (被勾的严格组ids))
//
//	公共线路（include_local=1 时进谓词，无论有没有严格勾选）：
//	  裸机 / full 全量 + 默认组只发绑定用户 / 存量名单；严格组不发。
//
// 默认组（均衡组）默认不下发：只有 user_nodes 绑定到本机、或 node_group_legacy
// 存量名单里的用户可见。新节点没有绑定、没有存量行 → 0 人可见；新用户建号 /
// 换套餐时由 scheduler.Assign 绑 1 台后再下发。
func NodeVisibilityFilter(scope *Scope, strictRegions map[int64]bool, userID int64) (string, []any) {
	// 全节点下发调试开关：所有节点可见（enabled/status 由调用方自己加条件）。永真谓词。
	if scope.AllNodes {
		return "(1 = 1)", nil
	}
	var args []any
	clauses := make([]string, 0, 6)

	// ① 严格勾选（不受「本地节点」开关限制）
	strictRegionIDs := make([]int64, 0, len(scope.StrictRegions))
	for id := range scope.StrictRegions {
		strictRegionIDs = append(strictRegionIDs, id)
	}
	if len(strictRegionIDs) > 0 {
		ph, a := idPlaceholders(strictRegionIDs)
		clauses = append(clauses, "n.region_id IN "+ph)
		args = append(args, a...)
		// 2.2：机器不在该组、但上面挂着该严格组的入站 → 节点也要放行（入站层再筛）
		clauses = append(clauses, "EXISTS (SELECT 1 FROM xray_inbounds xi WHERE xi.node_id = n.id "+
			"AND xi.enabled = 1 AND xi.region_id IN "+ph+")")
		args = append(args, a...)
	}
	if len(scope.StrictNodes) > 0 {
		ids := make([]int64, 0, len(scope.StrictNodes))
		for id := range scope.StrictNodes {
			ids = append(ids, id)
		}
		ph, a := idPlaceholders(ids)
		clauses = append(clauses, "n.id IN "+ph)
		args = append(args, a...)
	}
	if len(scope.StrictInbounds) > 0 {
		ids := make([]int64, 0, len(scope.StrictInbounds))
		for id := range scope.StrictInbounds {
			ids = append(ids, id)
		}
		ph, a := idPlaceholders(ids)
		clauses = append(clauses, "EXISTS (SELECT 1 FROM xray_inbounds xi WHERE xi.node_id = n.id AND xi.id IN "+ph+")")
		args = append(args, a...)
	}

	// ② 公共线路：只要「含本地节点」就进谓词 —— 无论有没有严格勾选（2026-12-14 附加
	// 语义：勾了严格组也照发公共线路，合并下发）；不勾本地 = 只发勾选内容。
	//
	// 「端口全部归严格组」的机器也从公共线路摘掉（它没有可用入口给默认组用户）。
	if scope.IncludePublic {
		serves := `(NOT EXISTS (SELECT 1 FROM xray_inbounds xi0 WHERE xi0.node_id = n.id AND xi0.enabled = 1)
			OR EXISTS (SELECT 1 FROM xray_inbounds xi1
			           LEFT JOIN regions r1 ON r1.id = xi1.region_id
			           WHERE xi1.node_id = n.id AND xi1.enabled = 1
			             AND (xi1.region_id IS NULL OR COALESCE(r1.strict, 0) = 0)))`
		clauses = append(clauses, "n.dispatch_mode = 'full' AND "+serves, "n.region_id IS NULL AND "+serves)

		defaultRegionIDs := make([]int64, 0, len(strictRegions))
		for id, strict := range strictRegions {
			if !strict {
				defaultRegionIDs = append(defaultRegionIDs, id)
			}
		}
		if len(defaultRegionIDs) > 0 {
			ph, a := idPlaceholders(defaultRegionIDs)
			// 默认组（均衡组）：默认不下发，只发 user_nodes 绑定到本机的用户，
			// 或 node_group_legacy 存量名单里的老用户。新节点两者都没有 → 0 人可见。
			// 端口全被严格组占走的机器对默认组用户没有入口 → 从默认组路径摘掉。
			clauses = append(clauses, "(n.region_id IN "+ph+" AND "+serves+
				" AND (EXISTS (SELECT 1 FROM user_nodes un WHERE un.user_id = ? AND un.node_id = n.id)"+
				"      OR EXISTS (SELECT 1 FROM node_group_legacy l WHERE l.user_id = ? AND l.node_id = n.id"+
				"                 AND NOT EXISTS (SELECT 1 FROM user_nodes lun JOIN nodes ln ON ln.id = lun.node_id"+
				"                                 WHERE lun.user_id = l.user_id AND ln.region_id = n.region_id))))")
			args = append(args, a...)
			args = append(args, userID, userID)
		}
	}

	if len(clauses) == 0 {
		// 既不含公共线路、又没有任何严格勾选 → 什么都不该发（不能退化成全发）。
		return "(1 = 0)", nil
	}
	return "(" + strings.Join(clauses, " OR ") + ")", args
}

// idPlaceholders 把 id 列表变成 "(?,?,...)" 与参数。
func idPlaceholders(ids []int64) (string, []any) {
	args := make([]any, len(ids))
	ph := make([]string, len(ids))
	for i, id := range ids {
		args[i] = id
		ph[i] = "?"
	}
	return "(" + strings.Join(ph, ",") + ")", args
}
