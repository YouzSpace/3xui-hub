package userinspect

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestAuditRiskFlagsExpiryBoundary(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time {
		v := now.Add(d)
		return &v
	}
	cases := []struct {
		name string
		item AuditSummary
		want []string
	}{
		{
			name: "已过期不再标 72h 内到期",
			item: AuditSummary{Enabled: true, PlanType: "period", ExpiredAt: at(-time.Hour)},
			want: []string{"expired"},
		},
		{
			name: "恰好到期时刻",
			item: AuditSummary{Enabled: true, PlanType: "period", ExpiredAt: at(0)},
			want: []string{"expired"},
		},
		{
			name: "72h 内到期",
			item: AuditSummary{Enabled: true, PlanType: "period", ExpiredAt: at(time.Hour)},
			want: []string{"expiring_within_72h"},
		},
		{
			name: "恰好 72h 边界仍算临期",
			item: AuditSummary{Enabled: true, PlanType: "period", ExpiredAt: at(72 * time.Hour)},
			want: []string{"expiring_within_72h"},
		},
		{
			name: "超过 72h 不标",
			item: AuditSummary{Enabled: true, PlanType: "period", ExpiredAt: at(72*time.Hour + time.Second)},
			want: []string{},
		},
		{
			name: "非 period 套餐不标临期",
			item: AuditSummary{Enabled: true, PlanType: "total", ExpiredAt: at(time.Hour)},
			want: []string{},
		},
	}
	for _, tc := range cases {
		planID := uint64(1)
		tc.item.PlanID, tc.item.PlanName, tc.item.IncludeLocal = &planID, "test", true
		got := auditRiskFlags(&tc.item, now)
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestRiskUsersFlagEnumMatchesAuditRiskFlags(t *testing.T) {
	want := []string{
		"soft_deleted", "disabled", "traffic_disabled", "no_plan", "plan_missing",
		"third_party_only", "expired", "monthly_quota_reached", "total_quota_reached",
		"negative_balance", "expiring_within_72h",
	}
	got := riskAuditFlags()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("risk flag 枚举不对: %v", got)
	}
	now := time.Now()
	planID := uint64(9)
	soon := now.Add(time.Hour)
	past := now.Add(-time.Hour)
	summaries := []AuditSummary{
		{
			Enabled: false, Deleted: true, PlanID: nil, TrafficDisabledAt: &soon,
			TrafficUsedBytes: 10, TrafficLimitBytes: 10, BalanceCents: -1,
		},
		{
			Enabled: true, PlanID: &planID, PlanName: "", IncludeLocal: false,
			PlanType: "period", MonthlyUsedBytes: 10, MonthlyLimitBytes: 10, ExpiredAt: &soon,
		},
		{Enabled: true, PlanID: &planID, PlanName: "p", PlanType: "period", ExpiredAt: &past},
	}
	emitted := map[string]bool{}
	for i := range summaries {
		flags := auditRiskFlags(&summaries[i], now)
		if len(flags) == 0 {
			t.Fatalf("样本 %d 未产出风险标记", i)
		}
		for _, f := range flags {
			if !isValidRiskFlag(f) {
				t.Errorf("auditRiskFlags 产出未入枚举的标记 %q", f)
			}
			emitted[f] = true
		}
	}
	for _, f := range got {
		if !emitted[f] {
			t.Errorf("枚举标记 %q 未被任何样本产出", f)
		}
	}
}

func TestTrafficOverviewDecodeValidation(t *testing.T) {
	ok := []struct {
		raw  string
		want TrafficOverviewQuery
	}{
		{`{}`, TrafficOverviewQuery{Days: DefaultTrafficDays, GroupBy: "user", Limit: DefaultTrafficRankingSize}},
		{`{"days":1,"group_by":"node","limit":1}`, TrafficOverviewQuery{Days: 1, GroupBy: "node", Limit: 1}},
		{`{"days":30,"group_by":"user","limit":100}`, TrafficOverviewQuery{Days: 30, GroupBy: "user", Limit: 100}},
	}
	for _, tc := range ok {
		got, rpcErr := decodeTrafficOverviewArgs(json.RawMessage(tc.raw))
		if rpcErr != nil || got != tc.want {
			t.Errorf("raw=%s got=%+v err=%v", tc.raw, got, rpcErr)
		}
	}
	bad := []string{
		`{"days":0}`, `{"days":31}`, `{"days":null}`, `{"days":"7"}`,
		`{"group_by":"email"}`, `{"group_by":""}`, `{"group_by":1}`,
		`{"limit":0}`, `{"limit":101}`, `{"limit":"10"}`, `{"nope":1}`, `null`, `[]`,
	}
	for _, raw := range bad {
		if _, rpcErr := decodeTrafficOverviewArgs(json.RawMessage(raw)); rpcErr == nil || rpcErr.Code != -32602 {
			t.Errorf("raw=%s 应拒绝: %v", raw, rpcErr)
		}
	}
}

func TestRiskUsersDecodeValidation(t *testing.T) {
	got, rpcErr := decodeRiskUsersArgs(json.RawMessage(`{"flag":"expired"}`))
	if rpcErr != nil || got.Flag != "expired" || got.AfterID != 0 || got.Limit != DefaultRiskLimit {
		t.Fatalf("默认值不对: %+v %v", got, rpcErr)
	}
	got, rpcErr = decodeRiskUsersArgs(json.RawMessage(`{"flag":"negative_balance","after_id":5,"limit":100}`))
	if rpcErr != nil || got.Flag != "negative_balance" || got.AfterID != 5 || got.Limit != MaxRiskLimit {
		t.Fatalf("边界值不对: %+v %v", got, rpcErr)
	}
	bad := []string{
		`{}`, `{"flag":""}`, `{"flag":"bogus"}`, `{"flag":null}`, `{"flag":1}`,
		`{"flag":"expired","after_id":-1}`, `{"flag":"expired","after_id":"1"}`,
		`{"flag":"expired","limit":0}`, `{"flag":"expired","limit":101}`, `{"flag":"expired","nope":1}`,
		`null`, `[]`,
	}
	for _, raw := range bad {
		if _, rpcErr := decodeRiskUsersArgs(json.RawMessage(raw)); rpcErr == nil || rpcErr.Code != -32602 {
			t.Errorf("raw=%s 应拒绝: %v", raw, rpcErr)
		}
	}
}

func TestFillDailyTrafficPadsMissingDays(t *testing.T) {
	dates := []string{"2026-01-01", "2026-01-02", "2026-01-03"}
	total, daily := fillDailyTraffic(dates, map[string]int64{"2026-01-02": 42})
	if total != 42 || len(daily) != 3 {
		t.Fatalf("总量/天数不对: total=%d daily=%+v", total, daily)
	}
	if daily[0].Date != "2026-01-01" || daily[0].Bytes != 0 ||
		daily[1].Date != "2026-01-02" || daily[1].Bytes != 42 ||
		daily[2].Date != "2026-01-03" || daily[2].Bytes != 0 {
		t.Fatalf("缺日未补零或顺序不对: %+v", daily)
	}
	total, daily = fillDailyTraffic(dates, map[string]int64{})
	if total != 0 || len(daily) != 3 || daily[0].Bytes != 0 {
		t.Fatalf("空库应返回补零数组: %+v", daily)
	}
}

func TestServeMCPNewToolsBusinessErrorsHidden(t *testing.T) {
	reader := &fakeInspectReader{
		riskErr:    errString("SELECT * FROM users: connection refused"),
		trafficErr: errString("dial tcp 10.0.0.1:3306: i/o timeout"),
	}
	responses := runMCPLines(t, reader,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"risk_users","arguments":{"flag":"expired"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"traffic_overview","arguments":{}}}`,
	)
	if len(responses) != 2 {
		t.Fatalf("响应数量不对: %d", len(responses))
	}
	for i, resp := range responses {
		if resp.Error != nil {
			t.Fatalf("业务错误不应转成 JSON-RPC error: %+v", resp.Error)
		}
		var toolResult struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		}
		if err := json.Unmarshal(resp.Result, &toolResult); err != nil || !toolResult.IsError || len(toolResult.Content) != 1 {
			t.Fatalf("第 %d 条应为 isError 结果: %s (%v)", i, resp.Result, err)
		}
		text := toolResult.Content[0].Text
		if strings.Contains(text, "SELECT") || strings.Contains(text, "dial tcp") || strings.Contains(text, "10.0.0.1") {
			t.Fatalf("新工具不应透出底层 SQL/连接错误: %q", text)
		}
	}
}

func TestRiskUsersPaginationEmptyAndCursor(t *testing.T) {
	if !isValidRiskFlag("expired") || isValidRiskFlag("Expired") || isValidRiskFlag("") {
		t.Fatal("风险标记校验不对")
	}
	c1 := uint64(2)
	reader := &fakeInspectReader{riskPages: map[uint64]RiskUsersPage{
		0: {Flag: "disabled", Total: 3, UserIDs: []uint64{1, 2}, HasMore: true, NextCursor: &c1},
		2: {Flag: "disabled", Total: 3, UserIDs: []uint64{3}, HasMore: false, NextCursor: func() *uint64 { v := uint64(3); return &v }()},
		3: {Flag: "disabled", Total: 3, UserIDs: []uint64{}, HasMore: false},
	}}
	resp := runMCPLines(t, reader,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"risk_users","arguments":{"flag":"disabled","limit":2}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"risk_users","arguments":{"flag":"disabled","after_id":2,"limit":2}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"risk_users","arguments":{"flag":"disabled","after_id":3,"limit":2}}}`,
	)
	if len(resp) != 3 {
		t.Fatalf("响应数量不对: %d", len(resp))
	}
	decodePage := func(i int) RiskUsersPage {
		t.Helper()
		var toolResult struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		}
		if err := json.Unmarshal(resp[i].Result, &toolResult); err != nil || toolResult.IsError {
			t.Fatalf("第 %d 条应成功: %s (%v)", i, resp[i].Result, err)
		}
		var page RiskUsersPage
		if err := json.Unmarshal([]byte(toolResult.Content[0].Text), &page); err != nil {
			t.Fatalf("第 %d 条结果不是 JSON: %v", i, err)
		}
		return page
	}
	first := decodePage(0)
	if first.Flag != "disabled" || first.Total != 3 || len(first.UserIDs) != 2 ||
		!first.HasMore || first.NextCursor == nil || *first.NextCursor != 2 {
		t.Fatalf("首页结果不对: %+v", first)
	}
	second := decodePage(1)
	if second.Total != 3 || len(second.UserIDs) != 1 || second.UserIDs[0] != 3 || second.HasMore {
		t.Fatalf("第二页结果不对: %+v", second)
	}
	empty := decodePage(2)
	if empty.Total != 3 || len(empty.UserIDs) != 0 || empty.HasMore || empty.NextCursor != nil {
		t.Fatalf("空页结果不对: %+v", empty)
	}
	if len(reader.riskQueries) != 3 || reader.riskQueries[1].AfterID != 2 || reader.riskQueries[2].AfterID != 3 {
		t.Fatalf("游标未传给 Reader: %+v", reader.riskQueries)
	}
}

