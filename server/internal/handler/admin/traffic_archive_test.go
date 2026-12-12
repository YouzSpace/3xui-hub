package admin

// 流量归档查询接口（GET /admin-api/traffic-archive）的单测。
//
// 两层：
//   - stub store：钉住路径、筛选参数的解析、输出字段名与分页信封（前端契约，不能悄悄改）；
//   - 真库：筛选 SQL 的语义（user_id / node_id / date 闭区间、组合条件、排序、分页）
//     打桩证明不了，复用 region24 基建建独立库 ch_region26_*，自建自删。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// stubTrafficArchiveStore 是 TrafficArchiveStore 的内存实现，记下收到的筛选与分页。
type stubTrafficArchiveStore struct {
	rows  []TrafficArchiveRow
	total int64

	gotFilter  TrafficArchiveFilter
	gotPage    int64
	gotPerPage int64
}

func (s *stubTrafficArchiveStore) ArchivePage(_ context.Context, f TrafficArchiveFilter, page, perPage int64) ([]TrafficArchiveRow, int64, error) {
	s.gotFilter, s.gotPage, s.gotPerPage = f, page, perPage
	return s.rows, s.total, nil
}

// archiveRow 是一行样例归档。
func archiveRow(id uint64) TrafficArchiveRow {
	name := "user@example.com"
	node := "HK-1"
	at := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	return TrafficArchiveRow{
		ID: id, UserID: 7, UserName: &name, NodeID: 30, NodeName: &node,
		Date: "2026-12-11", UpDelta: 111, DownDelta: 222, WeightedDelta: 333, ArchivedAt: &at,
	}
}

// TestTrafficArchiveRouteAndShape 钉住路径、默认分页与字段名：路径写错前端就是 404。
func TestTrafficArchiveRouteAndShape(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &stubTrafficArchiveStore{rows: []TrafficArchiveRow{archiveRow(5)}, total: 1}
	engine := gin.New()
	NewTrafficArchiveDomain(TrafficArchiveDeps{Store: store}).Register(engine.Group("/admin-api"))

	registered := map[string]bool{}
	for _, r := range engine.Routes() {
		registered[r.Method+" "+r.Path] = true
	}
	if !registered["GET /admin-api/traffic-archive"] {
		t.Fatalf("路由缺失: GET /admin-api/traffic-archive（已注册: %v）", registered)
	}

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin-api/traffic-archive", nil))

	var body struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Items []struct {
				ID            uint64  `json:"id"`
				UserID        uint64  `json:"user_id"`
				UserName      *string `json:"user_name"`
				NodeID        uint64  `json:"node_id"`
				NodeName      *string `json:"node_name"`
				Date          string  `json:"date"`
				UpDelta       uint64  `json:"up_delta"`
				DownDelta     uint64  `json:"down_delta"`
				WeightedDelta uint64  `json:"weighted_delta"`
				ArchivedAt    *string `json:"archived_at"`
			} `json:"items"`
			Total   int64 `json:"total"`
			Page    int64 `json:"page"`
			PerPage int64 `json:"per_page"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是合法 JSON: %v（body=%s）", err, rec.Body.String())
	}
	if body.Code != 0 {
		t.Fatalf("code = %d, 期望 0（body=%s）", body.Code, rec.Body.String())
	}
	// 不传分页参数 → 默认 1/50。
	if store.gotPage != 1 || store.gotPerPage != trafficArchivePerPage {
		t.Fatalf("默认分页 = %d/%d，期望 1/%d", store.gotPage, store.gotPerPage, trafficArchivePerPage)
	}
	if body.Data.Total != 1 || body.Data.Page != 1 || body.Data.PerPage != trafficArchivePerPage || len(body.Data.Items) != 1 {
		t.Fatalf("分页字段不对: %+v", body.Data)
	}
	row := body.Data.Items[0]
	if row.ID != 5 || row.UserID != 7 || row.UserName == nil || *row.UserName != "user@example.com" ||
		row.NodeID != 30 || row.NodeName == nil || *row.NodeName != "HK-1" ||
		row.Date != "2026-12-11" || row.UpDelta != 111 || row.DownDelta != 222 ||
		row.WeightedDelta != 333 || row.ArchivedAt == nil || *row.ArchivedAt != "2026-12-12 08:00:00" {
		t.Fatalf("行字段不对: %+v", row)
	}
}

// TestTrafficArchiveParsesFilters 验证三个筛选与分页都要原样传到 store；非法 id / 非法日期 /
// 非法分页被忽略或夹回。
func TestTrafficArchiveParsesFilters(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &stubTrafficArchiveStore{}
	engine := gin.New()
	NewTrafficArchiveDomain(TrafficArchiveDeps{Store: store}).Register(engine.Group("/admin-api"))

	do := func(query string) {
		engine.ServeHTTP(httptest.NewRecorder(),
			httptest.NewRequest(http.MethodGet, "/admin-api/traffic-archive"+query, nil))
	}

	do("?user_id=7&node_id=30&date_from=2026-12-01&date_to=2026-12-12&page=3&per_page=20")
	if store.gotFilter.UserID == nil || *store.gotFilter.UserID != 7 {
		t.Fatalf("user_id 没传到 store: %+v", store.gotFilter)
	}
	if store.gotFilter.NodeID == nil || *store.gotFilter.NodeID != 30 {
		t.Fatalf("node_id 没传到 store: %+v", store.gotFilter)
	}
	if store.gotFilter.DateFrom != "2026-12-01" || store.gotFilter.DateTo != "2026-12-12" {
		t.Fatalf("日期筛选不对: %+v", store.gotFilter)
	}
	if store.gotPage != 3 || store.gotPerPage != 20 {
		t.Fatalf("分页 = %d/%d，期望 3/20", store.gotPage, store.gotPerPage)
	}

	// 非法日期（非 YYYY-MM-DD）视同没传：MySQL 对 DATE 与非法字符串比较会隐式转
	// 0000-00-00，悄悄把结果筛空。
	do("?date_from=12-01&date_to=2026/12/12")
	if store.gotFilter.DateFrom != "" || store.gotFilter.DateTo != "" {
		t.Fatalf("非法日期不该进筛选条件: %+v", store.gotFilter)
	}

	// 非法 user_id（非数字 / 0）不筛选；per_page 超上限夹回上限。
	do("?user_id=abc&node_id=0&per_page=99999")
	if store.gotFilter.UserID != nil || store.gotFilter.NodeID != nil {
		t.Fatalf("非法 id 不该变成筛选条件: %+v", store.gotFilter)
	}
	if store.gotPerPage != trafficArchiveMaxPerPage {
		t.Fatalf("per_page = %d，期望夹回上限 %d", store.gotPerPage, trafficArchiveMaxPerPage)
	}
}
