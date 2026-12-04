package nodeapi

// 验证「认领后超时未回执」的指令能被 ReclaimStale 退回 pending 并重新投递。
//
// 背景（线上真实事故）：ClaimPending 先把指令改成 acknowledged 再推送；若推送失败，
// 指令永久停在 acknowledged —— 既不会被再次认领（只捞 pending），也不会被清理
// （只删 success/failed）。后果是该节点的 upgrade 永远命中「已有升级指令在途」，
// 只能人工改库恢复。本测试锁定「超时后能自动回收」这一行为。

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

const reclaimDDL = `CREATE TABLE node_api_commands (
  id bigint(20) unsigned NOT NULL AUTO_INCREMENT,
  node_id bigint(20) unsigned NOT NULL,
  user_id bigint(20) unsigned DEFAULT NULL,
  action varchar(32) NOT NULL,
  payload longtext,
  status varchar(16) NOT NULL DEFAULT 'pending',
  result text,
  acknowledged_at timestamp NULL DEFAULT NULL,
  executed_at timestamp NULL DEFAULT NULL,
  created_at timestamp NULL DEFAULT NULL,
  updated_at timestamp NULL DEFAULT NULL,
  PRIMARY KEY (id),
  KEY idx_node_status (node_id, status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`

func newReclaimRepo(t *testing.T) (*Repo, func() time.Time) {
	t.Helper()

	schema := fmt.Sprintf("ch_reclaim_%d", os.Getpid())
	admin, err := sql.Open("mysql", region02TestDSN())
	if err != nil {
		t.Skipf("打不开 MySQL（%v），跳过指令回收测试", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("连不上 MySQL（%v），跳过指令回收测试", err)
	}
	t.Cleanup(func() { admin.Close() })

	if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + schema + "`"); err != nil {
		t.Fatalf("清理旧测试库失败: %v", err)
	}
	if _, err := admin.Exec("CREATE DATABASE `" + schema + "` DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci"); err != nil {
		t.Fatalf("建测试库失败: %v", err)
	}
	t.Cleanup(func() {
		a2, err := sql.Open("mysql", region02TestDSN())
		if err != nil {
			return
		}
		defer a2.Close()
		a2.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
	})

	db, err := sql.Open("mysql", region02WithSchema(region02TestDSN(), schema))
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	for _, stmt := range strings.Split(reclaimDDL, ";\n") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("建表失败: %v\nSQL: %s", err, stmt)
		}
	}

	// 固定「现在」，让超时判定可控
	now := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	repo := NewRepo(db)
	repo.Now = func() time.Time { return now }
	return repo, func() time.Time { return now }
}

