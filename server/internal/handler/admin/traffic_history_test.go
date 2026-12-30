package admin

// 30 天流量记录查询接口（GET /admin-api/traffic-history）的单测。
//
// 两层：
//   - stub store：钉住路径、筛选参数解析、输出字段名（updated_at 而不是旧归档的 archived_at）
//     与分页信封；
//   - 真库：筛选 SQL 语义（user_id / node_id / date 闭区间、组合条件、排序、分页、NULL 名称），
//     复用 region24 基建建独立库 ch_region27_*，自建自删。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// stubTrafficHistoryStore 是 TrafficHistoryStore 的内存实现，记下收到的筛选与分页。
type stubTrafficHistoryStore struct {
	rows  []TrafficHistoryRow
	total int64
	err   error

	gotFilter  TrafficHistoryFilter
	gotPage    int64
	gotPerPage int64
}

func (s *stubTrafficHistoryStore) HistoryPage(_ context.Context, f TrafficHistoryFilter, page, perPage int64) ([]TrafficHistoryRow, int64, error) {
	s.gotFilter, s.gotPage, s.gotPerPage = f, page, perPage
	if s.err != nil {
		return nil, 0, s.err
	}
	return s.rows, s.total, nil
}

// historyRow 是一行样例流量记录。
func historyRow(id uint64) TrafficHistoryRow {
	name := "user@example.com"
	node := "HK-1"
	at := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	return TrafficHistoryRow{
		ID: id, UserID: 7, UserName: &name, NodeID: 30, NodeName: &node,
		Date: "2026-12-11", UpDelta: 111, DownDelta: 222, WeightedDelta: 333, UpdatedAt: &at,
	}
}

// TestTrafficHistoryRouteAndShape 钉住路径、默认分页与字段名：路径写错前端就是 404，
// 字段名沿用旧归档的 archived_at 会让前端整列显示「—」。
func TestTrafficHistoryRouteAndShape(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &stubTrafficHistoryStore{rows: []TrafficHistoryRow{historyRow(5)}, total: 1}
	engine := gin.New()
	NewTrafficHistoryDomain(TrafficHistoryDeps{Store: store}).Register(engine.Group("/admin-api"))

	registered := map[string]bool{}
	for _, r := range engine.Routes() {
		registered[r.Method+" "+r.Path] = true
	}
	if !registered["GET /admin-api/traffic-history"] {
		t.Fatalf("路由缺失: GET /admin-api/traffic-history（已注册: %v）", registered)
	}

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin-api/traffic-history", nil))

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
				UpdatedAt     *string `json:"updated_at"`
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
	// 新接口不再输出旧归档字段名。
	if strings.Contains(rec.Body.String(), "archived_at") {
		t.Fatalf("30 天流量记录不该出现 archived_at: %s", rec.Body.String())
	}
	// 不传分页参数 → 默认 1/50。
	if store.gotPage != 1 || store.gotPerPage != trafficHistoryPerPage {
		t.Fatalf("默认分页 = %d/%d，期望 1/%d", store.gotPage, store.gotPerPage, trafficHistoryPerPage)
	}
	if body.Data.Total != 1 || body.Data.Page != 1 || body.Data.PerPage != trafficHistoryPerPage || len(body.Data.Items) != 1 {
		t.Fatalf("分页字段不对: %+v", body.Data)
	}
	row := body.Data.Items[0]
	if row.ID != 5 || row.UserID != 7 || row.UserName == nil || *row.UserName != "user@example.com" ||
		row.NodeID != 30 || row.NodeName == nil || *row.NodeName != "HK-1" ||
		row.Date != "2026-12-11" || row.UpDelta != 111 || row.DownDelta != 222 ||
		row.WeightedDelta != 333 || row.UpdatedAt == nil || *row.UpdatedAt != "2026-12-12 08:00:00" {
		t.Fatalf("行字段不对: %+v", row)
	}
}

