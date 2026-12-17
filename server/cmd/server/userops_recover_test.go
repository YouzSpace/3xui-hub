package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"controlhub-server/internal/collector"
	"controlhub-server/internal/driver/xray"
	"controlhub-server/internal/handler/admin"
)

// useropsFakeStore 是 ProvisionUser 路径的最小内存库：只响应 VisibleNodeIDs 的查询
// （无套餐 → UnrestrictedScope；dispatch_all=1 → 可见全部节点）。
type useropsFakeStore struct {
	nodeIDs []int64
}

type useropsFakeDriver struct{}

func (useropsFakeDriver) Open(dsn string) (driver.Conn, error) {
	return &useropsFakeConn{dsn: dsn}, nil
}

type useropsFakeConn struct{ dsn string }

func (c *useropsFakeConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *useropsFakeConn) Close() error                        { return nil }
func (c *useropsFakeConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }

func (c *useropsFakeConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	useropsFakeMu.Lock()
	st := useropsFakeByDSN[c.dsn]
	useropsFakeMu.Unlock()
	switch {
	case strings.Contains(query, "FROM users u") && strings.Contains(query, "JOIN plans p"):
		// LoadScope: 无套餐行 → UnrestrictedScope()
		return &useropsFakeRows{cols: []string{"plan_grants", "include_local"}}, nil
	case strings.Contains(query, "SELECT dispatch_all FROM users WHERE id"):
		return &useropsFakeRows{cols: []string{"dispatch_all"}, vals: [][]driver.Value{{true}}}, nil
	case strings.Contains(query, "SELECT id, strict FROM regions"):
		return &useropsFakeRows{cols: []string{"id", "strict"}}, nil
	case strings.Contains(query, "SELECT node_id FROM user_nodes WHERE user_id = ?"):
		return &useropsFakeRows{cols: []string{"node_id"}}, nil
	case strings.Contains(query, "SELECT n.id FROM nodes n"):
		var vals [][]driver.Value
		for _, id := range st.nodeIDs {
			vals = append(vals, []driver.Value{id})
		}
		return &useropsFakeRows{cols: []string{"id"}, vals: vals}, nil
	case strings.Contains(query, "FROM xray_inbounds"):
		// 逐入站可见性：每台节点造一条入站，否则 ProvisionUser 会跳过整台节点。
		cols := []string{"id", "node_id", "region_id", "n_region_id", "dispatch_mode"}
		var vals [][]driver.Value
		for i, id := range st.nodeIDs {
			vals = append(vals, []driver.Value{int64(100 + i), id, nil, nil, "all"})
		}
		return &useropsFakeRows{cols: cols, vals: vals}, nil
	default:
		return nil, driver.ErrSkip
	}
}

func (c *useropsFakeConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), nil
}

type useropsFakeRows struct {
	cols []string
	vals [][]driver.Value
	pos  int
}

func (r *useropsFakeRows) Columns() []string { return r.cols }
func (r *useropsFakeRows) Close() error      { return nil }
func (r *useropsFakeRows) Next(dest []driver.Value) error {
	if r.pos >= len(r.vals) {
		return io.EOF
	}
	copy(dest, r.vals[r.pos])
	r.pos++
	return nil
}

var (
	useropsFakeOnce  sync.Once
	useropsFakeMu    sync.Mutex
	useropsFakeByDSN = map[string]*useropsFakeStore{}
	useropsFakeSeq   int
)

func openUseropsFakeDB(t *testing.T, nodeIDs []int64) *sql.DB {
	t.Helper()
	useropsFakeOnce.Do(func() { sql.Register("useropsFake", useropsFakeDriver{}) })
	useropsFakeMu.Lock()
	useropsFakeSeq++
	dsn := "userops-" + itoaUserops(useropsFakeSeq)
	useropsFakeByDSN[dsn] = &useropsFakeStore{nodeIDs: nodeIDs}
	useropsFakeMu.Unlock()
	db, err := sql.Open("useropsFake", dsn)
	if err != nil {
		t.Fatalf("打开假库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func itoaUserops(n int) string {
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

// TestProvisionDriversRecoversPerNodePanic 验证 ProvisionUser 的并发下发 goroutine 在
// 单节点 panic 时：进程不崩、其余节点照常下发、ProvisionUser 正常返回 nil。
//
// 变异靶子：去掉 userops.go provision goroutine 里的 recover，本包测试进程直接被 panic 崩掉。
func TestProvisionDriversRecoversPerNodePanic(t *testing.T) {
	db := openUseropsFakeDB(t, []int64{1, 2})
	col, err := collector.New(collector.Options{
		DB:     db,
		AppKey: []byte("0123456789abcdef0123456789abcdef"),
		Logf:   func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("构造 collector 失败: %v", err)
	}
	o := &userPanelOps{col: col, logger: log.Default()}
	user := &admin.UserRow{ID: 7, Enabled: true}

	drivers := []collector.NodeDriver{
		{NodeID: 1, Xray: &xray.Driver{}},
		{NodeID: 2, Xray: &xray.Driver{}},
	}
	var called atomic.Int64
	provision := func(_ context.Context, nd collector.NodeDriver, _ *admin.UserRow, _ string, _ []int64) {
		if nd.NodeID == 1 {
			panic("模拟 provision panic")
		}
		called.Add(1)
	}

	done := make(chan error, 1)
	go func() {
		done <- o.provisionDriversWith(context.Background(), user, drivers, provision)
	}()
	select {
	case perr := <-done:
		if perr != nil {
			t.Fatalf("provisionDriversWith 不应返回错误：%v", perr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("provisionDriversWith 未返回（goroutine panic 带崩或卡住）")
	}
	if called.Load() != 1 {
		t.Fatalf("panic 之外的节点应照常下发 1 次，实际 %d", called.Load())
	}
}
