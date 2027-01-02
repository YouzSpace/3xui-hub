package userinspect

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

type fakeInspectReader struct {
	listFilter     UserFilter
	userRef        string
	userDays       int
	auditQueries   []AuditQuery
	auditPages     map[uint64]AuditPage
	riskQueries    []RiskUsersQuery
	riskPages      map[uint64]RiskUsersPage
	trafficQueries []TrafficOverviewQuery
	trafficPage    TrafficOverviewPage
	riskErr        error
	trafficErr     error
	err            error
}

func (f *fakeInspectReader) ListUsers(_ context.Context, filter UserFilter) (UserPage, error) {
	f.listFilter = filter
	if f.err != nil {
		return UserPage{}, f.err
	}
	return UserPage{Total: 1, Limit: filter.Limit, Offset: filter.Offset, Users: []UserSummary{{ID: 7, Email: "a@example.com"}}}, nil
}

func (f *fakeInspectReader) GetUser(_ context.Context, ref string, days int) (Dossier, error) {
	f.userRef = ref
	f.userDays = days
	if f.err != nil {
		return Dossier{}, f.err
	}
	return Dossier{GeneratedAt: time.Unix(0, 0).UTC(), Account: Account{ID: 7, Email: "a@example.com"}}, nil
}

func (f *fakeInspectReader) AuditUsers(_ context.Context, query AuditQuery) (AuditPage, error) {
	f.auditQueries = append(f.auditQueries, query)
	if f.err != nil {
		return AuditPage{}, f.err
	}
	if page, ok := f.auditPages[query.AfterID]; ok {
		return page, nil
	}
	return AuditPage{TotalUsers: 3, HasMore: false, Users: []AuditSummary{}}, nil
}

func (f *fakeInspectReader) RiskUsers(_ context.Context, query RiskUsersQuery) (RiskUsersPage, error) {
	f.riskQueries = append(f.riskQueries, query)
	if f.riskErr != nil {
		return RiskUsersPage{}, f.riskErr
	}
	if f.err != nil {
		return RiskUsersPage{}, f.err
	}
	if page, ok := f.riskPages[query.AfterID]; ok {
		return page, nil
	}
	return RiskUsersPage{Flag: query.Flag, Total: 0, UserIDs: []uint64{}, HasMore: false}, nil
}

func (f *fakeInspectReader) TrafficOverview(_ context.Context, query TrafficOverviewQuery) (TrafficOverviewPage, error) {
	f.trafficQueries = append(f.trafficQueries, query)
	if f.trafficErr != nil {
		return TrafficOverviewPage{}, f.trafficErr
	}
	if f.err != nil {
		return TrafficOverviewPage{}, f.err
	}
	if f.trafficPage.Timezone != "" || f.trafficPage.GroupBy != "" || f.trafficPage.Daily != nil || f.trafficPage.Ranking != nil {
		return f.trafficPage, nil
	}
	return TrafficOverviewPage{
		Timezone: "Asia/Shanghai", From: "2026-01-01", To: "2026-01-07",
		TotalBytes: 0, Daily: []DailyTrafficBytes{}, GroupBy: query.GroupBy, Ranking: []TrafficRankItem{},
	}, nil
}

