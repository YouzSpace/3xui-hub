// Package groupdispatch 是「组级下发模型」的唯一口径。
//
// 设计目标：把「一个用户能不能用到某台服务器 / 某个入站」这件事，从原来的
// 「每台服务器手选 dispatch_mode（full/group/inherit）」收敛成**只由组决定**，
// 避免同组内模式混搭、以及改地区顺手改下发模式导致整节点停发的事故。
//
// 三类归属，一套判定：
//
//   - 裸机（节点 region_id IS NULL）        → 全量下发，人人可用；
//   - 默认组（region.strict = 0）           → 自动可用；每个用户每组只分到 1 台（组内负载均衡）；
//   - 严格组（region.strict = 1）           → 默认不下发，套餐勾选（整组 / 整台 / 单个入站）才下发，勾多少给多少。
//
// 叠加而非互斥：严格组只是「额外补上」，默认组那台照样给。
//
// 粒度：默认组只有「整台」概念（均衡按整台算，所以默认组不接受单独加入站）；
// 严格组可以按整组、按整台服务器、或按单个入站勾选。
//
// 兼容：旧的 nodes.dispatch_mode 里显式 full 的节点，仍按「全量下发」处理（见 explicitFull），
// 让升级前把某台设成 full 的用法不丢；其余旧值（group/inherit）在组级模型下不再有特殊含义。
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

// Scope 是一个用户当前套餐的「组级下发范围」。
//
// UserBound=true 表示该用户在本模型下已经有绑定（说明参与过分组/均衡）；
// 但判定本身不再依赖它——是否可见完全由「裸机 / 默认组 / 严格组勾选」决定。
type Scope struct {
	// AnyGrants 表示套餐是否有任何「严格控制」勾选。
	AnyGrants bool
	// StrictRegions 是套餐勾选的完整严格组（region id）。
	StrictRegions map[int64]bool
	// StrictNodes 是套餐勾选的整台服务器（node id）。
	StrictNodes map[int64]bool
	// StrictInbounds 是套餐勾选的单个入站（xray_inbounds.id）。
	StrictInbounds map[int64]bool
}

func newScope() *Scope {
	return &Scope{
		StrictRegions:  map[int64]bool{},
		StrictNodes:    map[int64]bool{},
		StrictInbounds: map[int64]bool{},
	}
}

// UnrestrictedScope 返回「没有任何严格勾选」的范围（裸机 + 默认组）。
func UnrestrictedScope() *Scope { return newScope() }

// Grant 记录一条严格勾选（内部用）。
func (s *Scope) grant(kind string, id int64) {
	if id <= 0 {
		return
	}
	s.AnyGrants = true
	switch kind {
	case KindRegion:
		s.StrictRegions[id] = true
	case KindNode:
		s.StrictNodes[id] = true
	case KindInbound:
		s.StrictInbounds[id] = true
	}
}

// NodeAllowed 判断：这台服务器「整体」对该用户是否可用（按组/裸机规则）。
//
//	裸机(region IS NULL) 或 显式 full → 可用；
//	默认组(strict=0)               → 可用；
//	严格组(strict=1)               → 仅当套餐勾了整组 / 整台。
//
// 注意：严格组里「只勾了某个入站」时，整台不算可用（那台服务器不该整台出现），
// 但它那个被勾的入站由 InboundAllowed 单独放行。
func (s *Scope) NodeAllowed(regionID *int64, regionStrict bool, nodeID int64, explicitFull bool) bool {
	if explicitFull {
		return true
	}
	if regionID == nil {
		return true // 裸机全量
	}
	if !regionStrict {
		return true // 默认组自动可用
	}
	// 严格组：勾整组或勾整台才整台可用。
	return s.StrictRegions[*regionID] || s.StrictNodes[nodeID]
}

