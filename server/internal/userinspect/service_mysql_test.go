package userinspect

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

const testGiB int64 = 1024 * 1024 * 1024

var inspectSchemaSeq atomic.Int64

var inspectMonthlyUsedBytes int64 = 389*testGiB + (2*testGiB)/5

func inspectDSN(schema string) string {
	base := os.Getenv("USERINSPECT_TEST_DSN")
	if base == "" {
		base = "root:@tcp(127.0.0.1:3306)/?timeout=3s"
	}
	slash := strings.LastIndex(base, "/")
	head := base
	if slash >= 0 {
		head = base[:slash+1]
	}
	return head + schema + "?charset=utf8mb4&parseTime=true&loc=UTC&multiStatements=true&timeout=3s"
}

func newInspectTestDB(t *testing.T) *sql.DB {
	t.Helper()
	admin, err := sql.Open("mysql", inspectDSN(""))
	if err != nil {
		t.Skipf("打不开 MySQL（%v），跳过巡查档案集成测试", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("连不上 MySQL（%v），跳过巡查档案集成测试", err)
	}
	t.Cleanup(func() { admin.Close() })

	schema := fmt.Sprintf("ch_userinspect_%d_%d", os.Getpid(), inspectSchemaSeq.Add(1))
	if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + schema + "`"); err != nil {
		t.Fatalf("清理测试库失败: %v", err)
	}
	if _, err := admin.Exec("CREATE DATABASE `" + schema + "` DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci"); err != nil {
		t.Fatalf("建测试库失败: %v", err)
	}
	t.Cleanup(func() {
		again, err := sql.Open("mysql", inspectDSN(""))
		if err != nil {
			return
		}
		defer again.Close()
		_, _ = again.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
	})

	db, err := sql.Open("mysql", inspectDSN(schema))
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	schemaSQL, err := os.ReadFile(filepath.Join("..", "..", "schema", "schema.sql"))
	if err != nil {
		t.Fatalf("读取 schema.sql 失败: %v", err)
	}
	if _, err := db.Exec(string(schemaSQL)); err != nil {
		t.Fatalf("初始化 schema 失败: %v", err)
	}
	return db
}

