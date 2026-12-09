package admin

// LoginConfig 的 otp_required 字段：站点是否有管理员开启了谷歌 2FA。
//
// 登录页据此在首屏就展示验证码框，避免「先提交被拒、框才出现、再提交」的
// 二次校验。这里用最低成本的假 driver 覆盖三种情形：有 2FA / 无 2FA / 未接线。

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"sync"
	"testing"
)

var (
	otpReqDBMu  sync.Mutex
	otpReqDBID  int
	otpReqDBHit = map[string]int{} // dsn -> 返回行数（1 = 有管理员开了 2FA，0 = 没有）
	otpReqOnce  sync.Once
)

func init() {
	otpReqOnce.Do(func() { sql.Register("otpreqtest", otpReqDriver{}) })
}

// openOTPReqDB 造一个只会回答「SELECT 1 ... google2fa_enabled = 1 LIMIT 1」的假库。
func openOTPReqDB(t *testing.T, rows int) *sql.DB {
	t.Helper()
	otpReqDBMu.Lock()
	otpReqDBID++
	dsn := fmt.Sprint(otpReqDBID)
	otpReqDBHit[dsn] = rows
	otpReqDBMu.Unlock()

	db, err := sql.Open("otpreqtest", dsn)
	if err != nil {
		t.Fatalf("打开假库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

type otpReqDriver struct{}

func (otpReqDriver) Open(dsn string) (driver.Conn, error) {
	otpReqDBMu.Lock()
	rows, ok := otpReqDBHit[dsn]
	otpReqDBMu.Unlock()
	if !ok {
		return nil, fmt.Errorf("未知假库 dsn=%s", dsn)
	}
	return &otpReqConn{rows: rows}, nil
}

type otpReqConn struct{ rows int }

func (c *otpReqConn) Prepare(string) (driver.Stmt, error) { return nil, fmt.Errorf("不支持 Prepare") }
func (c *otpReqConn) Close() error                       { return nil }
func (c *otpReqConn) Begin() (driver.Tx, error)          { return nil, fmt.Errorf("不支持事务") }

func (c *otpReqConn) QueryContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	return &otpReqRows{left: c.rows}, nil
}

type otpReqRows struct{ left int }

func (r *otpReqRows) Columns() []string { return []string{"1"} }
func (r *otpReqRows) Close() error      { return nil }
func (r *otpReqRows) Next(dest []driver.Value) error {
	if r.left <= 0 {
		return io.EOF
	}
	r.left--
	dest[0] = int64(1)
	return nil
}

func TestOtpRequired_TrueWhenAnyAdminEnabled(t *testing.T) {
	h := &AdminAuthRoutes{db: openOTPReqDB(t, 1)}
	if !h.otpRequired(context.Background()) {
		t.Fatal("有管理员开了 2FA 时 otp_required 应为 true")
	}
}

func TestOtpRequired_FalseWhenNoAdminEnabled(t *testing.T) {
	h := &AdminAuthRoutes{db: openOTPReqDB(t, 0)}
	if h.otpRequired(context.Background()) {
		t.Fatal("没有管理员开 2FA 时 otp_required 应为 false")
	}
}

func TestOtpRequired_FalseWhenDBUnwired(t *testing.T) {
	h := &AdminAuthRoutes{db: nil}
	if h.otpRequired(context.Background()) {
		t.Fatal("db 未接线时 otp_required 应回落 false（不挡没开 2FA 的站）")
	}
}
