package collector

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ── 最小内存假库（仅供 toggleClient 读取 users.protocol 与 enabledNodes） ──

type toggleFakeStore struct {
	protocol string
	nodeIDs  []int64
}

type toggleFakeDriver struct{}

func (toggleFakeDriver) Open(dsn string) (driver.Conn, error) {
	return &toggleFakeConn{dsn: dsn}, nil
}

type toggleFakeConn struct{ dsn string }

func (c *toggleFakeConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *toggleFakeConn) Close() error                        { return nil }
func (c *toggleFakeConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }

func (c *toggleFakeConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	toggleFakeMu.Lock()
	st := toggleFakeByDSN[c.dsn]
	toggleFakeMu.Unlock()
	switch {
	case strings.Contains(query, "SELECT protocol FROM users WHERE id"):
		return &toggleFakeRows{cols: []string{"protocol"}, vals: [][]driver.Value{{st.protocol}}}, nil
	case strings.Contains(query, "SELECT p.plan_grants, p.include_local"):
		return &toggleFakeRows{
			cols: []string{"plan_grants", "include_local"},
			vals: [][]driver.Value{{"null", int64(1)}},
		}, nil
	case strings.Contains(query, "SELECT dispatch_all FROM users WHERE id"):
		return &toggleFakeRows{cols: []string{"dispatch_all"}, vals: [][]driver.Value{{int64(0)}}}, nil
	case strings.Contains(query, "SELECT id, strict FROM regions"):
		return &toggleFakeRows{cols: []string{"id", "strict"}}, nil
	case strings.Contains(query, "SELECT node_id FROM user_nodes WHERE user_id = ?"):
		return &toggleFakeRows{cols: []string{"node_id"}}, nil
	case strings.Contains(query, "uuid, protocol, plan_id"):
		// xraySource.UserByID：xray 驱动下发前读用户行。
		cols := []string{"id", "uuid", "protocol", "plan_id", "enabled", "traffic_limit", "expired_at"}
		return &toggleFakeRows{cols: cols, vals: [][]driver.Value{{
			int64(7), "00000000-0000-0000-0000-000000000007", st.protocol,
			nil, int64(1), int64(0), nil,
		}}}, nil
	case strings.Contains(query, "FROM xray_inbounds xi"):
		// VisibleInboundIDs：逐入站可见性。给每个测试节点造一条入站，
		// 避免「无可见入站 → 跳过该节点」。
		cols := []string{"id", "node_id", "region_id", "n_region_id", "dispatch_mode"}
		var vals [][]driver.Value
		for i, id := range st.nodeIDs {
			vals = append(vals, []driver.Value{
				int64(100 + i), id, nil, nil, "full",
			})
		}
		return &toggleFakeRows{cols: cols, vals: vals}, nil
	case strings.Contains(query, "reality_private_key"):
		// xraySource.inbounds：xray 驱动下发前读该节点的入站清单。
		cols := []string{"id", "tag", "remark", "protocol", "port", "listen", "client_port",
			"settings", "stream_settings", "sniffing", "reality_private_key"}
		vals := [][]driver.Value{{
			int64(100), "in-100", nil, st.protocol, int64(443), "", nil,
			"{}", "{}", nil, nil,
		}}
		return &toggleFakeRows{cols: cols, vals: vals}, nil
	case strings.Contains(query, "FROM nodes WHERE enabled = 1"):
		cols := []string{"id", "name", "host", "port", "scheme", "web_base_path", "username",
			"password", "api_key", "enabled", "verify_ssl", "driver_type", "driver_config",
			"status", "latency", "traffic_multiplier", "last_check_at", "cpu", "mem"}
		var vals [][]driver.Value
		for _, id := range st.nodeIDs {
			vals = append(vals, []driver.Value{
				id, "n", "127.0.0.1", int64(80), "http", "", "", nil, nil,
				int64(1), int64(0), "xray", nil, "online", int64(0), nil, nil, nil, nil,
			})
		}
		return &toggleFakeRows{cols: cols, vals: vals}, nil
	default:
		return nil, driver.ErrSkip
	}
}

func (c *toggleFakeConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return toggleFakeResult{}, nil
}

// toggleFakeResult 支持 LastInsertId（xray 指令入队后要拿自增 id）。
type toggleFakeResult struct{}

func (toggleFakeResult) LastInsertId() (int64, error) { return 1, nil }
func (toggleFakeResult) RowsAffected() (int64, error) { return 1, nil }

type toggleFakeRows struct {
	cols []string
	vals [][]driver.Value
	pos  int
}

func (r *toggleFakeRows) Columns() []string { return r.cols }
func (r *toggleFakeRows) Close() error      { return nil }
func (r *toggleFakeRows) Next(dest []driver.Value) error {
	if r.pos >= len(r.vals) {
		return io.EOF
	}
	copy(dest, r.vals[r.pos])
	r.pos++
	return nil
}

var (
	toggleFakeOnce  sync.Once
	toggleFakeMu    sync.Mutex
	toggleFakeByDSN = map[string]*toggleFakeStore{}
	toggleFakeSeq   int
)

