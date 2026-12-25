package main

// schema_drift_test.go —— 拦住「schema.sql 与 ensureSchema 漂移」。
//
// 背景：新装走 schema/schema.sql，老库升级走 ensureSchema（启动时幂等补建）。
// 两边各写一份 DDL，靠人肉同步。历史上已经漂过一次：node_group_legacy 只在
// ensureSchema 里建，新装缺表，直到服务启动才被补上；测试库更糟——它自己手写
// 第三份 DDL，于是代码改了表、测试却不认识，红得莫名其妙。
//
// 这里锁一条最小不变量：**ensureSchema 会建的每张表，schema.sql 里也必须有**。
// 反向不检查：schema.sql 里有而 ensureSchema 不管的表，说明它是「建库即定型」的老表，
// 升级路径不碰它，属于正常情况。

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// testdata 里的 schema.sql 副本由 Makefile/CI 从 server/schema/schema.sql 同步；
// 直接读上级目录的真实文件，避免出现「第三份 DDL」。
func schemaSQLPath(t *testing.T) string {
	t.Helper()
	p := filepath.Join("..", "..", "schema", "schema.sql")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("读不到 schema.sql（%s）：%v", p, err)
	}
	return p
}

// 从 ensureSchema 的实现里抽出它创建的表名。
func ensureSchemaTables(t *testing.T) map[string]bool {
	t.Helper()
	src, err := os.ReadFile("schema.go")
	if err != nil {
		t.Fatalf("读不到 schema.go: %v", err)
	}
	re := regexp.MustCompile(`CREATE TABLE IF NOT EXISTS (\w+)`)
	out := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		out[m[1]] = true
	}
	if len(out) == 0 {
		t.Fatal("schema.go 里没解析到任何 CREATE TABLE IF NOT EXISTS，正则失效了")
	}
	return out
}

// 从 schema.sql 里抽出它创建的表名。
func schemaSQLTables(t *testing.T) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(schemaSQLPath(t))
	if err != nil {
		t.Fatalf("读 schema.sql 失败: %v", err)
	}
	re := regexp.MustCompile("CREATE TABLE `(\\w+)`")
	out := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(raw), -1) {
		out[m[1]] = true
	}
	if len(out) == 0 {
		t.Fatal("schema.sql 里没解析到任何 CREATE TABLE，正则失效了")
	}
	return out
}

// TestSchemaSQLCoversEnsureSchema 保证新装脚本不会缺 ensureSchema 会建的表。
func TestSchemaSQLCoversEnsureSchema(t *testing.T) {
	ens := ensureSchemaTables(t)
	sql := schemaSQLTables(t)

	var missing []string
	for name := range ens {
		if !sql[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("这些表 ensureSchema 会建、但 schema.sql 没有（新装缺表，靠启动才补）：\n  %v\n"+
			"修法：把 ensureSchema 里的 DDL 原样补进 schema/schema.sql（两份必须一致）", missing)
	}

	// 反过来提醒一次数量差，不判失败：schema.sql 里多出来的属于老表。
	t.Logf("ensureSchema 建 %d 张表，schema.sql 建 %d 张表（后者含建库即定型的老表）", len(ens), len(sql))
}

// TestSchemaSQLHasBackfilledColumns 拦住「表搬了、ensureColumn 事后补的列没搬」。
//
// 实测踩过：把 ensureSchema 的 CREATE TABLE 原样搬进 schema.sql，却漏掉
// regions.strict（它是 ensureColumn 补的）→ 新装建出的 regions 少一列，
// 任何 INSERT ... strict 的路径直接 1054。只查表名查不出这类漏。
func TestSchemaSQLHasBackfilledColumns(t *testing.T) {
	src, err := os.ReadFile("schema.go")
	if err != nil {
		t.Fatalf("读不到 schema.go: %v", err)
	}
	// ensureColumn 的入参形如 {"regions", "strict", "tinyint(1) ..."}
	re := regexp.MustCompile(`\{"(\w+)",\s*"(\w+)",\s*"([^"]*)"\}`)
	defs, err := os.ReadFile(schemaSQLPath(t))
	if err != nil {
		t.Fatalf("读 schema.sql 失败: %v", err)
	}
	text := string(defs)

	var missing []string
	checked := 0
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		table, col, def := m[1], m[2], m[3]
		// 同一张表里混着「加列」和「加索引」两类条目：定义以 ( / UNIQUE / KEY / INDEX
		// 开头的是索引（ensureColumn 不管它们），这里只核对列。
		up := strings.ToUpper(def)
		if strings.HasPrefix(def, "(") || strings.HasPrefix(up, "UNIQUE") ||
			strings.HasPrefix(up, "KEY ") || strings.HasPrefix(up, "INDEX ") {
			continue
		}
		block := tableBlock(text, table)
		if block == "" {
			continue // 表本身不在 schema.sql 里，由上一条测试负责报
		}
		checked++
		if !regexp.MustCompile("`?" + regexp.QuoteMeta(col) + "`?\\s").MatchString(block) {
			missing = append(missing, table+"."+col)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("这些列由 ensureColumn 补建，但 schema.sql 的建表语句里没有（新装少列）：\n  %v\n"+
			"修法：把该列写进 schema.sql 对应表的 CREATE TABLE（与 ensureColumn 的定义一致）", missing)
	}
	t.Logf("核对 %d 个 ensureColumn 补列，全部在 schema.sql 中", checked)
}

// tableBlock 返回 schema.sql 里某张表的 CREATE TABLE ... ; 原文；找不到返回空串。
// (?s) 让 . 跨行——建表语句是多行，缺了它永远匹配不到（实测踩过）。
func tableBlock(text, table string) string {
	re := regexp.MustCompile("(?s)CREATE TABLE `" + regexp.QuoteMeta(table) + "` \\(.*?\\) ENGINE[^;]*;")
	return re.FindString(text)
}