func TestTrafficOverviewResultShape(t *testing.T) {
	reader := &fakeInspectReader{trafficPage: TrafficOverviewPage{
		Timezone: "Asia/Shanghai", From: "2026-01-01", To: "2026-01-02",
		TotalBytes: 42, GroupBy: "user",
		Daily:   []DailyTrafficBytes{{Date: "2026-01-01", Bytes: 0}, {Date: "2026-01-02", Bytes: 42}},
		Ranking: []TrafficRankItem{{ID: 9, Bytes: 42}},
	}}
	resp := runMCPLines(t, reader,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"traffic_overview","arguments":{"days":2}}}`)
	var toolResult struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(resp[0].Result, &toolResult); err != nil || toolResult.IsError {
		t.Fatalf("traffic_overview 应成功: %s (%v)", resp[0].Result, err)
	}
	var page TrafficOverviewPage
	if err := json.Unmarshal([]byte(toolResult.Content[0].Text), &page); err != nil {
		t.Fatalf("结果不是 JSON: %v", err)
	}
	if page.TotalBytes != 42 || len(page.Daily) != 2 || page.Daily[0].Bytes != 0 ||
		len(page.Ranking) != 1 || page.Ranking[0].ID != 9 || page.GroupBy != "user" {
		t.Fatalf("traffic_overview 结果不对: %+v", page)
	}
	for _, banned := range []string{"email", "user_name", "node_name", "hwid"} {
		if strings.Contains(toolResult.Content[0].Text, banned) {
			t.Fatalf("traffic_overview 不应包含 %q: %s", banned, toolResult.Content[0].Text)
		}
	}
}

type errString string

func (e errString) Error() string { return string(e) }
