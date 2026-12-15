package admin

// 支付配置删除保护（pay2a）回归：
//
// orders.payment_config_id 是 ON DELETE SET NULL。删掉仍被 pending 订单引用的配置，
// 在途订单的 configForOrder 会返回 nil —— 用户付了钱也拿不到支付链接/无法回调。
// 修法：DeletePayment 带 NOT EXISTS 条件原子删除；命中未删则返回 ErrPaymentConfigInUse。
//
// 变异测试锚点：把 DELETE 里的 NOT EXISTS 条件去掉，TestDeletePaymentRejectsPendingOrder
// 会看到 err=nil 且配置被删（变红）。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	_ "github.com/go-sql-driver/mysql"
)

func pay2aAdminDSN() string {
	if dsn := os.Getenv("PAY2A_MYSQL_DSN"); dsn != "" {
		return dsn
	}
	return "root:@tcp(127.0.0.1:3306)/?timeout=3s"
}

// pay2aAdminWithSchema 把 DSN 的默认库换成 schema 并补 parseTime/loc（与生产一致）。
func pay2aAdminWithSchema(dsn, schema string) string {
	slash := strings.LastIndex(dsn, "/")
	if slash < 0 {
		return dsn
	}
	head := dsn[:slash+1]
	tail := ""
	if q := strings.Index(dsn[slash:], "?"); q >= 0 {
		tail = dsn[slash+q:]
	}
	sep := "?"
	if strings.Contains(tail, "?") {
		sep = "&"
	}
	return head + schema + tail + sep + "parseTime=true&loc=UTC"
}

func newPay2aAdminDB(t *testing.T, caseName string) *sql.DB {
	t.Helper()
	dsn := pay2aAdminDSN()
	admin, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Skipf("打不开 MySQL（%v），跳过", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("连不上 MySQL（%v），跳过", err)
	}
	t.Cleanup(func() { admin.Close() })

	schema := fmt.Sprintf("ch_pay2a_admin_%s_%d", caseName, os.Getpid())
	if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + schema + "`"); err != nil {
		t.Fatalf("清理旧测试库失败: %v", err)
	}
	if _, err := admin.Exec("CREATE DATABASE `" + schema + "` DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci"); err != nil {
		t.Fatalf("建测试库失败: %v", err)
	}
	t.Cleanup(func() {
		a, err := sql.Open("mysql", dsn)
		if err != nil {
			return
		}
		defer a.Close()
		_, _ = a.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
	})

	db, err := sql.Open("mysql", pay2aAdminWithSchema(dsn, schema))
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Ping(); err != nil {
		t.Fatalf("测试库 ping 失败: %v", err)
	}
	ddl := []string{
		`CREATE TABLE payment_configs (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			PRIMARY KEY (id)
		) ENGINE=InnoDB`,
		`CREATE TABLE orders (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			status varchar(16) NOT NULL DEFAULT 'pending',
			payment_config_id bigint unsigned DEFAULT NULL,
			PRIMARY KEY (id)
		) ENGINE=InnoDB`,
	}
	for _, stmt := range ddl {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("建表失败: %v\nSQL: %s", err, stmt)
		}
	}
	return db
}

// TestDeletePaymentRejectsPendingOrder：仍有 pending 订单引用时拒绝删除，配置保留。
func TestDeletePaymentRejectsPendingOrder(t *testing.T) {
	db := newPay2aAdminDB(t, "pending")
	if _, err := db.Exec("INSERT INTO payment_configs (id) VALUES (1)"); err != nil {
		t.Fatalf("造配置失败: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO orders (status, payment_config_id) VALUES ('pending', 1)`); err != nil {
		t.Fatalf("造 pending 订单失败: %v", err)
	}
	store := NewPaymentSQLStore(db)
	if err := store.DeletePayment(context.Background(), 1); !errors.Is(err, ErrPaymentConfigInUse) {
		t.Fatalf("仍有 pending 订单引用时应返回 ErrPaymentConfigInUse，实际: %v", err)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM payment_configs WHERE id = 1").Scan(&n); err != nil {
		t.Fatalf("查配置失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("被拒后配置不应被删除，实际行数 %d", n)
	}

	// 订单不再是 pending 后可以正常删除（已支付/已过期订单走 ON DELETE SET NULL 无妨）。
	if _, err := db.Exec(`UPDATE orders SET status = 'paid' WHERE payment_config_id = 1`); err != nil {
		t.Fatalf("改订单状态失败: %v", err)
	}
	if err := store.DeletePayment(context.Background(), 1); err != nil {
		t.Fatalf("没有 pending 引用时应允许删除，实际: %v", err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM payment_configs WHERE id = 1").Scan(&n); err != nil {
		t.Fatalf("查配置失败: %v", err)
	}
	if n != 0 {
		t.Fatalf("应已删除配置，实际行数 %d", n)
	}
}

// paymentDeleteErrStore 只覆盖 DELETE 路径：PaymentByID 返回一行、DeletePayment 回 ErrPaymentConfigInUse。
type paymentDeleteErrStore struct{}

func (paymentDeleteErrStore) PaymentsAll(context.Context) ([]PaymentRow, error) { return nil, nil }
func (paymentDeleteErrStore) PaymentByID(_ context.Context, id uint64) (*PaymentRow, error) {
	return &PaymentRow{ID: id, Name: "网关A"}, nil
}
func (paymentDeleteErrStore) CreatePayment(context.Context, PaymentWrite) (*PaymentRow, error) {
	return nil, nil
}
func (paymentDeleteErrStore) UpdatePayment(context.Context, uint64, PaymentWrite) (*PaymentRow, error) {
	return nil, nil
}
func (paymentDeleteErrStore) DeletePayment(context.Context, uint64) error {
	return ErrPaymentConfigInUse
}

// TestPaymentDestroyMapsInUseTo400：handler 把 ErrPaymentConfigInUse 映射成业务 400 提示。
func TestPaymentDestroyMapsInUseTo400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	NewPaymentDomain(PaymentDeps{Store: paymentDeleteErrStore{}}).Register(engine.Group("/admin-api"))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/admin-api/payments/1", nil)
	engine.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("HTTP 状态 = %d，期望 400；body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析响应失败: %v body=%s", err, rec.Body.String())
	}
	if out.Code == 0 || out.Msg == "" {
		t.Fatalf("应返回非 0 业务码与提示，实际 code=%d msg=%q", out.Code, out.Msg)
	}
}
