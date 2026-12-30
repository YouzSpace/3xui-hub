package api

import (
	"context"
	"time"

	"controlhub-server/internal/trafficday"
	"controlhub-server/internal/trafficreport"

	"github.com/gin-gonic/gin"
)

// TrafficHistoryStore 是用户流量详情的只读查询接缝。
type TrafficHistoryStore interface {
	Load(ctx context.Context, q trafficreport.Query) (trafficreport.Snapshot, error)
}

// handleMyTrafficHistory 返回当前登录用户最近 30 个业务日的流量明细。
//
// 用户 ID 只取鉴权中间件注入的 currentUser，绝不读取查询参数里的 user_id。
func (h *Handler) handleMyTrafficHistory(c *gin.Context) {
	u := currentUser(c)
	if u == nil {
		fail(c, "未认证", 401)
		return
	}

	ctx := c.Request.Context()
	now := h.now()
	loc := trafficday.Location()
	from, to, dates := trafficday.Window(now, loc, trafficday.WindowDays)

	var plan *Plan
	if u.PlanID.Valid && u.PlanID.Int64 > 0 {
		p, err := h.store.PlanByID(ctx, uint64(u.PlanID.Int64))
		if err != nil && !IsNoRows(err) {
			h.logger.Printf("/api/me/traffic-history 查询套餐失败: %v", err)
			fail(c, "服务器错误", 500)
			return
		}
		plan = p
	}
	if plan != nil && !plan.IncludeLocal {
		fail(c, "当前套餐仅含第三方线路，暂无本地流量记录", 403)
		return
	}
	if h.trafficHistory == nil {
		h.logger.Printf("/api/me/traffic-history 数据源未初始化")
		fail(c, "服务器错误", 500)
		return
	}

	snapshot, err := h.trafficHistory.Load(ctx, trafficreport.Query{
		UserID: u.ID,
		From:   from,
		To:     to,
	})
	if err != nil {
		h.logger.Printf("/api/me/traffic-history 查询失败 user=%d: %v", u.ID, err)
		fail(c, "服务器错误", 500)
		return
	}

	byDate := make(map[string]trafficreport.Daily, len(snapshot.Daily))
	for _, item := range snapshot.Daily {
		byDate[item.Date] = item
	}
	var totalUp, totalDown, totalWeighted int64
	daily := make(jsArr, 0, len(dates))
	for _, date := range dates {
		item := byDate[date]
		totalUp += item.UpBytes
		totalDown += item.DownBytes
		totalWeighted += item.WeightedBytes
		daily = append(daily, jo(
			"date", date,
			"up_bytes", item.UpBytes,
			"down_bytes", item.DownBytes,
			"weighted_bytes", item.WeightedBytes,
		))
	}

	nodes := make(jsArr, 0, len(snapshot.Nodes))
	for _, node := range snapshot.Nodes {
		share := 0.0
		if totalWeighted > 0 {
			share = float64(node.WeightedBytes) / float64(totalWeighted)
		}
		nodes = append(nodes, jo(
			"id", node.ID,
			"name", node.Name,
			"up_bytes", node.UpBytes,
			"down_bytes", node.DownBytes,
			"weighted_bytes", node.WeightedBytes,
			"share", share,
			"deleted", node.Deleted,
		))
	}

	cycle := jo(
		"kind", "none",
		"used_bytes", int64(0),
		"limit_bytes", int64(0),
		"reset_at", nil,
	)
	if plan != nil {
		switch plan.Type {
		case "period":
			cycle.put("kind", "period").put("used_bytes", u.MonthlyTrafficUsed).
				put("limit_bytes", u.MonthlyTrafficLimit)
			if u.NextTrafficResetAt.Valid {
				cycle.put("reset_at", isoTime(u.NextTrafficResetAt.Time))
			}
		case "total":
			cycle.put("kind", "total").put("used_bytes", u.TrafficUsed).
				put("limit_bytes", u.TrafficLimit)
		}
	}

	var dataStart any
	if snapshot.DataStart != nil {
		dataStart = *snapshot.DataStart
	}
	success(c, jo(
		"timezone", loc.String(),
		"utc_offset", now.In(loc).Format("-07:00"),
		"generated_at", now.UTC().Format(time.RFC3339),
		"range", jo("from", from, "to", to),
		"data_start", dataStart,
		"daily", daily,
		"nodes", nodes,
		"totals", jo(
			"up_bytes", totalUp,
			"down_bytes", totalDown,
			"weighted_bytes", totalWeighted,
		),
		"cycle", cycle,
	))
}
