package admin

// 管理端流量归档查询域（只读）：
//
//	GET /admin-api/traffic-archive?user_id=&node_id=&date_from=&date_to=&page=&per_page=
//
// 数据来自 user_traffic_daily_archive —— 删节点前由 DeleteNode 在同一事务里搬进去的
// 按天/按小时流量流水（归档表不带外键，节点/用户行删掉后行仍存活）。这是
// 「已用流量对不上」类纠纷的取证入口：用户说流量被重置了，管理员在这里按用户/节点/日期
// 把当时的流水查出来对账。
//
// data = {items, total, page, per_page}，按 date DESC, id DESC 排序（最近的流水在前）。
// 三个筛选都可省略；分页默认 1/50。本域不写数据。

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
)

// 归档查询的分页默认值与上限。
const (
	trafficArchivePerPage    = 50
	trafficArchiveMaxPerPage = 200
)

// TrafficArchiveFilter 是归档查询的筛选条件（零值 = 不筛）。
type TrafficArchiveFilter struct {
	UserID *uint64
	NodeID *uint64
	// DateFrom / DateTo 是闭区间日期（YYYY-MM-DD），可只给一端。
	DateFrom string
	DateTo   string
}

// TrafficArchiveRow 是 user_traffic_daily_archive 的一行。
type TrafficArchiveRow struct {
	ID       uint64
	UserID   uint64
	UserName *string
	NodeID   uint64
	NodeName *string
	// Date 是 date 列原文（YYYY-MM-DD），不做时区换算。
	Date          string
	UpDelta       uint64
	DownDelta     uint64
	WeightedDelta uint64
	ArchivedAt    *time.Time
}

// TrafficArchiveStore 是归档查询域对数据库的全部依赖（SQL 见 traffic_archive_sqlstore.go）。
type TrafficArchiveStore interface {
	// ArchivePage 按筛选条件返回当前页归档行（date DESC, id DESC）与总数。
	ArchivePage(ctx context.Context, f TrafficArchiveFilter, page, perPage int64) ([]TrafficArchiveRow, int64, error)
}

// TrafficArchiveDeps 是归档查询域的依赖清单。
type TrafficArchiveDeps struct {
	Store TrafficArchiveStore
}

// TrafficArchiveDomain 是管理端归档查询的 HTTP 入口。
type TrafficArchiveDomain struct {
	store TrafficArchiveStore
}

// NewTrafficArchiveDomain 组装归档查询域。Store 为空直接 panic：取证入口不能静默降级。
func NewTrafficArchiveDomain(d TrafficArchiveDeps) *TrafficArchiveDomain {
	if d.Store == nil {
		panic("admin: TrafficArchiveStore 不能为空")
	}
	return &TrafficArchiveDomain{store: d.Store}
}

// Register 挂路由（调用方负责 /admin-api 前缀与 admin.auth 中间件）。
func (d *TrafficArchiveDomain) Register(r gin.IRouter) {
	r.GET("/traffic-archive", d.show)
}

// show 对齐 GET /admin-api/traffic-archive。
//
// 分页参数与其它列表同口径（page < 1 夹回 1，per_page 超上限夹回上限）；
// 页码越界不夹取，只回空 items（与返佣流水一致）。
func (d *TrafficArchiveDomain) show(c *gin.Context) {
	page, perPage := pageParams(c, trafficArchivePerPage, trafficArchiveMaxPerPage)
	// 筛选值沿用 queryString 的 filled() 口径：空白串视同没传。
	f := TrafficArchiveFilter{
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

	rows, total, err := d.store.ArchivePage(ctxOf(c), f, page, perPage)
	if err != nil {
		writeJSONStatus(c, phpEncode(jo("code", 500, "msg", "查询流量归档失败", "data", nil)), 500)
		return
	}
	items := make(jsArr, 0, len(rows))
	for i := range rows {
		items = append(items, presentTrafficArchive(&rows[i]))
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

// archiveDateParam 只接受 YYYY-MM-DD（date 列的闭区间比较）。
//
// 其它任何形状（"12-01"、"2026/12/01"、"abc"）一律视为没传：MySQL 对 DATE 列与
// 非法字符串比较会隐式转成 0000-00-00，悄悄把结果筛空，比报错更难排查。
func archiveDateParam(s *string) string {
	if s == nil {
		return ""
	}
	if _, err := time.Parse("2006-01-02", *s); err != nil {
		return ""
	}
	return *s
}

// presentTrafficArchive 输出归档一行（字段顺序固定，便于前端与文档对照）。
//
// 字节列是 bigint unsigned，直接按数字输出 —— 前端负责换算成可读单位。
// archived_at 走全仓统一的 dateTimeStr 口径（UTC，"2006-01-02 15:04:05"）。
func presentTrafficArchive(r *TrafficArchiveRow) *jsObj {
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
		"archived_at", nullableDateTime(r.ArchivedAt),
	)
}
