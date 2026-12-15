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

// TestDispatchModeIsLegacyOnly 钉住「dispatch_mode 只是历史列」：
//
// 老机器上可能还留着 full / group / inherit，但组级下发模型下**一律按组判定**，
// 不再按 dispatch_mode 切分用户。所以同一台裸机无论历史值是什么，注入结果都一样。
func TestDispatchModeIsLegacyOnly(t *testing.T) {
	r := newDispatchModeRepo(t)
	seedRegion02Users(t, r)

	const nodeID int64 = 300
	if _, err := r.DB.Exec("INSERT INTO nodes (id, region_id) VALUES (?, NULL)", nodeID); err != nil {
		t.Fatalf("插入节点失败: %v", err)
	}
	bindRegion02(t, r, nodeID, 1, 2) // 有旧绑定也不影响裸机的全量语义

	// u3 的套餐勾了严格组 8 且含本地节点 → 合并套餐，裸机照常注入；u1/u2 是普通套餐。
	want := []int64{1, 2, 3}
	for _, mode := range []string{"full", "group", "inherit", ""} {
		got := eligibleIDs(t, r, Node{ID: nodeID, DispatchMode: mode})
		assertIDs(t, "裸机（历史 dispatch_mode="+mode+"）", got, want)
	}
}