// TestTrafficHistoryParsesFilters 验证三个筛选与分页都要原样传到 store；非法 id / 非法日期 /
// 非法分页被忽略或夹回。
func TestTrafficHistoryParsesFilters(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &stubTrafficHistoryStore{}
	engine := gin.New()
	NewTrafficHistoryDomain(TrafficHistoryDeps{Store: store}).Register(engine.Group("/admin-api"))

	do := func(query string) {
		engine.ServeHTTP(httptest.NewRecorder(),
			httptest.NewRequest(http.MethodGet, "/admin-api/traffic-history"+query, nil))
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
	if store.gotPerPage != trafficHistoryMaxPerPage {
		t.Fatalf("per_page = %d，期望夹回上限 %d", store.gotPerPage, trafficHistoryMaxPerPage)
	}
}

// TestTrafficHistoryStoreError 验证查询失败回 500 且不带敏感 SQL 细节。
func TestTrafficHistoryStoreError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &stubTrafficHistoryStore{err: context.DeadlineExceeded}
	engine := gin.New()
	NewTrafficHistoryDomain(TrafficHistoryDeps{Store: store}).Register(engine.Group("/admin-api"))

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin-api/traffic-history", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("HTTP 状态 = %d，期望 500", rec.Code)
	}
	var body struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是合法 JSON: %v（body=%s）", err, rec.Body.String())
	}
	if body.Code != 500 || body.Msg != "查询流量记录失败" {
		t.Fatalf("错误信封不对: %+v", body)
	}
	if strings.Contains(rec.Body.String(), "context deadline") {
		t.Fatalf("响应不该泄露底层错误: %s", rec.Body.String())
	}
}

