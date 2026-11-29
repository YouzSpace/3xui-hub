package nodeapi

// 分组分发模式（nodes.dispatch_mode）的下发口径测试（实连 MySQL，独立库）。
//
// 五条硬性语义，逐条钉死：
//  1. full + 有绑定            → 全量（返回所有合格用户）
//  2. group + 有绑定           → 只返回绑定用户
//  3. group + 无任何绑定       → 返回空
//  4. inherit + 有绑定         → 只返回绑定用户（回归：老数据行为）
//  5. inherit + 无绑定         → 全量（回归：老数据行为）
//
// 用独立库名（ch_dispatch_mode_<pid>），不和 repo_eligible_test.go 的库互相 DROP。
// 表结构 / 种子 / 断言复用同包的 region02* 辅助（同 schema.sql 的列）。

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
)

// newDispatchModeRepo 建一个干净的独立测试库 + 两张表，返回 Repo；用完 DROP。
func newDispatchModeRepo(t *testing.T) *Repo {
	t.Helper()

	schema := fmt.Sprintf("ch_dispatch_mode_%d", os.Getpid())

	admin, err := sql.Open("mysql", region02TestDSN())
	if err != nil {
		t.Skipf("打不开 MySQL（%v），跳过分发模式集成测试", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("连不上 MySQL（%v），跳过分发模式集成测试", err)
	}
	t.Cleanup(func() { admin.Close() })

	if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + schema + "`"); err != nil {
		t.Fatalf("清理旧测试库失败: %v", err)
	}
	if _, err := admin.Exec("CREATE DATABASE `" + schema + "` DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci"); err != nil {
		t.Fatalf("建测试库失败: %v", err)
	}
	t.Cleanup(func() {
		admin2, err := sql.Open("mysql", region02TestDSN())
		if err != nil {
			return
		}
		defer admin2.Close()
		admin2.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
	})

	db, err := sql.Open("mysql", region02WithSchema(region02TestDSN(), schema))
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	for _, stmt := range strings.Split(region02DDL, ";\n") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("建表失败: %v\nSQL: %s", err, stmt)
		}
	}
	return NewRepo(db)
}

// TestDispatchModeEligibleUsers 覆盖五种 dispatch_mode × 绑定组合。
// 种子沿用 seedRegion02Users：u1/u2/u3 合格，u4 无套餐 / u5 禁用 / u6 流量禁用。
func TestDispatchModeEligibleUsers(t *testing.T) {
	r := newDispatchModeRepo(t)
	seedRegion02Users(t, r)

	// 100 = 有绑定（u1、u2），101 = 无任何绑定。
	const (
		nodeBound  int64 = 100
		nodeNoBind int64 = 101
	)
	bindRegion02(t, r, nodeBound, 1, 2)

	ctx := context.Background()

	// 兜底：种子必须真进去，否则断言会「整齐地」全红/全绿。
	var userCount, bindCount int
	if err := r.DB.QueryRow("SELECT COUNT(*) FROM users").Scan(&userCount); err != nil {
		t.Fatalf("统计 users 失败: %v", err)
	}
	if err := r.DB.QueryRow("SELECT COUNT(*) FROM user_nodes").Scan(&bindCount); err != nil {
		t.Fatalf("统计 user_nodes 失败: %v", err)
	}
	if userCount != 6 || bindCount != 2 {
		t.Fatalf("种子数据不对：users=%d（期望 6）user_nodes=%d（期望 2）", userCount, bindCount)
	}

	t.Run("1_full_有绑定→全量", func(t *testing.T) {
		assertIDs(t, "full 节点（有绑定也全量）", eligibleIDs(t, r, nodeMode(nodeBound, DispatchFull)), []int64{1, 2, 3})
	})

	t.Run("2_group_有绑定→只返回绑定用户", func(t *testing.T) {
		assertIDs(t, "group 节点（绑 u1/u2）", eligibleIDs(t, r, nodeMode(nodeBound, DispatchGroup)), []int64{1, 2})
	})

	t.Run("3_group_无绑定→空", func(t *testing.T) {
		assertIDs(t, "group 节点（无任何绑定）", eligibleIDs(t, r, nodeMode(nodeNoBind, DispatchGroup)), []int64{})
	})

	t.Run("4_inherit_有绑定→只返回绑定用户", func(t *testing.T) {
		assertIDs(t, "inherit 节点（绑 u1/u2）", eligibleIDs(t, r, nodeMode(nodeBound, DispatchInherit)), []int64{1, 2})
	})

	t.Run("5_inherit_无绑定→全量", func(t *testing.T) {
		assertIDs(t, "inherit 节点（无任何绑定）", eligibleIDs(t, r, nodeMode(nodeNoBind, DispatchInherit)), []int64{1, 2, 3})
		// 空字符串（旧行 / 未扫到列）按 inherit 处理：本节点无绑定 → 全量。
		assertIDs(t, "inherit 缺省（空串）节点（无绑定）", eligibleIDs(t, r, Node{ID: nodeNoBind}), []int64{1, 2, 3})
	})

	// 顺带确认：不合格用户即使绑定且 group 也不返回（过滤与模式正交）。
	bindRegion02(t, r, nodeBound, 4, 5, 6)
	users, err := r.eligibleUsers(ctx, nodeMode(nodeBound, DispatchGroup))
	if err != nil {
		t.Fatalf("eligibleUsers 报错: %v", err)
	}
	if len(users) != 2 {
		t.Fatalf("group 节点绑了不合格用户后仍应只返回 u1/u2，实际 %d 个", len(users))
	}
}
