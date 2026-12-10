package api

// BumpWindow（全局限流的 MySQL 计数后端，Issue #187）的集成测试。
//
// 算法逻辑有进程内单测兜着，但 upsert SQL 的原子语义（脏值自愈、过期重开窗、
// 窗口不顺延）只有真库能验证。用与 nodes_binding_test.go 相同的模式：
// 本机 MariaDB（root/空密码），库名带 pid 防并行互踩，连不上就跳过。

import (
	"context"
	"testing"
	"time"
)

var bumpWindowDDL = []string{
	`CREATE TABLE cache (
		` + "`key`" + ` varchar(255) NOT NULL,
		value mediumtext NOT NULL,
		expiration bigint NOT NULL DEFAULT 0,
		PRIMARY KEY (` + "`key`" + `)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
}

func newBumpWindowDB(t *testing.T) *DBCache {
	t.Helper()
	db := newNodesBindingDB(t, region04Schema("bumpwindow"))
	for _, ddl := range bumpWindowDDL {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("建 cache 表失败: %v", err)
		}
	}
	return NewDBCache(db, "controlhub").(*DBCache)
}

// 同 key 连续计数：窗口内 1,2,3…；窗口结束时刻从首命中起算，不因后续命中顺延。
func TestDBCacheBumpWindowCounts(t *testing.T) {
	cache := newBumpWindowDB(t)
	base := time.Now()
	cache.now = func() time.Time { return base }

	var firstEnd time.Time
	for i := int64(1); i <= 3; i++ {
		n, end, err := cache.BumpWindow(context.Background(), "rate:global:1.2.3.4", time.Minute)
		if err != nil {
			t.Fatalf("第 %d 次 bump 失败: %v", i, err)
		}
		if n != i {
			t.Fatalf("第 %d 次计数应为 %d，得到 %d", i, i, n)
		}
		if i == 1 {
			firstEnd = end
		} else if !end.Equal(firstEnd) {
			t.Fatalf("窗口结束时刻不应顺延：首命中 %v，第 %d 次 %v", firstEnd, i, end)
		}
	}
	// 行里的值必须是 PHP serialize 的整数标量（"i:3;"），与表内格式一致。
	var raw string
	if err := cache.db.QueryRow(
		"SELECT value FROM cache WHERE `key` = ?", cache.fullKey("rate:global:1.2.3.4")).Scan(&raw); err != nil {
		t.Fatalf("读回原始行失败: %v", err)
	}
	if raw != "i:3;" {
		t.Fatalf("cache 行值应为 i:3;，实际 %q", raw)
	}
}

// 不同 key 各自独立计数；窗口过期后重新从 1 开始；脏值（非整数标量）自愈。
func TestDBCacheBumpWindowExpiresAndSelfHeals(t *testing.T) {
	cache := newBumpWindowDB(t)
	now := time.Now()
	base := now
	cache.now = func() time.Time { return base }

	// 另一个 IP 互不影响
	if n, _, err := cache.BumpWindow(context.Background(), "rate:global:5.6.7.8", time.Minute); err != nil || n != 1 {
		t.Fatalf("另一个 IP 首次计数应为 1，得到 %d err=%v", n, err)
	}
	// 窗口未过期继续累加
	if n, _, err := cache.BumpWindow(context.Background(), "rate:global:5.6.7.8", time.Minute); err != nil || n != 2 {
		t.Fatalf("窗口内第二次计数应为 2，得到 %d err=%v", n, err)
	}

	// 窗口过期：重开新窗
	base = now.Add(time.Minute + time.Second)
	n, end, err := cache.BumpWindow(context.Background(), "rate:global:5.6.7.8", time.Minute)
	if err != nil || n != 1 {
		t.Fatalf("窗口过期后应从 1 重新计数，得到 %d err=%v", n, err)
	}
	if d := end.Sub(base); d < time.Minute-time.Second || d > time.Minute {
		t.Fatalf("新窗口结束时刻应为 now+window（expiration 存整秒，允许 1 秒截断差），差值 %v", d)
	}

	// 脏值自愈：手工把值改成非整数标量，bump 不报错且计数回到 1。
	base = now
	if _, err := cache.db.Exec(
		"UPDATE cache SET value = ? WHERE `key` = ?", "s:3:\"abc\";", cache.fullKey("rate:global:5.6.7.8")); err != nil {
		t.Fatalf("写脏值失败: %v", err)
	}
	if n, _, err := cache.BumpWindow(context.Background(), "rate:global:5.6.7.8", time.Minute); err != nil || n != 1 {
		t.Fatalf("脏值应自愈为 1，得到 %d err=%v", n, err)
	}
}
