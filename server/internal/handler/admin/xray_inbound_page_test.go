package admin

// 跨节点入站扁平分页（issue #160）集成测试：真连 MySQL，独立库 ch_ibpage_*，跑完自动 DROP。
//
// 要钉住的是四件事（打桩证明不了 JOIN / EXISTS / LIMIT 语义）：
//  1. 只统计 xray 节点的入站（3x-ui 节点的入站在别的表里，不参与）；
//  2. 跨节点顺序 = node_id, sort, id，第 1 / 2 页按 LIMIT/OFFSET 切；
//  3. total 是全部 xray 入站数，不是当页条数；
//  4. relayed 由同一条 SQL 的 EXISTS 现算：被任一启用中转出站指向的入站为 true。

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"

	"github.com/gin-gonic/gin"
	_ "github.com/go-sql-driver/mysql"
)

// ibPageDDL 只建分页端点真正读写的表。
var ibPageDDL = []string{
	`CREATE TABLE nodes (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		name varchar(255) NOT NULL,
		host varchar(255) NOT NULL DEFAULT '',
		port int NOT NULL DEFAULT 443,
		scheme varchar(8) NOT NULL DEFAULT 'https',
		web_base_path varchar(255) NOT NULL DEFAULT '',
		username varchar(255) NOT NULL DEFAULT '',
		password text,
		api_key text,
		enabled tinyint(1) NOT NULL DEFAULT 1,
		verify_ssl tinyint(1) NOT NULL DEFAULT 0,
		status varchar(16) NOT NULL DEFAULT 'online',
		latency int NOT NULL DEFAULT 0,
		region_id bigint unsigned DEFAULT NULL,
		client_targets json DEFAULT NULL,
		dispatch_mode varchar(16) NOT NULL DEFAULT 'inherit',
		capacity int DEFAULT NULL,
		cpu decimal(5,2) DEFAULT NULL,
		mem decimal(5,2) DEFAULT NULL,
		traffic_multiplier decimal(6,2) DEFAULT NULL,
		driver_type varchar(32) NOT NULL DEFAULT '3x-ui',
		driver_version varchar(16) DEFAULT NULL,
		driver_config json DEFAULT NULL,
		last_check_at timestamp NULL DEFAULT NULL,
		is_custom_config tinyint NOT NULL DEFAULT 0,
		created_at timestamp NULL DEFAULT NULL,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE xray_inbounds (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		node_id bigint unsigned NOT NULL,
		region_id bigint unsigned DEFAULT NULL,
		client_targets json DEFAULT NULL,
		tag varchar(64) NOT NULL,
		remark varchar(128) DEFAULT NULL,
		protocol varchar(32) NOT NULL,
		port int unsigned NOT NULL,
		listen varchar(64) NOT NULL DEFAULT '0.0.0.0',
		client_host varchar(255) DEFAULT NULL,
		client_port int unsigned DEFAULT NULL,
		settings json DEFAULT NULL,
		stream_settings json DEFAULT NULL,
		sniffing json DEFAULT NULL,
		reality_private_key text,
		salamander_password text,
		enabled tinyint(1) NOT NULL DEFAULT 1,
		sort int unsigned NOT NULL DEFAULT 0,
		created_at timestamp NULL DEFAULT NULL,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id),
		UNIQUE KEY xray_inbounds_node_id_tag_unique (node_id, tag)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE xray_outbounds (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		node_id bigint unsigned NOT NULL,
		tag varchar(64) NOT NULL,
		protocol varchar(32) NOT NULL DEFAULT 'vless',
		settings json DEFAULT NULL,
		stream_settings json DEFAULT NULL,
		secret_key text,
		enabled tinyint(1) NOT NULL DEFAULT 1,
		sort int unsigned NOT NULL DEFAULT 0,
		remark varchar(128) DEFAULT NULL,
		relay_target_node_id bigint unsigned DEFAULT NULL,
		relay_target_inbound_id bigint unsigned DEFAULT NULL,
		created_at timestamp NULL DEFAULT NULL,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE regions (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		name varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
		sort int NOT NULL DEFAULT 0,
		strict tinyint(1) NOT NULL DEFAULT 0,
		PRIMARY KEY (id),
		UNIQUE KEY regions_name_unique (name)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE plans (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		name varchar(255) NOT NULL DEFAULT '',
		include_local tinyint(1) NOT NULL DEFAULT 1,
		region_ids json DEFAULT NULL,
		plan_grants json DEFAULT NULL,
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE users (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		protocol varchar(16) NOT NULL DEFAULT 'vless',
		plan_id bigint unsigned DEFAULT NULL,
		enabled tinyint(1) NOT NULL DEFAULT 1,
		traffic_disabled_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE user_nodes (
		user_id bigint unsigned NOT NULL,
		node_id bigint unsigned NOT NULL,
		PRIMARY KEY (user_id, node_id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	// 写接口（启停窄路径）要经 loadXrayNode → NodeByID 读这张表，缺表会 1146。
	`CREATE TABLE node_inbounds (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		node_id bigint unsigned NOT NULL,
		protocol varchar(16) NOT NULL,
		driver_type varchar(32) NOT NULL DEFAULT '3x-ui',
		inbound_id bigint NOT NULL,
		PRIMARY KEY (id),
		UNIQUE KEY node_inbounds_uniq (node_id, protocol, inbound_id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
}

// newIBPageDB 建一个干净的分页测试库（复用 region31 的 DSN / 库名工具）。
func newIBPageDB(t *testing.T, caseName string) *sql.DB {
	t.Helper()

	dsn := region31DSN()
	schema := fmt.Sprintf("ch_ibpage_%s_%d", caseName, os.Getpid())

	admin, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Skipf("打不开 MySQL（%v），跳过入站分页集成测试", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("连不上 MySQL（%v），跳过入站分页集成测试", err)
	}
	defer admin.Close()

	for _, q := range []string{
		"DROP DATABASE IF EXISTS `" + schema + "`",
		"CREATE DATABASE `" + schema + "` DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci",
	} {
		if _, err := admin.Exec(q); err != nil {
			t.Fatalf("准备测试库失败: %v\nSQL: %s", err, q)
		}
	}
	t.Cleanup(func() {
		again, err := sql.Open("mysql", dsn)
		if err != nil {
			return
		}
		defer again.Close()
		again.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
	})

	db, err := sql.Open("mysql", region31WithSchema(dsn, schema))
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	for _, stmt := range ibPageDDL {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("建测试表失败: %v\nSQL: %s", err, stmt)
		}
	}
	// 地区字典（id 固定 1=香港 / 2=日本）：region 筛选按 id 或名称都能命中。
	if _, err := db.Exec("INSERT INTO regions (id, name, sort) VALUES (1, '香港', 1), (2, '日本', 2)"); err != nil {
		t.Fatalf("造地区失败: %v", err)
	}
	return db
}

// ibPageSetup 造两台 xray 节点（一台在线一台离线）与一台 3x-ui 节点，返回节点 id。
//
// 夹具刻意覆盖筛选的每个维度：
//   - 协议：vless / vmess / trojan / hysteria / shadowsocks；
//   - 地区：香港(1) / 日本(2) / 未归属；
//   - 运行态：node1 在线、node2 离线，b-vmess 停用 → running / issue / disabled 各至少一条；
//   - 关键词：备注里带「%」（验证 LIKE 通配符转义，搜「100%」不能退化成通配）。
func ibPageSetup(t *testing.T, db *sql.DB) (xray1, xray2, panel int64) {
	t.Helper()
	insertNode := func(name, driver, status string) int64 {
		res, err := db.Exec("INSERT INTO nodes (name, host, driver_type, status) VALUES (?, ?, ?, ?)",
			name, name+".example.com", driver, status)
		if err != nil {
			t.Fatalf("造节点失败: %v", err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	xray1 = insertNode("hk-1", "xray", "online")
	xray2 = insertNode("jp-2", "xray", "offline")
	panel = insertNode("panel-3", "3x-ui", "online")

	var hkID, jpID int64
	if err := db.QueryRow("SELECT id FROM regions WHERE name = '香港'").Scan(&hkID); err != nil {
		t.Fatalf("取地区「香港」失败: %v", err)
	}
	if err := db.QueryRow("SELECT id FROM regions WHERE name = '日本'").Scan(&jpID); err != nil {
		t.Fatalf("取地区「日本」失败: %v", err)
	}

	// node1：sort 0 / 0 / 2（验证同 sort 按 id），node2：sort 0 / 1。
	insertInbound := func(node int64, tag, protocol string, port int, sort int, remark string, regionID any, enabled int) {
		if _, err := db.Exec(
			"INSERT INTO xray_inbounds (node_id, region_id, tag, remark, protocol, port, sort, enabled, stream_settings) "+
				"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
			node, regionID, tag, remark, protocol, port, sort, enabled,
			`{"network":"tcp","security":"none"}`); err != nil {
			t.Fatalf("造入站失败: %v", err)
		}
	}
	insertInbound(xray1, "a-vless", "vless", 443, 0, "香港主入口", hkID, 1)
	insertInbound(xray1, "b-vmess", "vmess", 80, 0, "已下线", hkID, 0)
	insertInbound(xray1, "c-trojan", "trojan", 8443, 2, "", jpID, 1)
	insertInbound(xray2, "d-hy2", "hysteria", 56123, 0, "日本备份", jpID, 1)
	insertInbound(xray2, "e-ss", "shadowsocks", 1080, 1, "100% 专线-香港", nil, 1)
	// 3x-ui 节点不该出现在 xray_inbounds 里；就算误写进来也不能被统计（JOIN 到 driver_type）。
	insertInbound(panel, "z-panel", "vless", 9999, 0, "", nil, 1)
	return xray1, xray2, panel
}

// ibPageEngine 只挂节点域。地区 store 一并注入：region 筛选测试要断言回显的 region_name
// （本测试的建表集现在含 regions，不会再有「读取地区名称失败」的噪音日志）。
func ibPageEngine(t *testing.T, db *sql.DB) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	NewNodeDomain(NodeDeps{
		Store:   NewNodeSQLStore(db, nil),
		Regions: NewRegionSQLStore(db),
	}).Register(engine.Group("/admin-api"))
	return engine
}

// ibPageCall 请求分页端点并解出 {code, data[], pagination}。
func ibPageCall(t *testing.T, engine *gin.Engine, path string) ([]map[string]any, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	out := map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("GET %s 响应不是 JSON（%v）: %s", path, err, rec.Body.String())
	}
	if out["code"] != float64(0) {
		t.Fatalf("GET %s 失败: %#v", path, out)
	}
	raw, _ := out["data"].([]any)
	rows := make([]map[string]any, 0, len(raw))
	for _, r := range raw {
		row, _ := r.(map[string]any)
		rows = append(rows, row)
	}
	page, _ := out["pagination"].(map[string]any)
	return rows, page
}

// TestInboundPageFlatPagination：跨节点扁平顺序 + 第 1/2 页切分 + total。
func TestInboundPageFlatPagination(t *testing.T) {
	db := newIBPageDB(t, "pages")
	engine := ibPageEngine(t, db)
	xray1, xray2, _ := ibPageSetup(t, db)

	page1, pg1 := ibPageCall(t, engine, "/admin-api/xray-inbounds?page=1&per_page=2")
	if len(page1) != 2 {
		t.Fatalf("第 1 页应有 2 条，实际 %d", len(page1))
	}
	if pg1["total"] != float64(5) || pg1["current_page"] != float64(1) || pg1["last_page"] != float64(3) {
		t.Fatalf("第 1 页分页信息不对: %#v", pg1)
	}
	// node_id, sort, id 顺序：hk-1 的 a-vless → b-vmess
	if page1[0]["node_id"] != float64(xray1) || page1[0]["node_name"] != "hk-1" || page1[0]["node_online"] != true {
		t.Fatalf("第 1 页第 1 行不对: %#v", page1[0])
	}
	if page1[0]["tag"] != "a-vless" || page1[1]["tag"] != "b-vmess" {
		t.Fatalf("同 sort 应按 id：实际 %v / %v", page1[0]["tag"], page1[1]["tag"])
	}

	page2, pg2 := ibPageCall(t, engine, "/admin-api/xray-inbounds?page=2&per_page=2")
	if len(page2) != 2 || pg2["current_page"] != float64(2) || pg2["total"] != float64(5) {
		t.Fatalf("第 2 页不对: rows=%d pagination=%#v", len(page2), pg2)
	}
	// 第 2 页：c-trojan（node1）→ d-hy2（node2）
	if page2[0]["tag"] != "c-trojan" || page2[0]["node_id"] != float64(xray1) {
		t.Fatalf("第 2 页第 1 行应是 c-trojan，实际 %#v", page2[0])
	}
	if page2[1]["tag"] != "d-hy2" || page2[1]["node_id"] != float64(xray2) || page2[1]["node_online"] != false {
		t.Fatalf("第 2 页应跨到 jp-2 且离线，实际 %#v", page2[1])
	}

	// 第 3 页：e-ss；越界第 9 页夹回最后一页。
	page3, _ := ibPageCall(t, engine, "/admin-api/xray-inbounds?page=3&per_page=2")
	if len(page3) != 1 || page3[0]["tag"] != "e-ss" {
		t.Fatalf("第 3 页应只剩 e-ss，实际 %#v", page3)
	}
	clamped, pgClamped := ibPageCall(t, engine, "/admin-api/xray-inbounds?page=9&per_page=2")
	if len(clamped) != 1 || pgClamped["current_page"] != float64(3) {
		t.Fatalf("越界页应夹回第 3 页，实际 rows=%d pagination=%#v", len(clamped), pgClamped)
	}

	// 默认每页 50：一次拿全 5 条，3x-ui 节点不参与。
	all, pgAll := ibPageCall(t, engine, "/admin-api/xray-inbounds")
	if len(all) != 5 || pgAll["per_page"] != float64(50) || pgAll["total"] != float64(5) {
		t.Fatalf("默认分页不对: rows=%d pagination=%#v", len(all), pgAll)
	}
	for _, row := range all {
		if row["node_name"] == "panel-3" {
			t.Fatalf("3x-ui 节点的入站不应出现在 xray 入站分页里: %#v", row)
		}
	}
}

// TestInboundPageRelayedFlag：被启用中转出站指向的入站 relayed=true，其余 false。
func TestInboundPageRelayedFlag(t *testing.T) {
	db := newIBPageDB(t, "relayed")
	engine := ibPageEngine(t, db)
	_, xray2, _ := ibPageSetup(t, db)

	var hy2ID int64
	if err := db.QueryRow("SELECT id FROM xray_inbounds WHERE node_id = ? AND tag = 'd-hy2'", xray2).Scan(&hy2ID); err != nil {
		t.Fatalf("取 hy2 入站 id 失败: %v", err)
	}
	// node1 上的中转出站指向 node2 的 hy2 入站（启用）。
	if _, err := db.Exec(
		"INSERT INTO xray_outbounds (node_id, tag, protocol, enabled, relay_target_node_id, relay_target_inbound_id) "+
			"VALUES (1, 'relay-jp', 'vless', 1, ?, ?)", xray2, hy2ID); err != nil {
		t.Fatalf("造中转出站失败: %v", err)
	}

	all, _ := ibPageCall(t, engine, "/admin-api/xray-inbounds")
	relayed := map[string]bool{}
	for _, row := range all {
		relayed[fmt.Sprintf("%v", row["tag"])] = row["relayed"] == true
	}
	if !relayed["d-hy2"] {
		t.Fatalf("d-hy2 应标记为 relayed: %#v", relayed)
	}
	if relayed["a-vless"] || relayed["e-ss"] {
		t.Fatalf("未指向的入站不应标记 relayed: %#v", relayed)
	}

	// 停用中转出站 → 不再算被中转。
	if _, err := db.Exec("UPDATE xray_outbounds SET enabled = 0 WHERE tag = 'relay-jp'"); err != nil {
		t.Fatalf("停用中转出站失败: %v", err)
	}
	after, _ := ibPageCall(t, engine, "/admin-api/xray-inbounds")
	for _, row := range after {
		if row["tag"] == "d-hy2" && row["relayed"] == true {
			t.Fatalf("停用后 d-hy2 不应再标记 relayed")
		}
	}
}

// ibPageExpectTags 断言筛选命中集（顺序 = node_id, sort, id），并核对 total 与当页行一致。
func ibPageExpectTags(t *testing.T, path string, rows []map[string]any, page map[string]any, want ...string) {
	t.Helper()
	got := make([]string, 0, len(rows))
	for _, row := range rows {
		got = append(got, fmt.Sprintf("%v", row["tag"]))
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("GET %s 命中集不对:\n got: %v\nwant: %v", path, got, want)
	}
	// total 必须等于命中的总行数（筛选后 COUNT 与取页同一份 WHERE），而不是未筛选的 5。
	if page["total"] != float64(len(want)) {
		t.Fatalf("GET %s total 与命中行不一致: total=%v want=%d", path, page["total"], len(want))
	}
}

// TestInboundPageFilterProtocol：protocol 精确匹配下推 SQL（不是筛当页）。
func TestInboundPageFilterProtocol(t *testing.T) {
	db := newIBPageDB(t, "fproto")
	engine := ibPageEngine(t, db)
	ibPageSetup(t, db)

	rows, pg := ibPageCall(t, engine, "/admin-api/xray-inbounds?protocol=hysteria")
	ibPageExpectTags(t, "protocol=hysteria", rows, pg, "d-hy2")
	if rows[0]["protocol"] != "hysteria" {
		t.Fatalf("命中行协议应是 hysteria: %#v", rows[0])
	}

	// per_page=1 时 total 仍是筛选后的 2 条（vmess + shadowsocks 命中 SS，不会退化成全量 5）。
	rows, pg = ibPageCall(t, engine, "/admin-api/xray-inbounds?protocol=vless&per_page=1")
	if len(rows) != 1 || pg["total"] != float64(1) || rows[0]["tag"] != "a-vless" {
		t.Fatalf("protocol=vless 分页不对: rows=%d total=%v %#v", len(rows), pg["total"], rows)
	}
}

// TestInboundPageFilterQuery：关键词匹配 tag / 备注 / 端口 / 节点名 / 协议展示名。
func TestInboundPageFilterQuery(t *testing.T) {
	db := newIBPageDB(t, "fquery")
	engine := ibPageEngine(t, db)
	ibPageSetup(t, db)

	cases := []struct {
		name string
		path string
		want []string
	}{
		{"tag", "/admin-api/xray-inbounds?q=trojan", []string{"c-trojan"}},
		{"remark", "/admin-api/xray-inbounds?q=" + url.QueryEscape("日本备份"), []string{"d-hy2"}},
		{"port", "/admin-api/xray-inbounds?q=8443", []string{"c-trojan"}},
		{"node_name", "/admin-api/xray-inbounds?q=jp-2", []string{"d-hy2", "e-ss"}},
		// 协议展示名与前端 haystack 同口径：搜 HY2 能命中 hysteria。
		{"protocol_label", "/admin-api/xray-inbounds?q=HY2", []string{"d-hy2"}},
		// LIKE 通配符必须被转义：搜「100%」只命中备注里真带 100% 的那条。
		{"literal_percent", "/admin-api/xray-inbounds?q=" + url.QueryEscape("100%"), []string{"e-ss"}},
		// 纯通配符不能匹配所有行：只会字面命中备注里带「%」的 e-ss，其余 4 条不受影响。
		{"bare_percent", "/admin-api/xray-inbounds?q=" + url.QueryEscape("%"), []string{"e-ss"}},
		{"miss", "/admin-api/xray-inbounds?q=nothing-matches", nil},
	}
	for _, tc := range cases {
		rows, pg := ibPageCall(t, engine, tc.path)
		ibPageExpectTags(t, tc.name+" "+tc.path, rows, pg, tc.want...)
	}
}

// TestInboundPageFilterStatus：运行态口径与前端 statusOf() 对齐。
//
//	disabled —— enabled = 0
//	running  —— enabled = 1 且节点在线
//	issue    —— enabled = 1 但节点不在线
func TestInboundPageFilterStatus(t *testing.T) {
	db := newIBPageDB(t, "fstatus")
	engine := ibPageEngine(t, db)
	ibPageSetup(t, db)

	cases := []struct {
		status string
		want   []string
	}{
		{"disabled", []string{"b-vmess"}},
		{"running", []string{"a-vless", "c-trojan"}},
		{"issue", []string{"d-hy2", "e-ss"}},
	}
	for _, tc := range cases {
		rows, pg := ibPageCall(t, engine, "/admin-api/xray-inbounds?status="+tc.status)
		ibPageExpectTags(t, "status="+tc.status, rows, pg, tc.want...)
	}

	// 未知取值按「不筛选」处理（不报错、不退化成空）。
	rows, pg := ibPageCall(t, engine, "/admin-api/xray-inbounds?status=bogus")
	ibPageExpectTags(t, "status=bogus", rows, pg, "a-vless", "b-vmess", "c-trojan", "d-hy2", "e-ss")
}

// TestInboundPageFilterStatusNodeOffline：status 为空串时也必须算「不在线」。
//
// nodes.status 允许空串/停用标记：前端 statusOf() 是 n.status === 'online' 的严格比较，
// 空串照算异常；SQL 如果用 `<> 'online'` 会把空串漏掉（对 NULL 也会被三值逻辑吞掉）。
func TestInboundPageFilterStatusNodeOffline(t *testing.T) {
	db := newIBPageDB(t, "fstatusoff")
	engine := ibPageEngine(t, db)
	ibPageSetup(t, db)

	if _, err := db.Exec("UPDATE nodes SET status = '' WHERE name = 'jp-2'"); err != nil {
		t.Fatalf("改节点状态失败: %v", err)
	}
	rows, pg := ibPageCall(t, engine, "/admin-api/xray-inbounds?status=issue")
	ibPageExpectTags(t, "status=issue(status 空串)", rows, pg, "d-hy2", "e-ss")

	rows, pg = ibPageCall(t, engine, "/admin-api/xray-inbounds?status=running")
	ibPageExpectTags(t, "status=running(status 空串)", rows, pg, "a-vless", "c-trojan")
}

// TestInboundPageFilterRegion：地区筛选按名称（前端下拉值）与 id 两种输入都能命中。
func TestInboundPageFilterRegion(t *testing.T) {
	db := newIBPageDB(t, "fregion")
	engine := ibPageEngine(t, db)
	ibPageSetup(t, db)

	rows, pg := ibPageCall(t, engine, "/admin-api/xray-inbounds?region="+url.QueryEscape("日本"))
	ibPageExpectTags(t, "region=日本", rows, pg, "c-trojan", "d-hy2")

	rows, pg = ibPageCall(t, engine, "/admin-api/xray-inbounds?region=1")
	ibPageExpectTags(t, "region=1(香港)", rows, pg, "a-vless", "b-vmess")

	// 不存在的地区：空结果 + total 0，不报错。
	rows, pg = ibPageCall(t, engine, "/admin-api/xray-inbounds?region="+url.QueryEscape("火星"))
	if len(rows) != 0 || pg["total"] != float64(0) {
		t.Fatalf("不存在的地区应返回空: rows=%d total=%v", len(rows), pg["total"])
	}
}

// TestInboundPageFilterCombined：多条件 AND + 分页 + total 一致。
func TestInboundPageFilterCombined(t *testing.T) {
	db := newIBPageDB(t, "fcombo")
	engine := ibPageEngine(t, db)
	ibPageSetup(t, db)

	// 日本 + 启用 + 节点离线（issue）+ 协议 hysteria → 只剩 d-hy2。
	rows, pg := ibPageCall(t, engine,
		"/admin-api/xray-inbounds?region="+url.QueryEscape("日本")+"&status=issue&protocol=hysteria")
	ibPageExpectTags(t, "region=日本&status=issue&protocol=hysteria", rows, pg, "d-hy2")

	// 日本 + 运行中（节点在线）→ 只剩 c-trojan（d-hy2 在离线节点上）。
	rows, pg = ibPageCall(t, engine, "/admin-api/xray-inbounds?region=2&status=running")
	ibPageExpectTags(t, "region=2&status=running", rows, pg, "c-trojan")

	// 关键词按节点名命中日本节点：共 2 条，per_page=1 时翻页顺序 = node_id, sort, id。
	// （每页 1 条，当页行数 ≠ total，所以这里不用 ibPageExpectTags，直接断言。）
	rows, pg = ibPageCall(t, engine, "/admin-api/xray-inbounds?q=jp&per_page=1&page=1")
	if len(rows) != 1 || rows[0]["tag"] != "d-hy2" || pg["total"] != float64(2) || pg["last_page"] != float64(2) {
		t.Fatalf("q=jp 第 1 页不对: %#v %#v", rows, pg)
	}
	rows, pg = ibPageCall(t, engine, "/admin-api/xray-inbounds?q=jp&per_page=1&page=2")
	if len(rows) != 1 || rows[0]["tag"] != "e-ss" || pg["total"] != float64(2) {
		t.Fatalf("q=jp 第 2 页不对: %#v %#v", rows, pg)
	}

	// 条件组合无命中：空页 + total 0（total 不是 5）。
	rows, pg = ibPageCall(t, engine, "/admin-api/xray-inbounds?region="+url.QueryEscape("香港")+"&status=issue")
	if len(rows) != 0 || pg["total"] != float64(0) {
		t.Fatalf("香港 + 离线 应无命中: rows=%d total=%v", len(rows), pg["total"])
	}

	// 不带任何筛选：行为与旧版一致（全部 5 条）。
	rows, pg = ibPageCall(t, engine, "/admin-api/xray-inbounds")
	ibPageExpectTags(t, "无筛选", rows, pg, "a-vless", "b-vmess", "c-trojan", "d-hy2", "e-ss")
}
