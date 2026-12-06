package subscription

import (
	"context"
	"encoding/json"
	"time"

	"controlhub-server/internal/groupdispatch"
)

// 订阅链路用到的领域对象。全部是「数据库读出 + Laravel casts 之后」的形态，
// 字段命名与 backend/app/Models 对齐（便于与 PHP 对照阅读）。

// Format 是订阅输出格式。
type Format string

const (
	FormatBase64  Format = "base64"
	FormatClash   Format = "clash"
	FormatSingbox Format = "singbox"
)

// Error 是订阅生成业务异常（对应 PHP 的 SubscriptionException）：
// 用户禁用 / 无套餐 / 过期 / 超量 / 节点没填连接地址。Code 为业务 code（403/404）。
type Error struct {
	Message string
	Code    int
}

func (e *Error) Error() string { return e.Message }

// User 是 users 表的一行（只取订阅需要的列）。
type User struct {
	ID                 int64
	Token              string
	UUID               string
	Protocol           string
	PlanID             *int64
	TrafficLimit       int64
	TrafficUsed        int64
	MonthlyTrafficUsed int64
	MonthlyTrafficLim  int64
	NextTrafficResetAt *time.Time // datetime，按 DSN 的 loc=UTC 打 UTC 标签（与 PHP 读取一致）
	ExpiredAt          *time.Time
	Enabled            bool
}

// Plan 是 plans 表的一行（只取订阅需要的列）。
type Plan struct {
	ID               int64
	Type             string // period / total
	Months           int64
	IncludeLocal     bool
	ThirdPartySubIDs []int64

	// RegionIDs / RegionRestricted 是套餐允许的地区（#地区功能-15）。
	// RegionRestricted=false（region_ids 为 NULL / 空 / 脏数据）= 不限地区，与老套餐一致；
	// true 时订阅只输出「有效地区命中」的入站（解析口径见 internal/planregion.Parse）。
	RegionIDs        []int64
	RegionRestricted bool
	// RegionStrict 是「这批分组里有没有开严格模式」（regions.strict=1）。
	// true 时入站级过滤也收紧：有效地区为 NULL 的入站不再放行 —— 与
	// planregion.InboundNodeFilter 的 SQL 分支同口径，缺了它会出现「节点被 SQL 筛掉、
	// 同机未归组入站照样输出」的两套标准。
	RegionStrict bool
}

// IsPeriod 对应 Plan::isPeriod()。
func (p *Plan) IsPeriod() bool { return p != nil && p.Type == "period" }

// IncludesLocal 对应 Plan::includesLocal()：老套餐默认 true。
func (p *Plan) IncludesLocal() bool { return p == nil || p.IncludeLocal }

// Node 是 nodes 表的一行。Password/APIKey 是**已解密**的明文
// （PHP 侧由 Eloquent accessor 解密；Go 侧由 repository 用 crypto 解密）。
type Node struct {
	ID                int64
	Name              string
	Host              string
	Port              int64
	Scheme            string
	WebBasePath       string
	Username          string
	Password          string
	APIKey            string
	Enabled           bool
	VerifySSL         bool
	Status            string
	DriverType        string
	DriverConfig      string // 原始 JSON 文本
	TrafficMultiplier *float64
	// RegionID 是节点地区归属（#地区功能-15）；nil = 未归属（裸机，全量下发）。
	// 入站级分组下它只作为「入站没有自己地区时」的兜底（见 XrayInbound.RegionID）。
	RegionID *int64
	// DispatchMode 是旧的分发模式（full/group/inherit）。组级下发模型下只剩一个兼容用途：
	// 显式 'full' 仍按「全量下发」处理（见句组 groupdispatch.Scope.NodeAllowed），其余值不再有意义。
	DispatchMode string
}

// IsXray 对应 Node::isXray()。
func (n Node) IsXray() bool {
	if n.DriverType == "" {
		return false
	}
	return n.DriverType == "xray"
}

