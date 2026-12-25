package admin

// 后台改套餐触发旧套餐清理的集成测试：真连 MySQL、生产完整 schema。
//
// 场景：
//  1. 用户当前绑着已软删除的旧套餐，只改邮箱（套餐不变）→ 允许，旧套餐保留；
//  2. 改到新套餐 → 旧套餐已无用户引用且已软删除，立即被物理删除；
//  3. 不能把用户改到另一个「已软删除」套餐。

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"controlhub-server/internal/planpurge"

	"github.com/gin-gonic/gin"
	_ "github.com/go-sql-driver/mysql"
)

// newAdminFullSchemaDB 建一个生产 schema 全表的独立测试库（与 std02 同一份 schema.sql）。
func newAdminFullSchemaDB(t *testing.T, caseName string) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ADMIN_MYSQL_DSN")
	if dsn == "" {
		dsn = "root:@tcp(127.0.0.1:3306)/?timeout=3s"
	}
	schema := fmt.Sprintf("ch_admin_psd_%s_%d", caseName, os.Getpid())
	if len(schema) > 64 {
		schema = schema[:64]
	}
	admin, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Skipf("打不开 MySQL（%v），跳过后台改套餐清理集成测试", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("连不上 MySQL（%v），跳过后台改套餐清理集成测试", err)
	}
	t.Cleanup(func() { admin.Close() })
	for _, q := range []string{
		"DROP DATABASE IF EXISTS `" + schema + "`",
		"CREATE DATABASE `" + schema + "` DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci",
	} {
		if _, err := admin.Exec(q); err != nil {
			t.Fatalf("准备测试库失败（%q）: %v", q, err)
		}
	}
	t.Cleanup(func() {
		a, err := sql.Open("mysql", dsn)
		if err != nil {
			return
		}
		defer a.Close()
		_, _ = a.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
	})
	slash := strings.LastIndex(dsn, "/")
	dbDSN := dsn[:slash+1] + schema + "?charset=utf8mb4&collation=utf8mb4_unicode_ci&parseTime=true&loc=UTC&timeout=3s"
	db, err := sql.Open("mysql", dbDSN)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	db.SetMaxOpenConns(8)
	t.Cleanup(func() { db.Close() })

	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller 失败")
	}
	schemaPath := filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "schema", "schema.sql")
	raw, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("读生产 schema 失败（%s）: %v", schemaPath, err)
	}
	var stmts []string
	var cur []string
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "--") {
			continue
		}
		cur = append(cur, line)
		if strings.HasSuffix(trimmed, ";") {
			stmt := strings.TrimSuffix(strings.TrimSpace(strings.Join(cur, "\n")), ";")
			if stmt != "" {
				stmts = append(stmts, stmt)
			}
			cur = nil
		}
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("建表失败: %v\n语句: %s", err, stmt)
		}
	}
	// 生产库启动时会由 ensureSchema 给老表补这几列；schema.sql 本身没带，
	// 这里按同样的定义补齐，保证测试库与运行时一致。
	// dispatch_all 自 2026-12-25 起已写进 schema.sql（与 ensureSchema 对齐）；
	// 保留补列以模拟老库升级，重复列错误忽略。
	if _, err := db.Exec(`ALTER TABLE users ADD COLUMN dispatch_all tinyint(1) NOT NULL DEFAULT 0
		COMMENT '1=全节点下发（跳过组级均衡，调试用），0=每组一台'`); err != nil &&
		!strings.Contains(err.Error(), "Duplicate column name") {
		t.Fatalf("补齐 users.dispatch_all 失败: %v", err)
	}
	return db
}

