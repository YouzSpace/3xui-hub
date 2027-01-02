// Package userinspect 为本地 AI 巡查提供只读、以用户为中心的查询与 MCP 工具。
//
// 输出刻意不包含 password / token / uuid / access_tokens 等登录或订阅凭据；
// 所有查询只读，不需要也不接受任何写操作。
package userinspect

import (
	"time"
)

const (
	DefaultListLimit  = 20
	MaxListLimit      = 100
	DefaultAuditLimit = 100
	MaxAuditLimit     = 200
	DefaultDays       = 30
	MaxDays           = 30

	DefaultRiskLimit          = 20
	MaxRiskLimit              = 100
	DefaultTrafficDays        = 7
	MaxTrafficDays            = 30
	DefaultTrafficGroupBy     = "user"
	DefaultTrafficRankingSize = 10
	MaxTrafficRankingSize     = 100
)

// UserFilter 是用户搜索/分页条件。
type UserFilter struct {
	Query  string
	Limit  int
	Offset int
}

// UserPage 是用户搜索结果。
type UserPage struct {
	Total  int           `json:"total"`
	Limit  int           `json:"limit"`
	Offset int           `json:"offset"`
	Users  []UserSummary `json:"users"`
}

// UserSummary 是列表中的轻量用户摘要。
type UserSummary struct {
	ID                uint64     `json:"id"`
	Email             string     `json:"email"`
	Enabled           bool       `json:"enabled"`
	Deleted           bool       `json:"deleted"`
	PlanID            *uint64    `json:"plan_id"`
	PlanName          string     `json:"plan_name"`
	PlanType          string     `json:"plan_type"`
	TrafficUsedBytes  int64      `json:"traffic_used_bytes"`
	TrafficLimitBytes int64      `json:"traffic_limit_bytes"`
	MonthlyUsedBytes  int64      `json:"monthly_traffic_used_bytes"`
	MonthlyLimitBytes int64      `json:"monthly_traffic_limit_bytes"`
	BalanceCents      int64      `json:"balance_cents"`
	ExpiredAt         *time.Time `json:"expired_at"`
	TrafficDisabledAt *time.Time `json:"traffic_disabled_at"`
}

// Dossier 是单个用户的聚合档案（账户 / 套餐 / 余额 / 订单 / 节点 / 流量 / 设备 / 返佣）。
type Dossier struct {
	GeneratedAt    time.Time      `json:"generated_at"`
	Timezone       string         `json:"timezone"`
	RedactedFields []string       `json:"redacted_fields"`
	Account        Account        `json:"account"`
	Plan           *PlanInfo      `json:"plan"`
	Usage          Usage          `json:"usage"`
	Balance        BalanceInfo    `json:"balance"`
	Orders         OrdersInfo     `json:"orders"`
	Traffic        TrafficDetail  `json:"traffic"`
	AssignedNodes  []AssignedNode `json:"assigned_nodes"`
	Snapshots      []SnapshotInfo `json:"traffic_snapshots"`
	Devices        []DeviceInfo   `json:"devices"`
	Rebates        RebatesInfo    `json:"rebates"`
	Codes          []CodeInfo     `json:"owned_codes"`
	GiftcardsUsed  []GiftcardUse  `json:"giftcards_used"`
}

// Account 是 users 表的非凭据字段。
type Account struct {
	ID                   uint64     `json:"id"`
	Email                string     `json:"email"`
	Protocol             string     `json:"protocol"`
	Enabled              bool       `json:"enabled"`
	DispatchAll          bool       `json:"dispatch_all"`
	TrafficDisabledAt    *time.Time `json:"traffic_disabled_at"`
	UsedInviteCodeID     *uint64    `json:"used_invite_code_id"`
	InviteCodeUsedAt     *time.Time `json:"invite_code_used_at"`
	AppVersionCode       *int64     `json:"app_version_code"`
	AppVersionName       string     `json:"app_version_name"`
	AppVersionReportedAt *time.Time `json:"app_version_reported_at"`
	CreatedAt            *time.Time `json:"created_at"`
	UpdatedAt            *time.Time `json:"updated_at"`
	DeletedAt            *time.Time `json:"deleted_at"`
}

// PlanInfo 是当前套餐定义与用户侧有效期。
type PlanInfo struct {
	ID             uint64     `json:"id"`
	Name           string     `json:"name"`
	Type           string     `json:"type"`
	Months         *int64     `json:"months"`
	MonthlyTraffic *int64     `json:"monthly_traffic_bytes"`
	PeriodTraffic  *int64     `json:"period_traffic_bytes"`
	TotalTraffic   *int64     `json:"total_traffic_bytes"`
	IncludeLocal   bool       `json:"include_local"`
	IsActive       bool       `json:"is_active"`
	DeletedAt      *time.Time `json:"deleted_at"`
	ExpiredAt      *time.Time `json:"expired_at"`
	NextResetAt    *time.Time `json:"next_traffic_reset_at"`
}