func seedInspectFixture(t *testing.T, db *sql.DB) {
	t.Helper()
	mustExec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatalf("执行失败: %v\nSQL: %s", err, query)
		}
	}
	mustExec(`INSERT INTO plans (id, name, type, months, monthly_traffic, include_local, is_active)
		VALUES (5, '标准版', 'period', 1, ?, 1, 1)`, 1000*testGiB)
	mustExec(`INSERT INTO users
		(id, email, password, token, uuid, protocol, plan_id, traffic_limit, traffic_used,
		 monthly_traffic_used, monthly_traffic_limit, next_traffic_reset_at, expired_at, balance,
		 enabled, dispatch_all, created_at, updated_at)
		VALUES (10, 'alice@example.com', 'SUPER_SECRET_PASSWORD', 'SECRET_TOKEN_123',
		 'SECRET-UUID-0000-0000-000000000010', 'vless', 5, ?, ?, ?, ?, ?, ?, -150, 1, 0, NOW(), NOW())`,
		100*testGiB, 5*testGiB, inspectMonthlyUsedBytes, 1000*testGiB,
		time.Date(2026, 12, 30, 16, 0, 0, 0, time.UTC), time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC))
	mustExec(`INSERT INTO users
		(id, email, password, token, uuid, protocol, enabled, dispatch_all, balance, created_at, updated_at)
		VALUES (20, 'bob@example.com', 'SECRET_PASSWORD_BOB', 'SECRET_TOKEN_BOB',
		 'SECRET-UUID-0000-0000-000000000020', 'vless', 0, 0, 0, NOW(), NOW())`)
	mustExec(`INSERT INTO access_tokens (user_id, token, expires_at, created_at, updated_at)
		VALUES (10, 'ACCESS_TOKEN_SECRET', DATE_ADD(NOW(), INTERVAL 1 DAY), NOW(), NOW())`)
	mustExec(`INSERT INTO nodes (id, name, host, port, enabled, status) VALUES
		(1, '香港 01', 'hk.example.com', 443, 1, 'online'),
		(2, '日本 01', 'jp.example.com', 443, 1, 'online')`)
	const insertHistory = `INSERT INTO user_traffic_daily_history
		(user_id, node_id, user_name, node_name, date, up_delta, down_delta, weighted_delta, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, NOW(), NOW())`
	mustExec(insertHistory, 10, 1, "alice@example.com", "香港 01", "2026-12-28", 30*testGiB, 70*testGiB, 120*testGiB)
	mustExec(insertHistory, 10, 1, "alice@example.com", "香港 01", "2026-12-29", 10*testGiB, 20*testGiB, 60*testGiB)
	mustExec(insertHistory, 10, 2, "alice@example.com", "日本 01", "2026-12-29", 5*testGiB, 15*testGiB, 40*testGiB)
	mustExec(insertHistory, 99, 1, "other@example.com", "香港 01", "2026-12-29", 900*testGiB, 99*testGiB, 999*testGiB)
	mustExec("DELETE FROM nodes WHERE id = 2")
	mustExec("INSERT INTO user_nodes (user_id, node_id) VALUES (10, 1)")
	mustExec(`INSERT INTO traffic_snapshots (user_id, node_id, upload, download, created_at, updated_at)
		VALUES (10, 1, 123, 456, NOW(), NOW())`)
	mustExec(`INSERT INTO client_hwids (user_id, hwid, os, device_model, first_seen_at, last_seen_at, request_count)
		VALUES (10, 'HWID-TEST-1', 'Windows', 'ThinkBook', NOW(), NOW(), 7)`)
	mustExec(`INSERT INTO orders
		(id, order_no, user_id, order_type, plan_id, plan_name_snapshot, amount, currency, status,
		 trade_no, payment_metadata, paid_at, created_at)
		VALUES (1, 'ORD-PAID-1', 10, 'plan', 5, '标准版', 99.00, 'CNY', 'paid',
		 'TRADE_NO_SECRET', '{"secret":"PAY_META_SECRET"}', NOW(), NOW()),
		(2, 'ORD-PENDING-2', 10, 'plan', 5, '标准版', 10.00, 'CNY', 'pending', NULL, NULL, NULL, NOW())`)
	mustExec(`INSERT INTO balance_logs (user_id, amount, type, order_id, balance_after, note, created_at)
		VALUES (10, -150, 'consume', 1, -150, '测试扣费', NOW())`)
	mustExec(`INSERT INTO affiliate_rebates (inviter_id, invitee_id, order_id, order_no, amount, rate, created_at)
		VALUES (10, 20, 1, 'ORD-PAID-1', 990, 0.1000, NOW())`)
	mustExec(`INSERT INTO discount_codes
		(code, source, user_id, discount, max_uses, used_count, max_uses_per_user, status, created_at)
		VALUES ('OWNED-CODE-10', 'invite', 10, 0.90, 1, 0, 1, 'active', NOW())`)
	mustExec(`INSERT INTO giftcards (code, name, value, status, used_by, used_at, created_at)
		VALUES ('GIFT-CODE-SECRET', '礼品卡', 5000, 'used', 10, NOW(), NOW())`)
}