func openToggleFakeDB(t *testing.T, _ *sync.Mutex, _ map[string]int, protocol string, nodeIDs []int64) *sql.DB {
	t.Helper()
	toggleFakeOnce.Do(func() { sql.Register("collectorToggleFake", toggleFakeDriver{}) })
	toggleFakeMu.Lock()
	toggleFakeSeq++
	dsn := "toggle-" + itoaTest(toggleFakeSeq)
	toggleFakeByDSN[dsn] = &toggleFakeStore{protocol: protocol, nodeIDs: nodeIDs}
	toggleFakeMu.Unlock()
	db, err := sql.Open("collectorToggleFake", dsn)
	if err != nil {
		t.Fatalf("打开假库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// 本文件验证「批量健康检查 / 封禁下发」的并发 goroutine 内 panic 不带走进程：
// panic 被 recover 后，该节点记为离线/未确认，其余节点照常处理，wg 正常返回。
//
// 变异靶子：去掉 health.go CheckMany 或 ban.go toggleClient 里 goroutine 内的 recover，
// 本包测试进程会直接被 panic 崩掉（变红）。

// TestCheckManyRecoversPerNodePanic：一个节点探测 panic，进程不崩、该节点记 offline
// （Error 非空）、另一节点照常出结果、函数正常返回。
func TestCheckManyRecoversPerNodePanic(t *testing.T) {
	c := &Collector{
		nowFn: func() time.Time { return time.Now().UTC() },
		logf:  func(string, ...any) {},
	}
	nodes := []nodeRow{
		{ID: 1, Name: "n1", DriverType: "3x-ui", Status: "online"},
		{ID: 2, Name: "n2", DriverType: "3x-ui", Status: "online"},
	}
	probe := func(_ context.Context, node nodeRow) (HealthResult, error) {
		if node.ID == 1 {
			panic("模拟 checkNode panic")
		}
		return HealthResult{OK: true, Status: "online", Latency: 12}, nil
	}

	done := make(chan struct{})
	var out CheckManyResult
	var err error
	go func() {
		defer close(done)
		out, err = c.checkManyWith(context.Background(), nodes, probe)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("checkManyWith 未返回（goroutine panic 带崩或卡住）")
	}
	if err != nil {
		t.Fatalf("checkManyWith 不应返回错误：%v", err)
	}
	r1, ok := out.Results[1]
	if !ok {
		t.Fatalf("panic 节点 #1 应出现在结果中，实际 %+v", out.Results)
	}
	if r1.Status != "offline" || r1.Error == "" {
		t.Fatalf("panic 节点应记为 offline 且带错误，实际 %+v", r1)
	}
	r2, ok := out.Results[2]
	if !ok || r2.Status != "online" {
		t.Fatalf("节点 #2 应照常探测成功，实际 %+v（存在=%v）", r2, ok)
	}
}

// TestCheckManyPanicStillCountsProbe：panic 之后 out.Probed / Errors 仍按该节点计数。
func TestCheckManyPanicStillCountsProbe(t *testing.T) {
	c := &Collector{
		nowFn: func() time.Time { return time.Now().UTC() },
		logf:  func(string, ...any) {},
	}
	nodes := []nodeRow{{ID: 1, Name: "n1", DriverType: "3x-ui", Status: "online"}}
	probe := func(context.Context, nodeRow) (HealthResult, error) {
		panic("boom")
	}
	// retries 默认 1：panic 节点会被补测，最多两轮后返回。
	out, err := c.checkManyWith(context.Background(), nodes, probe)
	if err != nil {
		t.Fatalf("不应返回错误：%v", err)
	}
	if out.Errors < 1 {
		t.Fatalf("panic 节点应计入 Errors，实际 %+v", out)
	}
	if r := out.Results[1]; r.Status != "offline" || r.Error == "" {
		t.Fatalf("panic 节点应记为 offline，实际 %+v", r)
	}
}

// TestToggleClientRecoversPerNodePanic：一个节点下发 panic，进程不崩、
// 该节点不计入 Confirmed、另一节点照常确认、返回值正常。
func TestToggleClientRecoversPerNodePanic(t *testing.T) {
	// 最小的内存假库：toggleClient 需要查 users.protocol 和 nodes 列表（enabledNodes）。
	gdb := openToggleFakeDB(t, nil, nil, "vless", []int64{1, 2})

	c := &Collector{
		db:    gdb,
		nowFn: func() time.Time { return time.Now().UTC() },
		logf:  func(f string, a ...any) { t.Logf("[log] "+f, a...) },
	}
	var confirmedCalls atomic.Int64
	apply := func(_ context.Context, node nodeRow, _, _ string, _ bool, _ []int64) (bool, error) {
		if node.ID == 1 {
			panic("模拟 applyEnableOnNode panic")
		}
		confirmedCalls.Add(1)
		return true, nil
	}

	done := make(chan struct{})
	var out toggleOutcome
	var err error
	go func() {
		defer close(done)
		out, err = c.toggleClientWith(context.Background(), 7, false, false, apply)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("toggleClientWith 未返回（goroutine panic 带崩或卡住）")
	}
	if err != nil {
		t.Fatalf("toggleClientWith 不应返回错误：%v", err)
	}
	if confirmedCalls.Load() != 1 {
		t.Fatalf("非 panic 节点应被确认 1 次，实际 %d", confirmedCalls.Load())
	}
	if out.Confirmed != 1 || out.Total != 2 {
		t.Fatalf("panic 节点不应计入 Confirmed：期望 confirmed=1 total=2，实际 %+v", out)
	}
	if out.Applied {
		t.Fatal("存在未确认节点时 Applied 必须为 false")
	}
}