// Usage 是当前套餐周期口径与近 30 天汇总。
type Usage struct {
	CycleKind           string  `json:"cycle_kind"`
	CycleUsedBytes      int64   `json:"cycle_used_bytes"`
	CycleLimitBytes     int64   `json:"cycle_limit_bytes"`
	CyclePercent        float64 `json:"cycle_percent"`
	CycleRemainingBytes int64   `json:"cycle_remaining_bytes"`
	ThirtyDayBytes      int64   `json:"thirty_day_weighted_bytes"`
	TotalUsedBytes      int64   `json:"traffic_used_bytes"`
	TotalLimitBytes     int64   `json:"traffic_limit_bytes"`
	MonthlyUsedBytes    int64   `json:"monthly_traffic_used_bytes"`
	MonthlyLimitBytes   int64   `json:"monthly_traffic_limit_bytes"`
}

// TrafficDetail 是固定窗口的每日与节点明细。
type TrafficDetail struct {
	From      string              `json:"from"`
	To        string              `json:"to"`
	DataStart *string             `json:"data_start"`
	Daily     []DailyUsage        `json:"daily"`
	Nodes     []NodeUsage         `json:"nodes"`
	Totals    trafficreportTotals `json:"totals"`
}

type trafficreportTotals struct {
	UpBytes       int64 `json:"up_bytes"`
	DownBytes     int64 `json:"down_bytes"`
	WeightedBytes int64 `json:"weighted_bytes"`
}

// DailyUsage 是补零后的单日流量。
type DailyUsage struct {
	Date          string `json:"date"`
	UpBytes       int64  `json:"up_bytes"`
	DownBytes     int64  `json:"down_bytes"`
	WeightedBytes int64  `json:"weighted_bytes"`
}

// NodeUsage 是节点排行项。
type NodeUsage struct {
	ID            uint64  `json:"id"`
	Name          string  `json:"name"`
	UpBytes       int64   `json:"up_bytes"`
	DownBytes     int64   `json:"down_bytes"`
	WeightedBytes int64   `json:"weighted_bytes"`
	Share         float64 `json:"share"`
	Deleted       bool    `json:"deleted"`
}

// BalanceInfo 是余额与最近流水。
type BalanceInfo struct {
	BalanceCents int64        `json:"balance_cents"`
	RecentLogs   []BalanceLog `json:"recent_logs"`
}

// BalanceLog 是 balance_logs 一行。
type BalanceLog struct {
	ID           uint64     `json:"id"`
	AmountCents  int64      `json:"amount_cents"`
	Type         string     `json:"type"`
	OrderID      *uint64    `json:"order_id"`
	BalanceAfter int64      `json:"balance_after_cents"`
	Note         string     `json:"note"`
	CreatedAt    *time.Time `json:"created_at"`
}

// OrdersInfo 是订单总数与最近订单。
type OrdersInfo struct {
	Total int           `json:"total"`
	Limit int           `json:"limit"`
	Items []OrderRecord `json:"items"`
}

// OrderRecord 是订单的非支付凭据字段。
type OrderRecord struct {
	ID        uint64     `json:"id"`
	OrderNo   string     `json:"order_no"`
	Type      string     `json:"type"`
	PlanID    *uint64    `json:"plan_id"`
	PlanName  string     `json:"plan_name"`
	Amount    string     `json:"amount"`
	Currency  string     `json:"currency"`
	Status    string     `json:"status"`
	PaidAt    *time.Time `json:"paid_at"`
	CreatedAt *time.Time `json:"created_at"`
}

// AssignedNode 是 user_nodes 绑定节点。
type AssignedNode struct {
	NodeID    uint64     `json:"node_id"`
	Name      string     `json:"name"`
	Status    string     `json:"status"`
	Enabled   bool       `json:"enabled"`
	DeletedAt *time.Time `json:"deleted_at"`
}

// SnapshotInfo 是 traffic_snapshots 的最近计数快照。
type SnapshotInfo struct {
	NodeID    uint64     `json:"node_id"`
	NodeName  string     `json:"node_name"`
	Upload    int64      `json:"upload"`
	Download  int64      `json:"download"`
	UpdatedAt *time.Time `json:"updated_at"`
}

// DeviceInfo 是订阅请求上报的设备。
type DeviceInfo struct {
	HWID         string     `json:"hwid"`
	OS           string     `json:"os"`
	DeviceModel  string     `json:"device_model"`
	RequestCount int64      `json:"request_count"`
	FirstSeenAt  *time.Time `json:"first_seen_at"`
	LastSeenAt   *time.Time `json:"last_seen_at"`
}

// RebatesInfo 是邀请返佣汇总与最近记录。
type RebatesInfo struct {
	AsInviterTotalCents int64          `json:"as_inviter_total_cents"`
	AsInviteeTotalCents int64          `json:"as_invitee_total_cents"`
	Recent              []RebateRecord `json:"recent"`
}

