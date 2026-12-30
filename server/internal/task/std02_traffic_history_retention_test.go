package task

import (
	"context"
	"testing"
	"time"
)

// TestTrafficHistoryRetentionKeepsThirtyBusinessDays 验证产品历史表按北京时间自然日滚动保留：
// 保留 30 天（含今天）时，2026-12-30 的边界是 2026-12-01；11-30 必须删除，12-01 与今天保留。
// 旧审计归档不参与清理。
func TestTrafficHistoryRetentionKeepsThirtyBusinessDays(t *testing.T) {
	t.Setenv("PANEL_BUSINESS_TIMEZONE", "")
	db := newStd02TaskDB(t, "traffic_history_retention")
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	r := NewCommandRunner(CommandDeps{DB: db, Now: func() time.Time { return now }, Logf: func(string, ...any) {}}).(*commandRunner)

	const ins = `INSERT INTO user_traffic_daily_history
		(user_id,node_id,user_name,node_name,date,up_delta,down_delta,weighted_delta,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,NOW(),NOW())`
	mustExecTask(t, db, ins, 1, 1, "a@example.com", "HK-01", "2026-11-30", 1, 1, 1)
	mustExecTask(t, db, ins, 1, 1, "a@example.com", "HK-01", "2026-12-01", 2, 2, 2)
	mustExecTask(t, db, ins, 1, 1, "a@example.com", "HK-01", "2026-12-30", 3, 3, 3)
	mustExecTask(t, db, `INSERT INTO user_traffic_daily_archive
		(user_id,node_id,user_name,node_name,date,up_delta,down_delta,weighted_delta,archived_at)
		VALUES (1,1,'a@example.com','old','2026-01-01',1,1,1,NOW())`)

	if err := r.runRetentionPurge(context.Background(), map[string]string{"--dry-run": "1"}); err != nil {
		t.Fatalf("dry-run 失败: %v", err)
	}
	if n := countRows(t, db, "SELECT COUNT(*) FROM user_traffic_daily_history"); n != 3 {
		t.Fatalf("dry-run 不应删除历史，剩 %d 行", n)
	}

	if err := r.runRetentionPurge(context.Background(), nil); err != nil {
		t.Fatalf("retention:purge 失败: %v", err)
	}
	if n := countRows(t, db, "SELECT COUNT(*) FROM user_traffic_daily_history WHERE date='2026-11-30'"); n != 0 {
		t.Fatal("早于 30 天窗口的业务日未删除")
	}
	if n := countRows(t, db, "SELECT COUNT(*) FROM user_traffic_daily_history"); n != 2 {
		t.Fatalf("30 天窗口边界被误删，剩 %d 行（期望 12-01 / 12-30 两行）", n)
	}
	if n := countRows(t, db, "SELECT COUNT(*) FROM user_traffic_daily_archive"); n != 1 {
		t.Fatal("旧审计归档被误删")
	}
}
