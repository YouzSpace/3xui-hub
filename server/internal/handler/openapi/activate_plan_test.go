package openapi

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"controlhub-server/internal/handler/api"
)

type fakePlanRow struct {
	id         int64
	name       string
	planType   string
	isActive   int64
	deleted    bool
	months     int64
	monthly    int64
	period     int64
	total      int64
	price      string
	resetPrice string
}

type fakePlanDBState struct {
	mu           sync.Mutex
	plans        map[int64]fakePlanRow
	userPlanID   map[uint64]sql.NullInt64
	updateCalled bool
}

type fakePlanDriver struct {
	state *fakePlanDBState
}

func (d *fakePlanDriver) Open(string) (driver.Conn, error) {
	return &fakePlanConn{state: d.state}, nil
}

type fakePlanConn struct {
	state *fakePlanDBState
}

func (c *fakePlanConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not implemented") }
func (c *fakePlanConn) Close() error                        { return nil }
func (c *fakePlanConn) Begin() (driver.Tx, error)           { return &fakePlanTx{}, nil }

type fakePlanTx struct{}

func (*fakePlanTx) Commit() error   { return nil }
func (*fakePlanTx) Rollback() error { return nil }

func (c *fakePlanConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	q := strings.ToLower(query)
	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	if strings.Contains(q, "from users") {
		uid := uint64(args[0].Value.(int64))
		old := c.state.userPlanID[uid]
		var val driver.Value
		if old.Valid {
			val = old.Int64
		}
		return &fakePlanRows{cols: []string{"plan_id"}, rows: [][]driver.Value{{val}}}, nil
	}

	if strings.Contains(q, "from plans") {
		pid := args[0].Value.(int64)
		p, ok := c.state.plans[pid]
		if !ok {
			return &fakePlanRows{cols: []string{"id"}}, nil
		}
		// Only enforce soft-delete filter when the query actually checks deleted_at IS NULL.
		if p.deleted && strings.Contains(q, "deleted_at is null") {
			return &fakePlanRows{cols: []string{"id"}}, nil
		}
		return &fakePlanRows{
			cols: []string{"id", "name", "type", "is_active", "months", "monthly_traffic", "period_traffic", "total_traffic", "price", "reset_price", "include_local"},
			rows: [][]driver.Value{{
				p.id, p.name, p.planType, p.isActive, p.months, p.monthly, p.period, p.total, p.price, p.resetPrice, int64(1),
			}},
		}, nil
	}

	return &fakePlanRows{cols: []string{"count"}, rows: [][]driver.Value{{int64(1)}}}, nil
}

func (c *fakePlanConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	q := strings.ToLower(query)
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	if strings.Contains(q, "update users") {
		c.state.updateCalled = true
	}
	return driver.RowsAffected(1), nil
}

type fakePlanRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *fakePlanRows) Columns() []string { return r.cols }
func (r *fakePlanRows) Close() error      { return nil }
func (r *fakePlanRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

var (
	fakeDriverOnce sync.Once
	fakeDriverInst = &fakePlanDriver{}
)

func openFakePlanDB(t *testing.T, st *fakePlanDBState) *sql.DB {
	t.Helper()
	fakeDriverOnce.Do(func() {
		sql.Register("fake_openapi_plan_db", fakeDriverInst)
	})
	fakeDriverInst.state = st
	db, err := sql.Open("fake_openapi_plan_db", "")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestActivatePlanRejectsSoftDeletedPlan(t *testing.T) {
	st := &fakePlanDBState{
		plans: map[int64]fakePlanRow{
			10: {
				id:         10,
				name:       "已软删套餐",
				planType:   "period",
				isActive:   1,
				deleted:    true,
				months:     1,
				monthly:    1024,
				period:     1024,
				price:      "9.90",
				resetPrice: "0",
			},
		},
		userPlanID: map[uint64]sql.NullInt64{1: {}},
	}
	db := openFakePlanDB(t, st)
	svc := &Service{
		db:       db,
		payStore: api.NewPaymentSQLStore(db),
		logger:   log.New(io.Discard, "", 0),
		now:      func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) },
	}

	err := svc.activatePlan(context.Background(), 1, 10)
	if !errors.Is(err, ErrPlanNotFound) {
		t.Fatalf("expected ErrPlanNotFound for soft-deleted plan, got: %v", err)
	}
	if st.updateCalled {
		t.Fatal("expected user plan fields NOT to be updated when plan is soft-deleted")
	}
}

func TestActivatePlanSucceedsForActivePlan(t *testing.T) {
	st := &fakePlanDBState{
		plans: map[int64]fakePlanRow{
			11: {
				id:         11,
				name:       "在售套餐",
				planType:   "period",
				isActive:   1,
				deleted:    false,
				months:     1,
				monthly:    1024,
				period:     1024,
				price:      "9.90",
				resetPrice: "0",
			},
		},
		userPlanID: map[uint64]sql.NullInt64{2: {}},
	}
	db := openFakePlanDB(t, st)
	svc := &Service{
		db:       db,
		payStore: api.NewPaymentSQLStore(db),
		logger:   log.New(io.Discard, "", 0),
		now:      func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) },
	}

	if err := svc.activatePlan(context.Background(), 2, 11); err != nil {
		t.Fatalf("expected active plan activation to succeed, got: %v", err)
	}
	if !st.updateCalled {
		t.Fatal("expected user plan fields to be updated for active plan")
	}
}