// RebateRecord 是返佣记录。
type RebateRecord struct {
	ID          uint64     `json:"id"`
	OrderNo     string     `json:"order_no"`
	AmountCents int64      `json:"amount_cents"`
	Rate        string     `json:"rate"`
	Side        string     `json:"side"`
	InviterID   uint64     `json:"inviter_id"`
	InviteeID   uint64     `json:"invitee_id"`
	CreatedAt   *time.Time `json:"created_at"`
}

// CodeInfo 是用户名下的邀请/兑换码。
type CodeInfo struct {
	ID        uint64     `json:"id"`
	Code      string     `json:"code"`
	Source    string     `json:"source"`
	Discount  string     `json:"discount"`
	Status    string     `json:"status"`
	MaxUses   int64      `json:"max_uses"`
	UsedCount int64      `json:"used_count"`
	ExpiresAt *time.Time `json:"expires_at"`
	Note      string     `json:"note"`
	CreatedAt *time.Time `json:"created_at"`
}

// GiftcardUse 是用户兑换过的礼品卡摘要（不输出卡密）。
type GiftcardUse struct {
	ID         uint64     `json:"id"`
	Name       string     `json:"name"`
	ValueCents int64      `json:"value_cents"`
	UsedAt     *time.Time `json:"used_at"`
}

// AuditQuery 是全量审查游标分页参数。
type AuditQuery struct {
	AfterID uint64
	Limit   int
}

// AuditPage 是一页全量审查结果；调用方用 next_cursor 继续直到 has_more=false。
type AuditPage struct {
	TotalUsers int            `json:"total_users"`
	Returned   int            `json:"returned"`
	NextCursor *uint64        `json:"next_cursor"`
	HasMore    bool           `json:"has_more"`
	Users      []AuditSummary `json:"users"`
	Timezone   string         `json:"timezone"`
	From       string         `json:"from"`
	To         string         `json:"to"`
}

// RiskUsersQuery 是按风险标记筛选用户的分页参数。
type RiskUsersQuery struct {
	Flag    string
	AfterID uint64
	Limit   int
}

// RiskUsersPage 是匹配某风险标记的用户 ID 页；Total 是全局匹配人数，不随游标变化。
type RiskUsersPage struct {
	Flag       string   `json:"flag"`
	Total      int      `json:"total"`
	UserIDs    []uint64 `json:"user_ids"`
	HasMore    bool     `json:"has_more"`
	NextCursor *uint64  `json:"next_cursor"`
}

// TrafficOverviewQuery 是全站流量总览的聚合参数。
type TrafficOverviewQuery struct {
	Days    int
	GroupBy string
	Limit   int
}

// DailyTrafficBytes 是补零后的全站单日计费流量。
type DailyTrafficBytes struct {
	Date  string `json:"date"`
	Bytes int64  `json:"bytes"`
}

// TrafficRankItem 是按用户或节点聚合的计费流量排行项（只含 ID 与字节数）。
type TrafficRankItem struct {
	ID    uint64 `json:"id"`
	Bytes int64  `json:"bytes"`
}

// TrafficOverviewPage 是时间窗口内全站计费流量总览。
type TrafficOverviewPage struct {
	Timezone   string              `json:"timezone"`
	From       string              `json:"from"`
	To         string              `json:"to"`
	TotalBytes int64               `json:"total_bytes"`
	Daily      []DailyTrafficBytes `json:"daily"`
	GroupBy    string              `json:"group_by"`
	Ranking    []TrafficRankItem   `json:"ranking"`
}

// AuditSummary 是全量审查的单用户概览与风险标记。
type AuditSummary struct {
	ID                uint64     `json:"id"`
	Email             string     `json:"email"`
	Enabled           bool       `json:"enabled"`
	Deleted           bool       `json:"deleted"`
	PlanID            *uint64    `json:"plan_id"`
	PlanName          string     `json:"plan_name"`
	PlanType          string     `json:"plan_type"`
	IncludeLocal      bool       `json:"include_local"`
	TrafficUsedBytes  int64      `json:"traffic_used_bytes"`
	TrafficLimitBytes int64      `json:"traffic_limit_bytes"`
	MonthlyUsedBytes  int64      `json:"monthly_traffic_used_bytes"`
	MonthlyLimitBytes int64      `json:"monthly_traffic_limit_bytes"`
	BalanceCents      int64      `json:"balance_cents"`
	ExpiredAt         *time.Time `json:"expired_at"`
	TrafficDisabledAt *time.Time `json:"traffic_disabled_at"`
	OrderCount        int64      `json:"order_count"`
	PaidAmount        string     `json:"paid_amount"`
	BoundNodeCount    int64      `json:"bound_node_count"`
	HistoryDays       int64      `json:"history_days"`
	HistoryBytes      int64      `json:"history_weighted_bytes"`
	LastTrafficDate   *string    `json:"last_traffic_date"`
	RiskFlags         []string   `json:"risk_flags"`
}