// region27HistoryDDL 只建 30 天流量记录表（查询域只读这一张表，不依赖其它表）。
var region27HistoryDDL = []string{
	`CREATE TABLE user_traffic_daily_history (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		user_id bigint unsigned NOT NULL,
		node_id bigint unsigned NOT NULL,
		user_name varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
		node_name varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
		date date NOT NULL,
		up_delta bigint unsigned NOT NULL DEFAULT 0,
		down_delta bigint unsigned NOT NULL DEFAULT 0,
		weighted_delta bigint unsigned NOT NULL DEFAULT 0,
		created_at timestamp NOT NULL,
		updated_at timestamp NOT NULL,
		PRIMARY KEY (id),
		UNIQUE KEY uk_traffic_history_user_node_date (user_id, node_id, date),
		KEY idx_traffic_history_user_date (user_id, date),
		KEY idx_traffic_history_date (date)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
}

// historyIDs 取当前页流量记录的 id（按接口返回顺序），断言排序用。
func historyIDs(rows []TrafficHistoryRow) []uint64 {
	out := make([]uint64, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.ID)
	}
	return out
}

// TestRegion27HistoryQuerySQL 验证 30 天流量记录查询的真实 SQL 语义：
//   - user_id / node_id 各自筛、组合筛取交集；
//   - date 区间是闭区间，只给一端也能筛；
//   - 排序 date DESC, id DESC（同日多条按 id 倒序）；
//   - 分页 total 是筛选后的总数，越界页回空；
//   - user_name / node_name 为 NULL 时原样回 nil；updated_at 能读出。
//
// 变异测试锚点：把 trafficHistoryWhere 里任一条件去掉、或把 ORDER BY 改掉，对应用例变红。
func TestRegion27HistoryQuerySQL(t *testing.T) {
	db := newRegion24DBWithDDL(t, "ch_region27_history_query", region27HistoryDDL)
	store := NewTrafficHistorySQLStore(db)
	ctx := context.Background()

	seed := func(userID, nodeID uint64, userName, nodeName *string, date string, up, down, weighted uint64) {
		t.Helper()
		now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
		if _, err := db.Exec(
			"INSERT INTO user_traffic_daily_history "+
				"(user_id, node_id, user_name, node_name, date, up_delta, down_delta, weighted_delta, created_at, updated_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			userID, nodeID, userName, nodeName, date, up, down, weighted, now, now); err != nil {
			t.Fatalf("铺流量记录失败: %v", err)
		}
	}
	str := func(v string) *string { return &v }

	// id 自增即插入顺序；date 故意与 id 不同序，才能分清按哪个排。
	seed(7, 30, str("u7"), str("HK-1"), "2026-12-10", 10, 20, 100) // id 1
	seed(8, 30, str("u8"), str("HK-1"), "2026-12-11", 11, 21, 200) // id 2
	seed(7, 31, str("u7"), str("JP-2"), "2026-12-12", 12, 22, 300) // id 3
	seed(7, 30, str("u7"), str("HK-1"), "2026-12-12", 13, 23, 400) // id 4
	seed(9, 32, nil, nil, "2026-12-09", 14, 24, 500)               // id 5

	idp := func(v uint64) *uint64 { return &v }
	eq := func(name string, got, want []uint64) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: 行 = %v，期望 %v", name, got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%s: 行 = %v，期望 %v", name, got, want)
			}
		}
	}

	// 不筛：全部 5 行，date DESC, id DESC。
	rows, total, err := store.HistoryPage(ctx, TrafficHistoryFilter{}, 1, 50)
	if err != nil {
		t.Fatalf("查询流量记录失败: %v", err)
	}
	if total != 5 {
		t.Fatalf("total = %d，期望 5", total)
	}
	eq("全量排序", historyIDs(rows), []uint64{4, 3, 2, 1, 5})

	// 按用户筛。
	rows, total, err = store.HistoryPage(ctx, TrafficHistoryFilter{UserID: idp(7)}, 1, 50)
	if err != nil || total != 3 {
		t.Fatalf("user_id=7: total = %d err = %v，期望 3", total, err)
	}
	eq("user_id=7", historyIDs(rows), []uint64{4, 3, 1})

	// 按节点筛。
	rows, total, err = store.HistoryPage(ctx, TrafficHistoryFilter{NodeID: idp(30)}, 1, 50)
	if err != nil || total != 3 {
		t.Fatalf("node_id=30: total = %d err = %v，期望 3", total, err)
	}
	eq("node_id=30", historyIDs(rows), []uint64{4, 2, 1})

	// 用户 + 节点取交集。
	rows, total, err = store.HistoryPage(ctx, TrafficHistoryFilter{UserID: idp(7), NodeID: idp(30)}, 1, 50)
	if err != nil || total != 2 {
		t.Fatalf("user_id=7+node_id=30: total = %d err = %v，期望 2", total, err)
	}
	eq("user+node", historyIDs(rows), []uint64{4, 1})

	// 日期闭区间：两端都含。
	rows, total, err = store.HistoryPage(ctx, TrafficHistoryFilter{DateFrom: "2026-12-10", DateTo: "2026-12-11"}, 1, 50)
	if err != nil || total != 2 {
		t.Fatalf("date 12-10..12-11: total = %d err = %v，期望 2", total, err)
	}
	eq("日期闭区间", historyIDs(rows), []uint64{2, 1})

	// 只给起点 / 只给终点。
	if _, total, err = store.HistoryPage(ctx, TrafficHistoryFilter{DateFrom: "2026-12-12"}, 1, 50); err != nil || total != 2 {
		t.Fatalf("date_from=12-12: total = %d err = %v，期望 2", total, err)
	}
	if _, total, err = store.HistoryPage(ctx, TrafficHistoryFilter{DateTo: "2026-12-09"}, 1, 50); err != nil || total != 1 {
		t.Fatalf("date_to=12-09: total = %d err = %v，期望 1", total, err)
	}

	// 行字段原样读出；名字为 NULL 的行回 nil，updated_at 能读出且 date 不做时区换算。
	rows, _, err = store.HistoryPage(ctx, TrafficHistoryFilter{NodeID: idp(32)}, 1, 50)
	if err != nil || len(rows) != 1 {
		t.Fatalf("node_id=32: rows = %d err = %v", len(rows), err)
	}
	r := rows[0]
	if r.UserID != 9 || r.UserName != nil || r.NodeName != nil ||
		r.Date != "2026-12-09" || r.UpDelta != 14 || r.DownDelta != 24 || r.WeightedDelta != 500 ||
		r.UpdatedAt == nil || !r.UpdatedAt.Equal(time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("行字段不对: %+v", r)
	}

	// 分页：每页 2 条共 3 页；越界页回空但 total 仍是筛选后的总数。
	rows, total, err = store.HistoryPage(ctx, TrafficHistoryFilter{UserID: idp(7)}, 2, 2)
	if err != nil || total != 3 || len(rows) != 1 {
		t.Fatalf("第 2 页: total = %d rows = %d err = %v，期望 total 3、1 行", total, len(rows), err)
	}
	eq("第 2 页", historyIDs(rows), []uint64{1})
	rows, total, err = store.HistoryPage(ctx, TrafficHistoryFilter{UserID: idp(7)}, 9, 2)
	if err != nil || total != 3 || len(rows) != 0 {
		t.Fatalf("越界页: total = %d rows = %d err = %v，期望 total 3、0 行", total, len(rows), err)
	}

	// 无匹配行：total 0、返回空切片而不是 nil。
	rows, total, err = store.HistoryPage(ctx, TrafficHistoryFilter{UserID: idp(999)}, 1, 50)
	if err != nil || total != 0 || rows == nil || len(rows) != 0 {
		t.Fatalf("无匹配: total = %d rows = %v err = %v，期望 total 0、空切片", total, rows, err)
	}
}