func TestServiceDossierAggregatesAllRelatedDataAndRedactsCredentials(t *testing.T) {
	db := newInspectTestDB(t)
	seedInspectFixture(t, db)
	svc := NewService(db)
	now := time.Date(2026, 12, 30, 4, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }

	d, err := svc.GetUser(context.Background(), "10", 30)
	if err != nil {
		t.Fatalf("GetUser 失败: %v", err)
	}
	if d.Account.ID != 10 || d.Account.Email != "alice@example.com" || !d.Account.Enabled {
		t.Fatalf("账户段不对: %+v", d.Account)
	}
	if d.Plan == nil || d.Plan.Name != "标准版" || d.Plan.Type != "period" || !d.Plan.IncludeLocal {
		t.Fatalf("套餐段不对: %+v", d.Plan)
	}
	if d.Usage.CycleKind != "period" || d.Usage.CycleUsedBytes != inspectMonthlyUsedBytes ||
		d.Usage.CycleLimitBytes != 1000*testGiB || d.Usage.ThirtyDayBytes != 220*testGiB {
		t.Fatalf("用量口径不对: %+v", d.Usage)
	}
	if d.Traffic.From != "2026-12-01" || d.Traffic.To != "2026-12-30" || len(d.Traffic.Daily) != 30 {
		t.Fatalf("流量窗口不对: from=%s to=%s daily=%d", d.Traffic.From, d.Traffic.To, len(d.Traffic.Daily))
	}
	var dec29 DailyUsage
	for _, day := range d.Traffic.Daily {
		if day.Date == "2026-12-29" {
			dec29 = day
		}
	}
	if dec29.WeightedBytes != 100*testGiB || dec29.UpBytes != 15*testGiB || dec29.DownBytes != 35*testGiB {
		t.Fatalf("12/29 聚合不对: %+v", dec29)
	}
	if len(d.Traffic.Nodes) != 2 || d.Traffic.Nodes[0].Name != "香港 01" ||
		d.Traffic.Nodes[0].WeightedBytes != 180*testGiB || d.Traffic.Nodes[0].Deleted {
		t.Fatalf("节点排行不对: %+v", d.Traffic.Nodes)
	}
	if d.Traffic.Nodes[1].Name != "日本 01" || !d.Traffic.Nodes[1].Deleted || d.Traffic.Nodes[1].WeightedBytes != 40*testGiB {
		t.Fatalf("删除节点应保留历史名称: %+v", d.Traffic.Nodes[1])
	}
	if d.Balance.BalanceCents != -150 || len(d.Balance.RecentLogs) != 1 || d.Balance.RecentLogs[0].AmountCents != -150 {
		t.Fatalf("余额段不对: %+v", d.Balance)
	}
	if d.Orders.Total != 2 || len(d.Orders.Items) != 2 {
		t.Fatalf("订单段不对: total=%d items=%d", d.Orders.Total, len(d.Orders.Items))
	}
	if len(d.AssignedNodes) != 1 || d.AssignedNodes[0].NodeID != 1 {
		t.Fatalf("绑定节点段不对: %+v", d.AssignedNodes)
	}
	if len(d.Snapshots) != 1 || d.Snapshots[0].Upload != 123 || d.Snapshots[0].Download != 456 {
		t.Fatalf("快照段不对: %+v", d.Snapshots)
	}
	if len(d.Devices) != 1 || d.Devices[0].HWID != "HWID-TEST-1" || d.Devices[0].RequestCount != 7 {
		t.Fatalf("设备段不对: %+v", d.Devices)
	}
	if d.Rebates.AsInviterTotalCents != 990 || len(d.Rebates.Recent) != 1 || d.Rebates.Recent[0].Side != "inviter" {
		t.Fatalf("返佣段不对: %+v", d.Rebates)
	}
	if len(d.Codes) != 1 || d.Codes[0].Code != "OWNED-CODE-10" {
		t.Fatalf("卡码段不对: %+v", d.Codes)
	}
	if len(d.GiftcardsUsed) != 1 || d.GiftcardsUsed[0].Name != "礼品卡" || d.GiftcardsUsed[0].ValueCents != 5000 {
		t.Fatalf("礼品卡段不对: %+v", d.GiftcardsUsed)
	}
	if !d.GeneratedAt.Equal(now) || d.Timezone != "Asia/Shanghai" {
		t.Fatalf("元信息不对: %s %s", d.GeneratedAt, d.Timezone)
	}
	if strings.Join(d.RedactedFields, ",") != "password,token,uuid,access_tokens" {
		t.Fatalf("脱敏字段声明不对: %v", d.RedactedFields)
	}

	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	text := string(raw)
	for _, secret := range []string{
		"SUPER_SECRET_PASSWORD", "SECRET_TOKEN_123", "SECRET-UUID-0000", "ACCESS_TOKEN_SECRET",
		"SECRET_PASSWORD_BOB", "SECRET_TOKEN_BOB", "TRADE_NO_SECRET", "PAY_META_SECRET", "GIFT-CODE-SECRET",
	} {
		if strings.Contains(text, secret) {
			t.Fatalf("巡查输出泄漏了凭据 %q", secret)
		}
	}
	for _, key := range []string{`"trade_no":`, `"payment_metadata":`, `"password":`, `"uuid":`, `"token":`} {
		if strings.Contains(text, key) {
			t.Fatalf("巡查输出不应包含字段 %s", key)
		}
	}

	byEmail, err := svc.GetUser(context.Background(), "alice@example.com", 30)
	if err != nil || byEmail.Account.ID != 10 {
		t.Fatalf("按精确邮箱查询失败: %v %+v", err, byEmail.Account)
	}
}