func TestRunCLIListAndUserModes(t *testing.T) {
	reader := &fakeInspectReader{}
	var stdout, stderr bytes.Buffer
	handled, code := RunCLI(context.Background(), reader,
		[]string{"--inspect-users", "--query=alice", "--limit", "5", "--offset=2"},
		strings.NewReader(""), &stdout, &stderr)
	if !handled || code != 0 {
		t.Fatalf("handled=%v code=%d stderr=%s", handled, code, stderr.String())
	}
	if reader.listFilter.Query != "alice" || reader.listFilter.Limit != 5 || reader.listFilter.Offset != 2 {
		t.Fatalf("过滤条件未生效: %+v", reader.listFilter)
	}
	var page UserPage
	if err := json.Unmarshal(stdout.Bytes(), &page); err != nil || page.Total != 1 || len(page.Users) != 1 {
		t.Fatalf("输出不是有效用户页: %v / %s", err, stdout.String())
	}

	stdout.Reset()
	handled, code = RunCLI(context.Background(), reader,
		[]string{"--inspect-user", "42", "--days=7"}, strings.NewReader(""), &stdout, &stderr)
	if !handled || code != 0 || reader.userRef != "42" || reader.userDays != 7 {
		t.Fatalf("inspect-user 失败: handled=%v code=%d ref=%q days=%d stderr=%s",
			handled, code, reader.userRef, reader.userDays, stderr.String())
	}
	stdout.Reset()
	handled, code = RunCLI(context.Background(), reader,
		[]string{"--inspect-user=a@example.com"}, strings.NewReader(""), &stdout, &stderr)
	if !handled || code != 0 || reader.userRef != "a@example.com" || reader.userDays != 0 {
		t.Fatalf("邮箱引用失败: %v %d %q %d", handled, code, reader.userRef, reader.userDays)
	}
}

func TestRunCLIValidationAndUnknownArgs(t *testing.T) {
	reader := &fakeInspectReader{}
	var stdout, stderr bytes.Buffer
	if handled, _ := RunCLI(context.Background(), reader, []string{"--version"}, strings.NewReader(""), &stdout, &stderr); handled {
		t.Fatalf("非巡查参数不应被拦截")
	}
	cases := [][]string{
		{"--inspect-user"},
		{"--inspect-users", "--limit=999"},
		{"--inspect-users", "--limit=0"},
		{"--inspect-users", "--offset=-1"},
		{"--inspect-user", "1", "--days=31"},
		{"--inspect-audit", "--all", "--limit=201"},
		{"--inspect-audit", "--after-id=abc"},
		{"--inspect-users", "--bogus=1"},
		{"--inspect-users", "--limit=1", "--limit=2"},
		{"--inspect-mcp", "--limit=1"},
	}
	for _, args := range cases {
		stdout.Reset()
		stderr.Reset()
		handled, code := RunCLI(context.Background(), reader, args, strings.NewReader(""), &stdout, &stderr)
		if !handled || code != 1 || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Errorf("args=%v 期望拦截并报错: handled=%v code=%d stdout=%q stderr=%q",
				args, handled, code, stdout.String(), stderr.String())
		}
	}
}

func TestRunCLIAuditAllFollowsCursor(t *testing.T) {
	c1 := uint64(2)
	c3 := uint64(3)
	reader := &fakeInspectReader{auditPages: map[uint64]AuditPage{
		0: {TotalUsers: 3, Returned: 2, NextCursor: &c1, HasMore: true,
			Users: []AuditSummary{{ID: 1}, {ID: 2}}, Timezone: "Asia/Shanghai", From: "2026-12-01", To: "2026-12-30"},
		2: {TotalUsers: 3, Returned: 1, NextCursor: &c3, HasMore: false,
			Users: []AuditSummary{{ID: 3}}, Timezone: "Asia/Shanghai", From: "2026-12-01", To: "2026-12-30"},
	}}
	var stdout, stderr bytes.Buffer
	handled, code := RunCLI(context.Background(), reader,
		[]string{"--inspect-audit", "--all", "--limit=2"}, strings.NewReader(""), &stdout, &stderr)
	if !handled || code != 0 {
		t.Fatalf("全量审查失败: code=%d stderr=%s", code, stderr.String())
	}
	var out auditAllPage
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatalf("全量审查输出不是 JSON: %v", err)
	}
	if out.TotalUsers != 3 || out.Returned != 3 || out.Pages != 2 || len(out.Users) != 3 {
		t.Fatalf("全量审查合并结果不对: %+v", out)
	}
	if len(reader.auditQueries) != 2 || reader.auditQueries[0].AfterID != 0 || reader.auditQueries[1].AfterID != 2 {
		t.Fatalf("游标推进不对: %+v", reader.auditQueries)
	}

	stalled := &fakeInspectReader{auditPages: map[uint64]AuditPage{
		0: {HasMore: true, NextCursor: func() *uint64 { v := uint64(0); return &v }()},
	}}
	stdout.Reset()
	stderr.Reset()
	handled, code = RunCLI(context.Background(), stalled,
		[]string{"--inspect-audit", "--all"}, strings.NewReader(""), &stdout, &stderr)
	if !handled || code != 1 || !strings.Contains(stderr.String(), "游标") {
		t.Fatalf("游标停滞应报错: handled=%v code=%d stderr=%q", handled, code, stderr.String())
	}
}

type mcpTestResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *mcpError       `json:"error"`
}

func runMCPLines(t *testing.T, reader Reader, lines ...string) []mcpTestResponse {
	t.Helper()
	var out bytes.Buffer
	input := strings.NewReader(strings.Join(lines, "\n") + "\n")
	if err := ServeMCP(context.Background(), reader, input, &out); err != nil {
		t.Fatalf("ServeMCP 失败: %v", err)
	}
	var responses []mcpTestResponse
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var resp mcpTestResponse
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("stdout 出现非 JSON 行: %q (%v)", line, err)
		}
		if resp.JSONRPC != "2.0" {
			t.Fatalf("响应 jsonrpc 不是 2.0: %s", line)
		}
		responses = append(responses, resp)
	}
	return responses
}

func TestServeMCPInitializeListAndTools(t *testing.T) {
	reader := &fakeInspectReader{}
	responses := runMCPLines(t, reader,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_users","arguments":{"query":"alice","limit":5,"offset":2},"_meta":{"progressToken":"tok-3"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_user_dossier","arguments":{"user":"42","days":7},"_meta":{"progressToken":4}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"audit_users","arguments":{"after_id":10,"limit":2},"_meta":{}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"risk_users","arguments":{"flag":"expired","after_id":3,"limit":5},"_meta":{}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"traffic_overview","arguments":{"days":7,"group_by":"node","limit":3},"_meta":{}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"ping"}`,
	)
	if len(responses) != 8 {
		t.Fatalf("应返回 8 条响应（通知不回复），实际 %d", len(responses))
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		Instructions    string `json:"instructions"`
		ServerInfo      struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(responses[0].Result, &init); err != nil ||
		init.ProtocolVersion != "2025-03-26" || init.ServerInfo.Name != mcpServerName {
		t.Fatalf("initialize 结果不对: %s (%v)", responses[0].Result, err)
	}
	if !strings.Contains(init.Instructions, "stdio") ||
		!strings.Contains(init.Instructions, "2025-06-18") ||
		!strings.Contains(init.Instructions, "2025-03-26") ||
		!strings.Contains(init.Instructions, "2024-11-05") ||
		!strings.Contains(init.Instructions, "risk_users") ||
		!strings.Contains(init.Instructions, "traffic_overview") {
		t.Fatalf("instructions 未明示支持的 stdio 版本或新工具: %q", init.Instructions)
	}
	var tools struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(responses[1].Result, &tools); err != nil || len(tools.Tools) != 5 {
		t.Fatalf("工具列表不对: %s (%v)", responses[1].Result, err)
	}
	names := make([]string, len(tools.Tools))
	for i := range tools.Tools {
		names[i] = tools.Tools[i].Name
	}
	if strings.Join(names, ",") != "list_users,get_user_dossier,audit_users,risk_users,traffic_overview" {
		t.Fatalf("工具名称不对: %v", names)
	}
	if reader.listFilter.Query != "alice" || reader.listFilter.Limit != 5 || reader.listFilter.Offset != 2 {
		t.Fatalf("list_users 参数未传给 Reader: %+v", reader.listFilter)
	}
	if reader.userRef != "42" || reader.userDays != 7 {
		t.Fatalf("get_user_dossier 参数未传给 Reader: %q %d", reader.userRef, reader.userDays)
	}
	if len(reader.auditQueries) != 1 || reader.auditQueries[0].AfterID != 10 || reader.auditQueries[0].Limit != 2 {
		t.Fatalf("audit_users 参数未传给 Reader: %+v", reader.auditQueries)
	}
	if len(reader.riskQueries) != 1 || reader.riskQueries[0].Flag != "expired" ||
		reader.riskQueries[0].AfterID != 3 || reader.riskQueries[0].Limit != 5 {
		t.Fatalf("risk_users 参数未传给 Reader: %+v", reader.riskQueries)
	}
	if len(reader.trafficQueries) != 1 || reader.trafficQueries[0].Days != 7 ||
		reader.trafficQueries[0].GroupBy != "node" || reader.trafficQueries[0].Limit != 3 {
		t.Fatalf("traffic_overview 参数未传给 Reader: %+v", reader.trafficQueries)
	}
	for i := 2; i <= 6; i++ {
		var toolResult struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		}
		if err := json.Unmarshal(responses[i].Result, &toolResult); err != nil ||
			toolResult.IsError || len(toolResult.Content) != 1 || toolResult.Content[0].Type != "text" {
			t.Fatalf("tools/call 响应结构不对: %s (%v)", responses[i].Result, err)
		}
		var inner any
		if err := json.Unmarshal([]byte(toolResult.Content[0].Text), &inner); err != nil {
			t.Fatalf("工具文本不是 JSON: %q", toolResult.Content[0].Text)
		}
	}
}

func TestServeMCPReportsToolAndProtocolErrors(t *testing.T) {
	reader := &fakeInspectReader{}
	responses := runMCPLines(t, reader,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"drop_database","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_user_dossier","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_users","arguments":{"limit":101}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_users","arguments":{"nope":1}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"unknown/method"}`,
		`not json`,
	)
	if len(responses) != 6 {
		t.Fatalf("响应数量不对: %d", len(responses))
	}
	// 未知工具与无效参数属于协议层错误：JSON-RPC error -32602，带原请求 id。
	for i := 0; i < 4; i++ {
		if responses[i].Error == nil || responses[i].Error.Code != -32602 {
			t.Errorf("第 %d 条应为 -32602: %v", i, responses[i].Error)
		}
		if len(responses[i].Result) != 0 {
			t.Errorf("第 %d 条不应同时带 result: %s", i, responses[i].Result)
		}
		if string(responses[i].ID) != fmt.Sprintf("%d", i+1) {
			t.Errorf("第 %d 条 id 不对: %s", i, responses[i].ID)
		}
	}
	if responses[4].Error == nil || responses[4].Error.Code != -32601 {
		t.Fatalf("未知方法应返回 -32601: %+v", responses[4])
	}
	if responses[5].Error == nil || responses[5].Error.Code != -32700 {
		t.Fatalf("坏 JSON 应返回 -32700: %+v", responses[5])
	}
	if string(responses[5].ID) != "null" {
		t.Fatalf("解析错误 id 应为 null: %s", responses[5].ID)
	}

	// 业务查询失败仍走 result.isError=true，而不是 JSON-RPC error。
	failing := &fakeInspectReader{err: fmt.Errorf("数据库只读失败")}
	resp := runMCPLines(t, failing, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"list_users","arguments":{}}}`)
	if len(resp) != 1 {
		t.Fatalf("失败调用也应有一条响应")
	}
	if resp[0].Error != nil {
		t.Fatalf("Reader 错误不应转成 JSON-RPC error: %+v", resp[0].Error)
	}
	var toolResult struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(resp[0].Result, &toolResult); err != nil ||
		!toolResult.IsError || len(toolResult.Content) != 1 || !strings.Contains(toolResult.Content[0].Text, "数据库只读失败") {
		t.Fatalf("Reader 错误应转成 isError 文本: %s", resp[0].Result)
	}
}

func TestServeMCPArgumentBoundaries(t *testing.T) {
	// 省略 arguments 走默认值。
	defaultsReader := &fakeInspectReader{}
	responses := runMCPLines(t, defaultsReader,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_users"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"audit_users","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_user_dossier","arguments":{"user":"42"},"_meta":{"progressToken":"p"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"risk_users","arguments":{"flag":"disabled"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"traffic_overview","arguments":{}}}`,
	)
	if len(responses) != 5 {
		t.Fatalf("响应数量不对: %d", len(responses))
	}
	for i := range responses {
		if responses[i].Error != nil {
			t.Fatalf("第 %d 条不应报错: %+v", i, responses[i].Error)
		}
		var toolResult struct {
			IsError bool `json:"isError"`
		}
		if err := json.Unmarshal(responses[i].Result, &toolResult); err != nil || toolResult.IsError {
			t.Fatalf("第 %d 条应为成功结果: %s (%v)", i, responses[i].Result, err)
		}
	}
	if defaultsReader.listFilter.Limit != DefaultListLimit || defaultsReader.listFilter.Offset != 0 || defaultsReader.listFilter.Query != "" {
		t.Fatalf("list_users 默认值不对: %+v", defaultsReader.listFilter)
	}
	if len(defaultsReader.auditQueries) != 1 ||
		defaultsReader.auditQueries[0].Limit != DefaultAuditLimit || defaultsReader.auditQueries[0].AfterID != 0 {
		t.Fatalf("audit_users 默认值不对: %+v", defaultsReader.auditQueries)
	}
	if defaultsReader.userRef != "42" || defaultsReader.userDays != DefaultDays {
		t.Fatalf("get_user_dossier 默认值不对: %q %d", defaultsReader.userRef, defaultsReader.userDays)
	}
	if len(defaultsReader.riskQueries) != 1 || defaultsReader.riskQueries[0].Flag != "disabled" ||
		defaultsReader.riskQueries[0].AfterID != 0 || defaultsReader.riskQueries[0].Limit != DefaultRiskLimit {
		t.Fatalf("risk_users 默认值不对: %+v", defaultsReader.riskQueries)
	}
	if len(defaultsReader.trafficQueries) != 1 || defaultsReader.trafficQueries[0].Days != DefaultTrafficDays ||
		defaultsReader.trafficQueries[0].GroupBy != DefaultTrafficGroupBy ||
		defaultsReader.trafficQueries[0].Limit != DefaultTrafficRankingSize {
		t.Fatalf("traffic_overview 默认值不对: %+v", defaultsReader.trafficQueries)
	}

	// 显式边界值合法。
	boundaryReader := &fakeInspectReader{}
	responses = runMCPLines(t, boundaryReader,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"list_users","arguments":{"limit":100,"offset":0}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"get_user_dossier","arguments":{"user":"42","days":30}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"audit_users","arguments":{"after_id":0,"limit":200}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"risk_users","arguments":{"flag":"expiring_within_72h","after_id":0,"limit":100}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"traffic_overview","arguments":{"days":1,"group_by":"user","limit":1}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"traffic_overview","arguments":{"days":30,"group_by":"node","limit":100}}}`,
	)
	if len(responses) != 6 {
		t.Fatalf("响应数量不对: %d", len(responses))
	}
	for i := range responses {
		if responses[i].Error != nil {
			t.Fatalf("边界值不应报错: %+v", responses[i].Error)
		}
		var toolResult struct {
			IsError bool `json:"isError"`
		}
		if err := json.Unmarshal(responses[i].Result, &toolResult); err != nil || toolResult.IsError {
			t.Fatalf("边界值应为成功结果: %s (%v)", responses[i].Result, err)
		}
	}
	if boundaryReader.listFilter.Limit != MaxListLimit || boundaryReader.listFilter.Offset != 0 {
		t.Fatalf("list_users 边界值未生效: %+v", boundaryReader.listFilter)
	}
	if boundaryReader.userRef != "42" || boundaryReader.userDays != MaxDays {
		t.Fatalf("get_user_dossier 边界值未生效: %q %d", boundaryReader.userRef, boundaryReader.userDays)
	}
	if len(boundaryReader.auditQueries) != 1 ||
		boundaryReader.auditQueries[0].Limit != MaxAuditLimit || boundaryReader.auditQueries[0].AfterID != 0 {
		t.Fatalf("audit_users 边界值未生效: %+v", boundaryReader.auditQueries)
	}
	if len(boundaryReader.riskQueries) != 1 || boundaryReader.riskQueries[0].Flag != "expiring_within_72h" ||
		boundaryReader.riskQueries[0].Limit != MaxRiskLimit || boundaryReader.riskQueries[0].AfterID != 0 {
		t.Fatalf("risk_users 边界值未生效: %+v", boundaryReader.riskQueries)
	}
	if len(boundaryReader.trafficQueries) != 2 ||
		boundaryReader.trafficQueries[0].Days != 1 || boundaryReader.trafficQueries[0].GroupBy != "user" || boundaryReader.trafficQueries[0].Limit != 1 ||
		boundaryReader.trafficQueries[1].Days != MaxTrafficDays || boundaryReader.trafficQueries[1].GroupBy != "node" || boundaryReader.trafficQueries[1].Limit != MaxTrafficRankingSize {
		t.Fatalf("traffic_overview 边界值未生效: %+v", boundaryReader.trafficQueries)
	}

	invalid := []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_users","arguments":{"limit":0}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_users","arguments":{"limit":null}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_users","arguments":{"limit":"5"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_users","arguments":{"offset":-1}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"list_users","arguments":{"offset":null}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"list_users","arguments":{"query":1}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"list_users","arguments":{"unknown":true}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"list_users","arguments":[]}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"get_user_dossier","arguments":null}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"get_user_dossier","arguments":{"user":"42","days":0}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"get_user_dossier","arguments":{"user":"42","days":null}}}`,
		`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"get_user_dossier","arguments":{"user":"42","days":"7"}}}`,
		`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"get_user_dossier","arguments":{"user":"42","days":31}}}`,
		`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"get_user_dossier","arguments":{"user":null}}}`,
		`{"jsonrpc":"2.0","id":15,"method":"tools/call","params":{"name":"get_user_dossier","arguments":{"user":"   "}}}`,
		`{"jsonrpc":"2.0","id":16,"method":"tools/call","params":{"name":"audit_users","arguments":{"after_id":-1}}}`,
		`{"jsonrpc":"2.0","id":17,"method":"tools/call","params":{"name":"audit_users","arguments":{"after_id":null}}}`,
		`{"jsonrpc":"2.0","id":18,"method":"tools/call","params":{"name":"audit_users","arguments":{"after_id":"1"}}}`,
		`{"jsonrpc":"2.0","id":19,"method":"tools/call","params":{"name":"audit_users","arguments":{"limit":0}}}`,
		`{"jsonrpc":"2.0","id":20,"method":"tools/call","params":{"name":"audit_users","arguments":{"limit":201}}}`,
		`{"jsonrpc":"2.0","id":21,"method":"tools/call","params":{"name":"audit_users","arguments":{"nope":1}}}`,
		`{"jsonrpc":"2.0","id":22,"method":"tools/call","params":{"name":"list_users","arguments":{},"_meta":[]}}`,
		`{"jsonrpc":"2.0","id":23,"method":"tools/call","params":{"name":"list_users","arguments":{},"extra":1}}`,
		`{"jsonrpc":"2.0","id":24,"method":"tools/call","params":{"name":"list_users","arguments":null}}`,
		`{"jsonrpc":"2.0","id":25,"method":"tools/call","params":{"name":"list_users","arguments":{},"_meta":null}}`,
		`{"jsonrpc":"2.0","id":26,"method":"tools/call","params":{"name":"audit_users","arguments":null}}`,
		`{"jsonrpc":"2.0","id":27,"method":"tools/call","params":{"name":"audit_users","arguments":{},"_meta":null}}`,
		`{"jsonrpc":"2.0","id":28,"method":"tools/call","params":{"name":"risk_users","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":29,"method":"tools/call","params":{"name":"risk_users","arguments":null}}`,
		`{"jsonrpc":"2.0","id":30,"method":"tools/call","params":{"name":"risk_users","arguments":{"flag":"bogus"}}}`,
		`{"jsonrpc":"2.0","id":31,"method":"tools/call","params":{"name":"risk_users","arguments":{"flag":null}}}`,
		`{"jsonrpc":"2.0","id":32,"method":"tools/call","params":{"name":"risk_users","arguments":{"flag":1}}}`,
		`{"jsonrpc":"2.0","id":33,"method":"tools/call","params":{"name":"risk_users","arguments":{"flag":"disabled","after_id":-1}}}`,
		`{"jsonrpc":"2.0","id":34,"method":"tools/call","params":{"name":"risk_users","arguments":{"flag":"disabled","after_id":"1"}}}`,
		`{"jsonrpc":"2.0","id":35,"method":"tools/call","params":{"name":"risk_users","arguments":{"flag":"disabled","limit":0}}}`,
		`{"jsonrpc":"2.0","id":36,"method":"tools/call","params":{"name":"risk_users","arguments":{"flag":"disabled","limit":101}}}`,
		`{"jsonrpc":"2.0","id":37,"method":"tools/call","params":{"name":"risk_users","arguments":{"flag":"disabled","nope":1}}}`,
		`{"jsonrpc":"2.0","id":38,"method":"tools/call","params":{"name":"traffic_overview","arguments":{"days":0}}}`,
		`{"jsonrpc":"2.0","id":39,"method":"tools/call","params":{"name":"traffic_overview","arguments":{"days":31}}}`,
		`{"jsonrpc":"2.0","id":40,"method":"tools/call","params":{"name":"traffic_overview","arguments":{"days":null}}}`,
		`{"jsonrpc":"2.0","id":41,"method":"tools/call","params":{"name":"traffic_overview","arguments":{"days":"7"}}}`,
		`{"jsonrpc":"2.0","id":42,"method":"tools/call","params":{"name":"traffic_overview","arguments":{"group_by":"email"}}}`,
		`{"jsonrpc":"2.0","id":43,"method":"tools/call","params":{"name":"traffic_overview","arguments":{"group_by":1}}}`,
		`{"jsonrpc":"2.0","id":44,"method":"tools/call","params":{"name":"traffic_overview","arguments":{"limit":0}}}`,
		`{"jsonrpc":"2.0","id":45,"method":"tools/call","params":{"name":"traffic_overview","arguments":{"limit":101}}}`,
		`{"jsonrpc":"2.0","id":46,"method":"tools/call","params":{"name":"traffic_overview","arguments":{"nope":1}}}`,
		`{"jsonrpc":"2.0","id":47,"method":"tools/call","params":{"name":"traffic_overview","arguments":null}}`,
	}
	for _, line := range invalid {
		resp := runMCPLines(t, &fakeInspectReader{}, line)
		if len(resp) != 1 || resp[0].Error == nil || resp[0].Error.Code != -32602 || len(resp[0].Result) != 0 {
			t.Errorf("非法参数应返回 -32602: %s -> %+v", line, resp)
		}
	}
}

func TestIsInspectArgsRecognizesAllModes(t *testing.T) {
	recognized := [][]string{
		{"--inspect-users"},
		{"--inspect-users", "--query=a", "--limit=5", "--offset=0"},
		{"--inspect-user", "42", "--days=7"},
		{"--inspect-user=a@example.com"},
		{"--inspect-audit", "--all", "--after-id=10", "--limit=200"},
		{"--inspect-mcp"},
		// 参数非法的巡查调用也必须识别，才能在主流程 bootstrap 前报错退出。
		{"--inspect-user"},
		{"--inspect-users", "--limit=0"},
		{"--inspect-users", "--bogus=1"},
		{"--inspect-audit", "--after-id=abc"},
		{"--inspect-mcp", "--limit=1"},
	}
	for _, args := range recognized {
		if !IsInspectArgs(args) {
			t.Errorf("args=%v 应识别为巡查入口", args)
		}
	}
	notInspect := [][]string{
		{},
		{"--version"},
		{"--renew-certs-once"},
		{"--retention-purge-once", "--dry-run"},
		{"serve"},
	}
	for _, args := range notInspect {
		if IsInspectArgs(args) {
			t.Errorf("args=%v 不应识别为巡查入口", args)
		}
	}
}
