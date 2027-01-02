package admin

// 管理端 30 天流量记录查询域（只读）：
//
//	GET /admin-api/traffic-history?user_id=&node_id=&date_from=&date_to=&page=&per_page=
//
// 数据来自 user_traffic_daily_history —— 最近 30 个北京时间自然日的用户/节点日流量。
// 节点流量同步时实时累加，保留任务滚动清理；表内冗余 user_name / node_name 且无外键，
// 所以窗口内被删除节点或被删除用户的记录也能照常展示。
//
// 旧删节点取证归档仍保留在 user_traffic_daily_archive 与 GET /admin-api/traffic-archive，
// 本域只服务后台「流量记录」页，不写数据。
//
// data = {items, total, page, per_page}，按 date DESC, id DESC 排序（最近日期在前）。
// 三个筛选都可省略；分页默认 1/50、上限 200。

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	trafficHistoryPerPage    = 50
	trafficHistoryMaxPerPage = 200
)

// TrafficHistoryFilter 是 30 天流量记录的筛选条件（零值 = 不筛）。
type TrafficHistoryFilter struct {
	UserID *uint64
	NodeID *uint64
	// DateFrom / DateTo 是闭区间日期（YYYY-MM-DD），可只给一端。
	DateFrom string
	DateTo   string
}

// TrafficHistoryRow 是 user_traffic_daily_history 的一行。
type TrafficHistoryRow struct {
	ID       uint64
	UserID   uint64
	UserName *string
	NodeID   uint64
	NodeName *string
	// Date 是 date 列原文（YYYY-MM-DD，北京时间自然日），不做时区换算。
	Date          string
	UpDelta       uint64
	DownDelta     uint64
	WeightedDelta uint64
	UpdatedAt     *time.Time
}

// TrafficHistoryStore 是流量记录查询域对数据库的全部依赖（SQL 见 traffic_history_sqlstore.go）。
type TrafficHistoryStore interface {
	HistoryPage(ctx context.Context, f TrafficHistoryFilter, page, perPage int64) ([]TrafficHistoryRow, int64, error)
}

// TrafficHistoryDeps 是流量记录查询域的依赖清单。
type TrafficHistoryDeps struct {
	Store TrafficHistoryStore
}

// TrafficHistoryDomain 是管理端流量记录的 HTTP 入口。
type TrafficHistoryDomain struct {
	store TrafficHistoryStore
}

// NewTrafficHistoryDomain 组装流量记录查询域。Store 为空直接 panic：记录入口不能静默降级。
func NewTrafficHistoryDomain(d TrafficHistoryDeps) *TrafficHistoryDomain {
	if d.Store == nil {
		panic("admin: TrafficHistoryStore 不能为空")
	}
	return &TrafficHistoryDomain{store: d.Store}
}

// Register 挂路由（调用方负责 /admin-api 前缀与 admin.auth 中间件）。
func (d *TrafficHistoryDomain) Register(r gin.IRouter) {
	r.GET("/traffic-history", d.show)
}

// show 对齐 GET /admin-api/traffic-history。
func (d *TrafficHistoryDomain) show(c *gin.Context) {
	page, perPage := pageParams(c, trafficHistoryPerPage, trafficHistoryMaxPerPage)
	f := TrafficHistoryFilter{
		DateFrom: archiveDateParam(queryString(c, "date_from")),
		DateTo:   archiveDateParam(queryString(c, "date_to")),
	}
	if s := queryString(c, "user_id"); s != nil {
		if id, ok := parseUint(*s); ok {
			f.UserID = &id
		}
	}
	if s := queryString(c, "node_id"); s != nil {
		if id, ok := parseUint(*s); ok {
			f.NodeID = &id
		}
	}

	rows, total, err := d.store.HistoryPage(ctxOf(c), f, page, perPage)
	if err != nil {
		writeJSONStatus(c, phpEncode(jo("code", 500, "msg", "查询流量记录失败", "data", nil)), 500)
		return
	}
	items := make(jsArr, 0, len(rows))
	for i := range rows {
		items = append(items, presentTrafficHistory(&rows[i]))
	}
	writeJSON(c, phpEncode(jo(
		"code", 0,
		"msg", "ok",
		"data", jo(
			"items", items,
			"total", total,
			"page", page,
			"per_page", perPage,
		),
	)))
}

// presentTrafficHistory 输出流量记录一行（字段顺序固定，便于前端与文档对照）。
//
// 字节列是 bigint unsigned，直接按数字输出 —— 前端负责换算成可读单位。
// updated_at 走全仓统一的 dateTimeStr 口径（UTC，"2006-01-02 15:04:05"）。
func presentTrafficHistory(r *TrafficHistoryRow) *jsObj {
	return jo(
		"id", r.ID,
		"user_id", r.UserID,
		"user_name", nullableStr(r.UserName),
		"node_id", r.NodeID,
		"node_name", nullableStr(r.NodeName),
		"date", r.Date,
		"up_delta", r.UpDelta,
		"down_delta", r.DownDelta,
		"weighted_delta", r.WeightedDelta,
		"updated_at", nullableDateTime(r.UpdatedAt),
	)
}
