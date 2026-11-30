//go:build ignore

// migrate_plan_grants 把老的 plans.region_ids 一次性迁移到新模型 plans.plan_grants。
//
// 用法（在 server/ 目录下）：
//
//	go run scripts/migrate_plan_grants.go -dry     # 默认：只打印清单与建议
//	go run scripts/migrate_plan_grants.go -apply   # 实际写库
//
// 连接串取 CH_MYSQL_DSN，缺省沿用主程序同款：
//
//	root:@tcp(127.0.0.1:3306)/controlhub?parseTime=true&loc=UTC
//
// 迁移规则（设计说明 §6.1）：
//   - region_ids 里是**严格组** → 转成 plan_grants.regions
//   - region_ids 里是**默认组** → 新模型默认组对所有普通套餐自动可见，不转，只提示复核
//   - region_ids 为空 / NULL → 普通套餐，不动
//
// 安全约束：**不删除** plans.region_ids 列（保留只读）；-apply 只更新 plan_grants，
// 且只写「当前为 NULL/空」的套餐（已经手工配过 plan_grants 的一律跳过，避免覆盖人工结果）。
package main

import (
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	_ "github.com/go-sql-driver/mysql"
)

func main() {
	apply := flag.Bool("apply", false, "实际写库（默认只 dry-run）")
	dsn := flag.String("dsn", defaultDSN(), "MySQL DSN")
	flag.Parse()

	db, err := sql.Open("mysql", *dsn)
	if err != nil {
		fatal("连接数据库失败: %v", err)
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		fatal("连接数据库失败: %v", err)
	}

	strict, err := regionStrictMap(db)
	if err != nil {
		fatal("读取地区严格属性失败: %v", err)
	}
	names, err := regionNames(db)
	if err != nil {
		fatal("读取地区名称失败: %v", err)
	}

	rows, err := db.Query(`
		SELECT id, name, COALESCE(region_ids, ''), COALESCE(plan_grants, '')
		FROM plans ORDER BY id`)
	if err != nil {
		fatal("查询套餐失败: %v", err)
	}
	defer rows.Close()

	type planRow struct {
		id                            int64
		name, regionIDs, planGrants   string
	}
	var plans []planRow
	for rows.Next() {
		var p planRow
		if err := rows.Scan(&p.id, &p.name, &p.regionIDs, &p.planGrants); err != nil {
			fatal("读取套餐失败: %v", err)
		}
		plans = append(plans, p)
	}
	if err := rows.Err(); err != nil {
		fatal("遍历套餐失败: %v", err)
	}

	fmt.Printf("套餐总数: %d（严格组 %d 个）\n\n", len(plans), countStrict(strict))

	var toWrite, needReview, skipped int
	for _, p := range plans {
		ids := parseIDList(p.regionIDs)
		if len(ids) == 0 {
			continue // 没配过老地区，普通套餐，不动
		}
		if strings.TrimSpace(p.planGrants) != "" && p.planGrants != "null" {
			fmt.Printf("[跳过] #%d %s：已有 plan_grants（不覆盖人工配置）\n", p.id, p.name)
			skipped++
			continue
		}

		var strictIDs, defaultIDs []int64
		for _, id := range ids {
			if strict[id] {
				strictIDs = append(strictIDs, id)
			} else {
				defaultIDs = append(defaultIDs, id)
			}
		}

		if len(strictIDs) == 0 {
			// 老配置只勾了默认组：新模型下这些组自动可见，不需要转。
			fmt.Printf("[复核] #%d %s：region_ids=%v 全是默认组（新模型自动可见，无需迁移）\n",
				p.id, p.name, namesOf(ids, names))
			needReview++
			continue
		}

		grants := map[string]any{
			"regions":  strictIDs,
			"nodes":    []int64{},
			"inbounds": []int64{},
		}
		raw, _ := json.Marshal(grants)
		fmt.Printf("[迁移] #%d %s：%v → plan_grants.regions=%v\n",
			p.id, p.name, namesOf(strictIDs, names), strictIDs)
		if len(defaultIDs) > 0 {
			fmt.Printf("        注意：%v 是默认组，新模型自动可见，已忽略\n", namesOf(defaultIDs, names))
			needReview++
		}
		toWrite++

		if *apply {
			if _, err := db.Exec(`UPDATE plans SET plan_grants = ? WHERE id = ?`, string(raw), p.id); err != nil {
				fatal("写入套餐 #%d 失败: %v", p.id, err)
			}
		}
	}

	fmt.Printf("\n汇总：待迁移 %d，跳过（已配过）%d，需人工复核 %d\n", toWrite, skipped, needReview)
	if *apply {
		fmt.Println("已写库（-apply）。region_ids 列保留只读，未删除。")
	} else {
		fmt.Println("以上为 dry-run，未写库。加 -apply 执行。")
	}
}

// defaultDSN 拼主程序同款连接串（库名可被 CH_MYSQL_DB 覆盖）。
func defaultDSN() string {
	if v := os.Getenv("CH_MYSQL_DSN"); v != "" {
		return v
	}
	db := os.Getenv("CH_MYSQL_DB")
	if db == "" {
		db = "controlhub"
	}
	user := envOr("CH_MYSQL_USER", "root")
	pass := os.Getenv("CH_MYSQL_PASSWORD")
	host := envOr("CH_MYSQL_HOST", "127.0.0.1")
	port := envOr("CH_MYSQL_PORT", "3306")
	return fmt.Sprintf("%s:%s@tcp(%s:%s)/%s?parseTime=true&loc=UTC&charset=utf8mb4", user, pass, host, port, db)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func regionStrictMap(db *sql.DB) (map[int64]bool, error) {
	rows, err := db.Query("SELECT id, strict FROM regions")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var (
			id int64
			st bool
		)
		if err := rows.Scan(&id, &st); err != nil {
			return nil, err
		}
		out[id] = st
	}
	return out, rows.Err()
}

func regionNames(db *sql.DB) (map[int64]string, error) {
	rows, err := db.Query("SELECT id, name FROM regions")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var (
			id   int64
			name string
		)
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

func parseIDList(raw string) []int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" || raw == "[]" {
		return nil
	}
	var ids []int64
	if err := json.Unmarshal([]byte(raw), &ids); err == nil {
		return ids
	}
	// 兼容 "[1,2]" 之外的历史写法（逗号分隔）
	var out []int64
	for _, part := range strings.Split(strings.Trim(raw, "[]"), ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		var id int64
		if _, err := fmt.Sscanf(part, "%d", &id); err == nil {
			out = append(out, id)
		}
	}
	return out
}

func namesOf(ids []int64, names map[int64]string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if n, ok := names[id]; ok {
			out = append(out, fmt.Sprintf("%s(%d)", n, id))
		} else {
			out = append(out, fmt.Sprintf("#%d", id))
		}
	}
	sort.Strings(out)
	return out
}

func countStrict(m map[int64]bool) int {
	n := 0
	for _, v := range m {
		if v {
			n++
		}
	}
	return n
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