// InboundAllowed 判断：这台服务器上的某个入站，是否对该用户可见。
//
// 有效组 = COALESCE(入站组, 节点组)（入站优先）。
//
//   - 裸机 / 显式 full                         → 可见；
//   - 有效组是默认组(strict=0)                  → 可见；
//   - 有效组是严格组(strict=1)                  → 仅当套餐勾了整组 / 整台 / 该入站。
//
// 与 NodeAllowed 的区别只在「只勾了某个入站」这一档：那种情况下整台不算可用，
// 但被勾的那个入站要单独放出来（NodeAllowed=false 时订阅仍需据此逐入站放行）。
func (s *Scope) InboundAllowed(nodeRegionID *int64, nodeRegionStrict bool, nodeID int64, inboundRegionID *int64, inboundRegionStrict bool, inboundID int64, explicitFull bool) bool {
	if explicitFull {
		return true
	}
	// 有效组：入站自己的组优先。
	effRegionID := nodeRegionID
	effStrict := nodeRegionStrict
	if inboundRegionID != nil {
		effRegionID = inboundRegionID
		effStrict = inboundRegionStrict
	}
	if effRegionID == nil {
		return true // 裸机全量
	}
	if !effStrict {
		return true // 默认组自动可用
	}
	return s.StrictRegions[*effRegionID] || s.StrictNodes[nodeID] || s.StrictInbounds[inboundID]
}

// ---- DB 层：读一个用户的套餐范围；读一个地区是否严格 ----

// LoadScope 读用户当前套餐的组级勾选范围（plans.plan_grants）。
//
// 用户没有套餐 / 套餐行不存在 / 没有任何勾选 → 返回「不受限范围」（裸机 + 默认组）。
func LoadScope(ctx context.Context, db *sql.DB, userID uint64) (*Scope, error) {
	var raw sql.NullString
	err := db.QueryRowContext(ctx, `
		SELECT p.plan_grants
		FROM users u
		JOIN plans p ON p.id = u.plan_id
		WHERE u.id = ?`, userID).Scan(&raw)
	if err == sql.ErrNoRows {
		return UnrestrictedScope(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询套餐组级范围失败: %w", err)
	}
	return ParseGrants(raw.String)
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
		return newScope(), nil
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
// 约束：nodes 的表别名必须是 n。返回的谓词**永远非空**（人人至少能看裸机+默认组）。
// 返回的 args 需由调用方按顺序并进自己的 args（先把谓词参数并进去再拼后续条件）。
//
// strictRegions 是「region id → 是否严格」（RegionStrictMap 的结果）。用它筛出默认组；
// scope 里则是该用户套餐勾选的严格组/整台/入站。
//
// 命中任一即保留该节点：
//   - 显式 full（兼容旧数据）            n.dispatch_mode = 'full'
//   - 裸机                               n.region_id IS NULL
//   - 默认组                             n.region_id IN (默认组ids)
//   - 严格组勾整组                        n.region_id IN (勾选整组ids)
//   - 严格组勾整台                        n.id IN (勾选整台ids)
//   - 勾了该台某入站（严格组单入站）       EXISTS(xray_inbounds xi WHERE xi.node_id=n.id AND xi.id IN (勾选入站ids))
//
// 注意：这只是「节点级」粗筛——严格组只勾了某入站时整台会被保留，但真正下发时由
// Scope.InboundAllowed 逐入站再筛一次，只放出被勾的那个入站。
func NodeVisibilityFilter(s *Scope, strictRegions map[int64]bool) (string, []any) {
	clauses := []string{"n.dispatch_mode = 'full'", "n.region_id IS NULL"}
	var args []any

	defaultRegionIDs := make([]int64, 0, len(strictRegions))
	for id, strict := range strictRegions {
		if !strict {
			defaultRegionIDs = append(defaultRegionIDs, id)
		}
	}
	if len(defaultRegionIDs) > 0 {
		ph, a := idPlaceholders(defaultRegionIDs)
		clauses = append(clauses, "n.region_id IN "+ph)
		args = append(args, a...)
	}

	if len(s.StrictRegions) > 0 {
		ids := make([]int64, 0, len(s.StrictRegions))
		for id := range s.StrictRegions {
			ids = append(ids, id)
		}
		ph, a := idPlaceholders(ids)
		clauses = append(clauses, "n.region_id IN "+ph)
		args = append(args, a...)
	}
	if len(s.StrictNodes) > 0 {
		ids := make([]int64, 0, len(s.StrictNodes))
		for id := range s.StrictNodes {
			ids = append(ids, id)
		}
		ph, a := idPlaceholders(ids)
		clauses = append(clauses, "n.id IN "+ph)
		args = append(args, a...)
	}
	if len(s.StrictInbounds) > 0 {
		ids := make([]int64, 0, len(s.StrictInbounds))
		for id := range s.StrictInbounds {
			ids = append(ids, id)
		}
		ph, a := idPlaceholders(ids)
		clauses = append(clauses, "EXISTS (SELECT 1 FROM xray_inbounds xi WHERE xi.node_id = n.id AND xi.id IN "+ph+")")
		args = append(args, a...)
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
