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

	"github.com/gin-gonic/gin"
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

func (c *otpReqConn) Prepare(string) (driver.Stmt, error) {
	return nil, fmt.Errorf("不支持 Prepare")
}
func (c *otpReqConn) Close() error              { return nil }
func (c *otpReqConn) Begin() (driver.Tx, error) { return nil, fmt.Errorf("不支持事务") }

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

// TestLoginConfigData_Shape 锁定 login-config 的字段集合：真实响应与路由层反枚举的
// 假响应都走 LoginConfigData，这里用「黄金键集合」断言，防止以后新增字段时只改一边，
// 导致真假响应形状不一致——那本身就会变成识别真实后台前缀的指纹。
func TestLoginConfigData_Shape(t *testing.T) {
	data := LoginConfigData("", "", "", "", "", false)
	want := []string{
		"provider", "fallback", "turnstile_site_key", "cap_endpoint",
		"cap_site_key", "turnstile_enabled", "otp_required",
	}
	if len(data) != len(want) {
		t.Fatalf("login-config 字段数 = %d，期望 %d：%v", len(data), len(want), keysOf(data))
	}
	for _, k := range want {
		if _, ok := data[k]; !ok {
			t.Fatalf("login-config 缺少字段 %q（真/假响应必须同形状）", k)
		}
	}
	// 全空入参（假响应就用这一组）下两个布尔都必须是 false。
	if data["turnstile_enabled"] != false || data["otp_required"] != false {
		t.Fatalf("空入参下 turnstile_enabled/otp_required 应为 false，实际 %v / %v",
			data["turnstile_enabled"], data["otp_required"])
	}
	// provider=turnstile、otp=true 时两个派生值都必须为 true。
	if g := LoginConfigData("turnstile", "", "sitekey", "", "", true); g["turnstile_enabled"] != true || g["otp_required"] != true {
		t.Fatalf("turnstile + otp=true 派生错误: %v", g)
	}
}

func keysOf(m gin.H) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