func TestPlanSoftDeleteAdminUserSwitchTriggersPurge(t *testing.T) {
	db := newAdminFullSchemaDB(t, "switch")
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	planSDMustExec(t, db, `INSERT INTO plans (id, name, price, type, months, monthly_traffic, period_traffic,
		is_active, include_local, created_at, updated_at, deleted_at)
		VALUES (1, '定制旧套餐', 10.00, 'period', 3, 1073741824, 3221225472, 0, 1, ?, ?, ?)`,
		now, now, now)
	planSDMustExec(t, db, `INSERT INTO plans (id, name, price, type, months, monthly_traffic, period_traffic,
		is_active, include_local, created_at, updated_at)
		VALUES (2, '新套餐', 20.00, 'period', 1, 1073741824, 1073741824, 1, 1, ?, ?)`, now, now)
	planSDMustExec(t, db, `INSERT INTO plans (id, name, price, type, months, monthly_traffic, period_traffic,
		is_active, include_local, created_at, updated_at, deleted_at)
		VALUES (3, '另一个已删除套餐', 30.00, 'period', 1, 1073741824, 1073741824, 0, 1, ?, ?, ?)`,
		now, now, now)
	planSDMustExec(t, db, `INSERT INTO users (id, email, token, uuid, protocol, plan_id, enabled, created_at, updated_at)
		VALUES (1, 'old@example.com', 'sub_test_token_1', '11111111-1111-1111-1111-111111111111', 'vless', 1, 1, ?, ?)`,
		now, now)

	var purgeCalls []uint64
	engine := gin.New()
	gin.SetMode(gin.TestMode)
	NewUserDomain(UserDeps{
		Store: NewAdminUserSQLStore(db),
		Plans: NewPlanSQLStore(db),
		Now:   func() time.Time { return now },
		PurgePlan: func(ctx context.Context, planID uint64) error {
			purgeCalls = append(purgeCalls, planID)
			_, err := planpurge.PurgeIfUnused(ctx, db, planID)
			return err
		},
	}).Register(engine.Group("/admin-api"))

	// 1) 套餐不变（仍绑已删除旧套餐），只改邮箱：允许，旧套餐不删。
	resp := plan15Call(t, engine, http.MethodPut, "/admin-api/users/1",
		`{"email":"new@example.com","plan_id":1}`)
	if resp.Code != 0 {
		t.Fatalf("编辑仍绑已删除套餐的用户应允许: code=%d msg=%s", resp.Code, resp.Msg)
	}
	var planCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM plans WHERE id = 1").Scan(&planCount); err != nil {
		t.Fatal(err)
	}
	if planCount != 1 {
		t.Fatal("套餐未切换时不应删除旧套餐")
	}

	// 2) 改到另一个已删除套餐：拒绝，用户套餐不变。
	resp = plan15Call(t, engine, http.MethodPut, "/admin-api/users/1", `{"plan_id":3}`)
	if resp.Code == 0 {
		t.Fatal("不能把用户改到已软删除的套餐")
	}
	var userPlanID sql.NullInt64
	if err := db.QueryRow("SELECT plan_id FROM users WHERE id = 1").Scan(&userPlanID); err != nil {
		t.Fatal(err)
	}
	if !userPlanID.Valid || userPlanID.Int64 != 1 {
		t.Fatalf("被拒后用户套餐不应变化，实际 %v", userPlanID)
	}

	// 3) 改到正常新套餐：旧套餐无人引用且已软删 → 物理删除。
	resp = plan15Call(t, engine, http.MethodPut, "/admin-api/users/1", `{"plan_id":2}`)
	if resp.Code != 0 {
		t.Fatalf("改到新套餐失败: code=%d msg=%s", resp.Code, resp.Msg)
	}
	if len(purgeCalls) == 0 || purgeCalls[len(purgeCalls)-1] != 1 {
		t.Fatalf("换套餐后应尝试清理旧套餐 1，实际调用 = %v", purgeCalls)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM plans WHERE id = 1").Scan(&planCount); err != nil {
		t.Fatal(err)
	}
	if planCount != 0 {
		t.Fatal("最后一个用户切走后旧套餐应被物理删除")
	}
	if err := db.QueryRow("SELECT plan_id FROM users WHERE id = 1").Scan(&userPlanID); err != nil {
		t.Fatal(err)
	}
	if !userPlanID.Valid || userPlanID.Int64 != 2 {
		t.Fatalf("用户新套餐 = %v，期望 2", userPlanID)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM plans WHERE id = 2").Scan(&planCount); err != nil {
		t.Fatal(err)
	}
	if planCount != 1 {
		t.Fatal("新套餐被误删")
	}
}

func planSDMustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("执行失败: %v\nSQL: %s", err, query)
	}
}