// XrayInbound 是 xray_inbounds 表的一行。
type XrayInbound struct {
	ID     int64
	NodeID int64
	// RegionID 是入站自己的地区归属（#入站级分组）；nil = 跟随节点地区。
	// 有效地区 = COALESCE(inbound.RegionID, node.RegionID)，口径见 service.go 的 effectiveRegion。
	RegionID *int64
	Tag      string
	Remark   string
	Protocol string
	Port     int64
	Listen   string // 绑定地址（DB 默认 0.0.0.0）；订阅按地址族选 host / host_v6
	// ClientHost 是「客户端连接地址」覆盖（CDN 域名 / 另一个地址）；
	// 非空时订阅链接的地址用它，端口仍用本入站端口。
	ClientHost     string
	// ClientPort 是「客户端连接端口」覆盖（入口网关映射端口 / CDN 前置端口）。
	// 0 = 用本入站 Port（老数据与升级前行为完全一致）；非 0 = 链接下发该端口，
	// 节点侧仍监听真实 Port。
	ClientPort     int64
	// ClientTargets 是下发客户端（issue #152）：["xray","clash","singbox"] 的子集。
	// **空 = 公共组 = 三个客户端都发**（老数据、未分组入站的行为完全不变）。
	ClientTargets  []string
	Settings       string // JSON 文本
	StreamSettings string // JSON 文本
	// SalamanderPassword 是 hysteria 入站的 salamander 混淆密码明文
	// （库里 salamander_password 是密文，由 XrayInbounds 解密后挂上来）。
	// 空 = 未启用混淆；解密失败也按空处理（不能因为密码坏掉丢掉整条链接）。
	SalamanderPassword string
	Enabled            bool
	Sort               int64
}

// ThirdPartySub 是 third_party_subs 表的一行。
type ThirdPartySub struct {
	ID          int64
	Enabled     bool
	CachedLinks string
}

// Repository 是订阅链路的数据来源。生产实现读 MySQL + 拉 3x-ui 面板；
// 测试实现直接给内存数据（golden 对拍用）。
type Repository interface {
	// SiteConfigs 返回全部 site_configs（key → value）。缺失的键由调用方按默认值处理。
	SiteConfigs(ctx context.Context) (map[string]string, error)

	// UserByToken 按 users.token 精确查询；不存在返回 (nil, nil)。
	UserByToken(ctx context.Context, token string) (*User, error)

	// PlanByID 按 plans.id 查询；不存在返回 (nil, nil)。
	PlanByID(ctx context.Context, id int64) (*Plan, error)

	// SubscribableNodes 返回「已启用 + 在线 + 有该协议入口」的节点（按 id 升序）。
	//
	// 对齐 SubscriptionService::getLinks() 的 where 子句：
	//   - 3x-ui 节点：node_inbounds 里存在 protocol 匹配的记录；
	//   - xray 节点：xray_inbounds 里存在 protocol 匹配且 enabled 的记录。
	//
	// userID 决定可见性（组级下发模型，与 nodeapi / handler/api 同语义，见 internal/groupdispatch）：
	//   裸机全量、默认组(组内跟随)自动可用、严格组按套餐勾选（整组/整台/单入站）。
	SubscribableNodes(ctx context.Context, protocol string, userID uint64) ([]Node, error)

	// GroupDispatchContext 返回该用户的组级勾选范围 + 地区严格表（订阅逐入站过滤用）。
	GroupDispatchContext(ctx context.Context, userID uint64) (*groupdispatch.Scope, map[int64]bool, error)

	// NodeInboundIDs 返回该节点上协议匹配的 3x-ui 入站 id（按 id 升序）。
	NodeInboundIDs(ctx context.Context, nodeID int64, protocol string) ([]int64, error)

	// XrayInbounds 返回该节点启用的入站（按 sort、id 升序），对齐 XrayInbound::enabledFor()。
	XrayInbounds(ctx context.Context, nodeID int64) ([]XrayInbound, error)

	// ThirdPartySubs 按 id 升序返回给定 id 中「已启用」的第三方订阅。
	ThirdPartySubs(ctx context.Context, ids []int64) ([]ThirdPartySub, error)

	// HasEnabledOnlineXrayNodeWithoutHost 对应 generate() 里的诊断查询：
	// 是否存在「已启用 + 在线 + driver_type=xray + host 为空」的节点。
	HasEnabledOnlineXrayNodeWithoutHost(ctx context.Context) (bool, error)

	// PanelLinks 取 3x-ui 节点上该 email 的全部分享链接（GET /panel/api/clients/links/{email}）。
	// 返回原始链接（未过滤、未去重），由服务层按 filterNodeLinks() 的口径处理。
	PanelLinks(ctx context.Context, node Node, email string) ([]string, error)

	// PanelInbounds 取 3x-ui 节点的一次性全量入站列表（listInbounds），
	// 服务层用它做端口过滤（对齐 PHP 的「一次 listInbounds 拿端口」）。
	PanelInbounds(ctx context.Context, node Node) ([]PanelInbound, error)
}

// 兼容性：ensure we don't accidentally depend on encoding/json elsewhere.
var _ = json.Marshal
