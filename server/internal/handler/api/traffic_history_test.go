package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"controlhub-server/internal/trafficreport"

	"github.com/gin-gonic/gin"
)

type trafficPlanStore struct {
	Store
	plan    *Plan
	planErr error
}

func (s *trafficPlanStore) PlanByID(context.Context, uint64) (*Plan, error) {
	if s.planErr != nil {
		return nil, s.planErr
	}
	if s.plan == nil {
		return nil, sql.ErrNoRows
	}
	return s.plan, nil
}

type trafficHistoryFake struct {
	snapshot trafficreport.Snapshot
	err      error
	calls    int
	queries  []trafficreport.Query
}

func (s *trafficHistoryFake) Load(_ context.Context, q trafficreport.Query) (trafficreport.Snapshot, error) {
	s.calls++
	s.queries = append(s.queries, q)
	return s.snapshot, s.err
}

type trafficHistoryResponse struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

type trafficHistoryData struct {
	Timezone    string `json:"timezone"`
	UTCOffset   string `json:"utc_offset"`
	GeneratedAt string `json:"generated_at"`
	Range       struct {
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"range"`
	DataStart *string `json:"data_start"`
	Daily     []struct {
		Date          string `json:"date"`
		UpBytes       int64  `json:"up_bytes"`
		DownBytes     int64  `json:"down_bytes"`
		WeightedBytes int64  `json:"weighted_bytes"`
	} `json:"daily"`
	Nodes []struct {
		ID            uint64  `json:"id"`
		Name          string  `json:"name"`
		WeightedBytes int64   `json:"weighted_bytes"`
		Share         float64 `json:"share"`
		Deleted       bool    `json:"deleted"`
	} `json:"nodes"`
	Totals struct {
		UpBytes       int64 `json:"up_bytes"`
		DownBytes     int64 `json:"down_bytes"`
		WeightedBytes int64 `json:"weighted_bytes"`
	} `json:"totals"`
	Cycle struct {
		Kind       string  `json:"kind"`
		UsedBytes  int64   `json:"used_bytes"`
		LimitBytes int64   `json:"limit_bytes"`
		ResetAt    *string `json:"reset_at"`
	} `json:"cycle"`
}

func callTrafficHistory(t *testing.T, store Store, hist TrafficHistoryStore, user *User, target string) (*httptest.ResponseRecorder, trafficHistoryResponse) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	h := &Handler{
		store:          store,
		trafficHistory: hist,
		logger:         log.New(io.Discard, "", 0),
		now:            func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) },
	}
	engine := gin.New()
	engine.GET("/api/me/traffic-history", func(c *gin.Context) {
		c.Set(ctxUserKey, user)
		c.Next()
	}, h.handleMyTrafficHistory)

	if target == "" {
		target = "/api/me/traffic-history"
	}
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	var body trafficHistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是合法 JSON: %v（原始: %s）", err, rec.Body.String())
	}
	return rec, body
}

func decodeTrafficHistory(t *testing.T, body trafficHistoryResponse) trafficHistoryData {
	t.Helper()
	if body.Code != 0 || body.Msg != "ok" {
		t.Fatalf("响应 code=%d msg=%q，期望成功", body.Code, body.Msg)
	}
	var data trafficHistoryData
	if err := json.Unmarshal(body.Data, &data); err != nil {
		t.Fatalf("解析 data 失败: %v（原始: %s）", err, body.Data)
	}
	return data
}

func TestTrafficHistoryFillsThirtyDaysAndUsesWeightedTotals(t *testing.T) {
	t.Setenv("PANEL_BUSINESS_TIMEZONE", "")
	gb := int64(1 << 30)
	hist := &trafficHistoryFake{snapshot: trafficreport.Snapshot{
		Daily: []trafficreport.Daily{
			{Date: "2026-12-01", UpBytes: 1 * gb, DownBytes: 2 * gb, WeightedBytes: 3 * gb},
			{Date: "2026-12-30", UpBytes: 2 * gb, DownBytes: 3 * gb, WeightedBytes: 7 * gb},
		},
		Nodes: []trafficreport.Node{
			{ID: 8, Name: "HK-01", WeightedBytes: 7 * gb},
			{ID: 9, Name: "HK-02", WeightedBytes: 3 * gb, Deleted: true},
		},
		DataStart: stringPtr("2026-12-01"),
	}}
	user := &User{
		ID: 42, PlanID: sql.NullInt64{Int64: 7, Valid: true},
		MonthlyTrafficUsed: 99 * gb, MonthlyTrafficLimit: 100 * gb,
		NextTrafficResetAt: sql.NullTime{Time: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), Valid: true},
	}
	store := &trafficPlanStore{plan: &Plan{ID: 7, Type: "period", IncludeLocal: true}}

	rec, body := callTrafficHistory(t, store, hist, user, "/api/me/traffic-history?user_id=999")
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d", rec.Code)
	}
	data := decodeTrafficHistory(t, body)
	if len(hist.queries) != 1 || hist.queries[0].UserID != 42 {
		t.Fatalf("查询条件 = %+v，必须只使用当前登录用户 42", hist.queries)
	}
	if len(data.Daily) != 30 || data.Daily[0].Date != "2026-12-01" || data.Daily[29].Date != "2026-12-30" {
		t.Fatalf("daily 未固定补足 30 个自然日: len=%d", len(data.Daily))
	}
	if data.Daily[1].WeightedBytes != 0 {
		t.Fatalf("空日未补 0: %+v", data.Daily[1])
	}
	if data.Totals.WeightedBytes != 10*gb || data.Totals.UpBytes != 3*gb || data.Totals.DownBytes != 5*gb {
		t.Fatalf("合计口径错误: %+v", data.Totals)
	}
	if data.Timezone != "Asia/Shanghai" || data.UTCOffset != "+08:00" || data.Range.From != "2026-12-01" || data.Range.To != "2026-12-30" {
		t.Fatalf("时区/范围错误: tz=%s offset=%s range=%+v", data.Timezone, data.UTCOffset, data.Range)
	}
	if data.GeneratedAt != "2026-12-30T12:00:00Z" {
		t.Fatalf("generated_at = %s，数据库/接口时间戳必须为 UTC", data.GeneratedAt)
	}
	if data.DataStart == nil || *data.DataStart != "2026-12-01" {
		t.Fatalf("data_start = %v", data.DataStart)
	}
	if len(data.Nodes) != 2 || data.Nodes[0].Share != 0.7 || data.Nodes[1].Share != 0.3 || !data.Nodes[1].Deleted {
		t.Fatalf("节点排行/占比错误: %+v", data.Nodes)
	}
	if data.Cycle.Kind != "period" || data.Cycle.UsedBytes != 99*gb || data.Cycle.LimitBytes != 100*gb || data.Cycle.ResetAt == nil {
		t.Fatalf("套餐周期没有使用当前周期口径: %+v", data.Cycle)
	}
}

func TestTrafficHistoryRejectsThirdPartyPlan(t *testing.T) {
	hist := &trafficHistoryFake{}
	store := &trafficPlanStore{plan: &Plan{ID: 3, Type: "period", IncludeLocal: false}}
	user := &User{ID: 5, PlanID: sql.NullInt64{Int64: 3, Valid: true}}

	_, body := callTrafficHistory(t, store, hist, user, "")
	if body.Code != 403 {
		t.Fatalf("纯第三方套餐 code=%d，期望 403", body.Code)
	}
	if hist.calls != 0 {
		t.Fatalf("纯第三方套餐不应查询历史，实际调用 %d 次", hist.calls)
	}
}

func TestTrafficHistoryTotalPlanUsesTotalCycleAndHandlesZeroShare(t *testing.T) {
	t.Setenv("PANEL_BUSINESS_TIMEZONE", "")
	gb := int64(1 << 30)
	hist := &trafficHistoryFake{snapshot: trafficreport.Snapshot{Daily: []trafficreport.Daily{}, Nodes: []trafficreport.Node{}}}
	store := &trafficPlanStore{plan: &Plan{ID: 4, Type: "total", IncludeLocal: true}}
	user := &User{
		ID: 6, PlanID: sql.NullInt64{Int64: 4, Valid: true},
		TrafficUsed: 9 * gb, TrafficLimit: 20 * gb,
		MonthlyTrafficUsed: 100 * gb, MonthlyTrafficLimit: 200 * gb,
	}

	_, body := callTrafficHistory(t, store, hist, user, "")
	data := decodeTrafficHistory(t, body)
	if len(data.Daily) != 30 || len(data.Nodes) != 0 {
		t.Fatalf("空数据仍应返回 30 个日期和空节点数组: daily=%d nodes=%d", len(data.Daily), len(data.Nodes))
	}
	if data.Cycle.Kind != "total" || data.Cycle.UsedBytes != 9*gb || data.Cycle.LimitBytes != 20*gb || data.Cycle.ResetAt != nil {
		t.Fatalf("total 套餐周期口径错误: %+v", data.Cycle)
	}
	if string(body.Data) == "" || strings.Contains(string(body.Data), "NaN") || strings.Contains(string(body.Data), "Infinity") {
		t.Fatalf("零流量占比产生非法 JSON: %s", body.Data)
	}
}

func stringPtr(s string) *string { return &s }