func TestServiceListAndAuditPages(t *testing.T) {
	db := newInspectTestDB(t)
	seedInspectFixture(t, db)
	svc := NewService(db)
	now := time.Date(2026, 12, 30, 4, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }

	page, err := svc.ListUsers(context.Background(), UserFilter{Query: "alice", Limit: 20})
	if err != nil {
		t.Fatalf("ListUsers 失败: %v", err)
	}
	if page.Total != 1 || len(page.Users) != 1 || page.Users[0].ID != 10 ||
		page.Users[0].PlanName != "标准版" || page.Users[0].MonthlyUsedBytes != inspectMonthlyUsedBytes {
		t.Fatalf("用户搜索/摘要不对: %+v", page)
	}

	first, err := svc.AuditUsers(context.Background(), AuditQuery{Limit: 1})
	if err != nil {
		t.Fatalf("AuditUsers 第一页失败: %v", err)
	}
	if first.TotalUsers != 2 || first.Returned != 1 || !first.HasMore || first.NextCursor == nil || *first.NextCursor != 10 {
		t.Fatalf("第一页游标不对: %+v", first)
	}
	u := first.Users[0]
	if u.ID != 10 || u.OrderCount != 2 || u.PaidAmount != "99.00" || u.BoundNodeCount != 1 ||
		u.HistoryDays != 2 || u.HistoryBytes != 220*testGiB || u.LastTrafficDate == nil || *u.LastTrafficDate != "2026-12-29" {
		t.Fatalf("全量审查聚合不对: %+v", u)
	}
	if !containsString(u.RiskFlags, "negative_balance") {
		t.Fatalf("应标记负余额: %v", u.RiskFlags)
	}

	second, err := svc.AuditUsers(context.Background(), AuditQuery{AfterID: *first.NextCursor, Limit: 1})
	if err != nil {
		t.Fatalf("AuditUsers 第二页失败: %v", err)
	}
	if second.Returned != 1 || second.HasMore || len(second.Users) != 1 || second.Users[0].ID != 20 {
		t.Fatalf("第二页游标不对: %+v", second)
	}
	for _, flag := range []string{"disabled", "no_plan"} {
		if !containsString(second.Users[0].RiskFlags, flag) {
			t.Fatalf("用户 20 应标记 %s: %v", flag, second.Users[0].RiskFlags)
		}
	}

	if _, err := svc.GetUser(context.Background(), "99999", 30); err == nil {
		t.Fatalf("不存在的用户应报错")
	}
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
