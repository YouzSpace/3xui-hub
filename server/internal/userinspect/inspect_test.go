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
	listFilter   UserFilter
	userRef      string
	userDays     int
	auditQueries []AuditQuery
	auditPages   map[uint64]AuditPage
	err          error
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
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_users","arguments":{"query":"alice","limit":5,"offset":2}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_user_dossier","arguments":{"user":"42","days":7}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"audit_users","arguments":{"after_id":10,"limit":2}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"ping"}`,
	)
	if len(responses) != 6 {
		t.Fatalf("应返回 6 条响应（通知不回复），实际 %d", len(responses))
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(responses[0].Result, &init); err != nil ||
		init.ProtocolVersion != "2025-03-26" || init.ServerInfo.Name != mcpServerName {
		t.Fatalf("initialize 结果不对: %s (%v)", responses[0].Result, err)
	}
	var tools struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(responses[1].Result, &tools); err != nil || len(tools.Tools) != 3 {
		t.Fatalf("工具列表不对: %s (%v)", responses[1].Result, err)
	}
	names := []string{tools.Tools[0].Name, tools.Tools[1].Name, tools.Tools[2].Name}
	if strings.Join(names, ",") != "list_users,get_user_dossier,audit_users" {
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
	for i := 2; i <= 4; i++ {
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
	for i := 0; i < 4; i++ {
		var toolResult struct {
			IsError bool `json:"isError"`
		}
		if err := json.Unmarshal(responses[i].Result, &toolResult); err != nil || !toolResult.IsError {
			t.Errorf("第 %d 条应为工具 isError: %s", i, responses[i].Result)
		}
	}
	if responses[4].Error == nil || responses[4].Error.Code != -32601 {
		t.Fatalf("未知方法应返回 -32601: %+v", responses[4])
	}
	if responses[5].Error == nil || responses[5].Error.Code != -32700 {
		t.Fatalf("坏 JSON 应返回 -32700: %+v", responses[5])
	}

	failing := &fakeInspectReader{err: fmt.Errorf("数据库只读失败")}
	resp := runMCPLines(t, failing, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"list_users","arguments":{}}}`)
	if len(resp) != 1 {
		t.Fatalf("失败调用也应有一条响应")
	}
	var toolResult struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(resp[0].Result, &toolResult); err != nil ||
		!toolResult.IsError || !strings.Contains(toolResult.Content[0].Text, "数据库只读失败") {
		t.Fatalf("Reader 错误应转成 isError 文本: %s", resp[0].Result)
	}
}