// insertClaimed 插一条已认领（acknowledged）的指令，acknowledged_at 用给定时刻。
func insertClaimed(t *testing.T, db *sql.DB, nodeID int64, action string, ackedAt time.Time) int64 {
	t.Helper()
	res, err := db.Exec(
		"INSERT INTO node_api_commands (node_id, action, payload, status, acknowledged_at, created_at, updated_at) "+
			"VALUES (?, ?, '{}', 'acknowledged', ?, ?, ?)",
		nodeID, action, ackedAt.Format("2006-01-02 15:04:05"),
		ackedAt.Format("2006-01-02 15:04:05"), ackedAt.Format("2006-01-02 15:04:05"))
	if err != nil {
		t.Fatalf("插入指令失败: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("取 insert id 失败: %v", err)
	}
	return id
}

func commandStatus(t *testing.T, db *sql.DB, id int64) string {
	t.Helper()
	var st string
	if err := db.QueryRow("SELECT status FROM node_api_commands WHERE id = ?", id).Scan(&st); err != nil {
		t.Fatalf("查状态失败: %v", err)
	}
	return st
}

// TestReclaimStale_RecoversStuckCommand 是主用例：卡住的指令必须能被回收并重新认领。
func TestReclaimStale_RecoversStuckCommand(t *testing.T) {
	repo, nowFn := newReclaimRepo(t)
	ctx := context.Background()
	now := nowFn()

	// 模拟线上：指令在 1 小时前被认领，之后再无回执
	stuck := insertClaimed(t, repo.DB, 991306, "upgrade", now.Add(-time.Hour))

	// 回收前：这条孤儿指令**已经不算在途**（InFlightCount 与 ReclaimStale 同口径，
	// 超时即视为失效），所以「在途数」是 0 —— 但它仍占着 acknowledged 状态，
	// 既不会被 ClaimPending 捞到、也不会被清理，必须靠 ReclaimStale 救回来。
	// 这正是「在途计数」与「状态残留」两件事必须分开修的原因。
	inflight, err := repo.InFlightCount(ctx, 991306)
	if err != nil {
		t.Fatalf("InFlightCount 失败: %v", err)
	}
	if inflight != 0 {
		t.Fatalf("超时的孤儿指令不该算在途，实得 %d", inflight)
	}
	if st := commandStatus(t, repo.DB, stuck); st != StatusAcknowledged {
		t.Fatalf("回收前应仍是 acknowledged（卡住状态），实得 %s", st)
	}

	// 卡住的指令无法被认领 —— 这就是「升级永久卡死」的直接表现
	if claimed, err := repo.ClaimPending(ctx, 991306, 5); err != nil {
		t.Fatalf("ClaimPending 失败: %v", err)
	} else if len(claimed) != 0 {
		t.Fatalf("卡在 acknowledged 的指令不该被认领，实得 %d 条", len(claimed))
	}

	// 执行回收
	n, err := repo.ReclaimStale(ctx, 991306)
	if err != nil {
		t.Fatalf("ReclaimStale 失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("应回收 1 条，实得 %d", n)
	}
	if st := commandStatus(t, repo.DB, stuck); st != StatusPending {
		t.Fatalf("回收后状态应为 pending，实得 %s", st)
	}

	// 回收后能被重新认领 —— 这正是「升级不再卡死」的关键
	claimed, err := repo.ClaimPending(ctx, 991306, 5)
	if err != nil {
		t.Fatalf("ClaimPending 失败: %v", err)
	}
	if len(claimed) != 1 || claimed[0].ID != stuck {
		t.Fatalf("应重新认领到指令 #%d，实得 %+v", stuck, claimed)
	}
}

// TestReclaimStale_KeepsFreshCommand 保证「刚认领、还在正常执行」的指令不被误回收。
func TestReclaimStale_KeepsFreshCommand(t *testing.T) {
	repo, nowFn := newReclaimRepo(t)
	ctx := context.Background()
	now := nowFn()

	// 1 分钟前认领 —— 仍在正常执行窗口内
	fresh := insertClaimed(t, repo.DB, 991307, "upgrade", now.Add(-time.Minute))

	n, err := repo.ReclaimStale(ctx, 991307)
	if err != nil {
		t.Fatalf("ReclaimStale 失败: %v", err)
	}
	if n != 0 {
		t.Fatalf("不该回收新鲜指令，实回收 %d 条", n)
	}
	if st := commandStatus(t, repo.DB, fresh); st != StatusAcknowledged {
		t.Fatalf("新鲜指令状态应保持 acknowledged，实得 %s", st)
	}
}

// TestReclaimStale_OnlyTouchesTargetNode 保证不会误伤其它节点。
func TestReclaimStale_OnlyTouchesTargetNode(t *testing.T) {
	repo, nowFn := newReclaimRepo(t)
	ctx := context.Background()
	now := nowFn()

	mine := insertClaimed(t, repo.DB, 100, "upgrade", now.Add(-time.Hour))
	other := insertClaimed(t, repo.DB, 200, "upgrade", now.Add(-time.Hour))

	if _, err := repo.ReclaimStale(ctx, 100); err != nil {
		t.Fatalf("ReclaimStale 失败: %v", err)
	}
	if st := commandStatus(t, repo.DB, mine); st != StatusPending {
		t.Fatalf("目标节点指令应被回收，实得 %s", st)
	}
	if st := commandStatus(t, repo.DB, other); st != StatusAcknowledged {
		t.Fatalf("其它节点指令不该被动，实得 %s", st)
	}
}

// TestReclaimStale_DoesNotTouchTerminal 保证终态指令不受影响。
func TestReclaimStale_DoesNotTouchTerminal(t *testing.T) {
	repo, nowFn := newReclaimRepo(t)
	ctx := context.Background()
	now := nowFn()

	old := now.Add(-time.Hour).Format("2006-01-02 15:04:05")
	res, err := repo.DB.Exec(
		"INSERT INTO node_api_commands (node_id, action, payload, status, created_at, updated_at) "+
			"VALUES (300, 'upgrade', '{}', 'success', ?, ?)", old, old)
	if err != nil {
		t.Fatalf("插入终态指令失败: %v", err)
	}
	id, _ := res.LastInsertId()

	if _, err := repo.ReclaimStale(ctx, 300); err != nil {
		t.Fatalf("ReclaimStale 失败: %v", err)
	}
	if st := commandStatus(t, repo.DB, id); st != StatusSuccess {
		t.Fatalf("终态指令不该被改成 pending，实得 %s", st)
	}
}
