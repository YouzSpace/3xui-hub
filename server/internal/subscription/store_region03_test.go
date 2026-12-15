package subscription

// 订阅「组级下发模型」集成测试（feat/group-level-dispatch）。
//
// 全部打真实 MySQL（独立库 ch_region03_*，用例内自建、结束即删），连不上就 skip ——
// 要验证的正是 SQL 语义（裸机 / 默认组(组内跟随) / 严格组勾选），打桩只会测到自己的 if。
//
// 新口径（见 internal/groupdispatch）：
//   - 裸机（nodes.region_id IS NULL）           → 全量下发，人人可见；
//   - 默认组（regions.strict=0）                → 组内跟随：用户在该组没绑过 → 看全组；绑过 → 只看绑的那台（每人1台）；
//   - 严格组（regions.strict=1）                → 默认不可见，套餐 plan_grants 勾了整组/整台/该入站才可见；
//   - 旧 dispatch_mode='full'                    → 兼容保留，仍全量可见。
//
// 变异测试靶子（去掉即必须变红）：
//   - NodeVisibilityFilter 的 `n.region_id IS NULL` 分支去掉 → TestRegion03BareNodesVisibleToAll 红；
//   - 默认组「本组没绑过 → 看整组」兜底去掉 → TestRegion03DefaultGroupOnlyBoundOrLegacy 红。

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
)

var region03SchemaDDL = []string{
	`CREATE TABLE nodes (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		name varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
		host varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
		port int NOT NULL DEFAULT '443',
		scheme varchar(8) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'https',
		web_base_path varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
		username varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
		password text COLLATE utf8mb4_unicode_ci,
		api_key text COLLATE utf8mb4_unicode_ci,
		enabled tinyint(1) NOT NULL DEFAULT '1',
		driver_type varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'xray',
		driver_config json DEFAULT NULL,
		verify_ssl tinyint(1) NOT NULL DEFAULT '0',
		status varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'offline',
		traffic_multiplier decimal(6,2) DEFAULT NULL,
		region_id bigint unsigned DEFAULT NULL,
		client_targets json DEFAULT NULL,
		dispatch_mode varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'inherit',
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE node_inbounds (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		node_id bigint unsigned NOT NULL,
		protocol varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL,
		inbound_id bigint NOT NULL,
		PRIMARY KEY (id),
		UNIQUE KEY node_inbounds_node_id_protocol_inbound_id_unique (node_id, protocol, inbound_id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE xray_inbounds (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		node_id bigint unsigned NOT NULL,
		region_id bigint unsigned DEFAULT NULL,
		client_targets json DEFAULT NULL,
		tag varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
		remark varchar(128) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
		protocol varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL,
		port int unsigned NOT NULL DEFAULT '443',
		listen varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '0.0.0.0',
		client_host varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
		client_port int unsigned DEFAULT NULL,
		settings json DEFAULT NULL,
		stream_settings json DEFAULT NULL,
		salamander_password text COLLATE utf8mb4_unicode_ci,
		enabled tinyint(1) NOT NULL DEFAULT '1',
		sort int unsigned NOT NULL DEFAULT '0',
		PRIMARY KEY (id),
		UNIQUE KEY xray_inbounds_node_id_tag_unique (node_id, tag),
		KEY xray_inbounds_node_id_enabled_index (node_id, enabled),
		KEY idx_xray_inbounds_region (region_id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE user_nodes (
		user_id bigint unsigned NOT NULL,
		node_id bigint unsigned NOT NULL,
		PRIMARY KEY (user_id, node_id),
		KEY idx_node (node_id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE node_group_legacy (
		node_id bigint unsigned NOT NULL,
		user_id bigint unsigned NOT NULL,
		created_at timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (node_id, user_id),
		KEY idx_user (user_id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE users (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		plan_id bigint unsigned DEFAULT NULL,
		dispatch_all tinyint(1) NOT NULL DEFAULT 0,
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	// plans 新增 plan_grants（组级严格控制勾选 {regions,nodes,inbounds}）。
	`CREATE TABLE plans (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		name varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
		type varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'period',
		months int DEFAULT NULL,
		include_local tinyint(1) NOT NULL DEFAULT 1,
		third_party_sub_ids text COLLATE utf8mb4_unicode_ci,
		region_ids json DEFAULT NULL,
		plan_grants json DEFAULT NULL,
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE regions (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		name varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
		sort int NOT NULL DEFAULT 0,
		strict tinyint(1) NOT NULL DEFAULT 0,
		created_at timestamp NULL DEFAULT NULL,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE site_configs (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		` + "`key`" + ` varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
		` + "`value`" + ` text COLLATE utf8mb4_unicode_ci,
		PRIMARY KEY (id),
		UNIQUE KEY site_configs_key_unique (` + "`key`" + `)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
}

// region03Fixture 是一个独立的测试库 + 打真实 MySQL 的仓储。
type region03Fixture struct {
	repo *SQLRepository
	db   *sql.DB
}

// newRegion03Fixture 建库建表；t.Cleanup 负责删库。
func newRegion03Fixture(t *testing.T, schemaName string) *region03Fixture {
	t.Helper()

	admin := openTestMySQL(t)
	mustExec(t, admin, "DROP DATABASE IF EXISTS "+schemaName)
	t.Cleanup(func() { _, _ = admin.Exec("DROP DATABASE IF EXISTS " + schemaName) })
	mustExec(t, admin, "CREATE DATABASE "+schemaName+" CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci")

	db := openTestMySQLDSN(t, mysqlDSN(schemaName))
	for _, ddl := range region03SchemaDDL {
		mustExec(t, db, ddl)
	}
	return &region03Fixture{repo: NewSQLRepository(db, nil), db: db}
}

// addNode 插一个节点（默认未归属地区、3x-ui + node_inbounds）。
func (f *region03Fixture) addNode(t *testing.T, id int64, name, status string) {
	t.Helper()
	host := fmt.Sprintf("10.0.0.%d", id)
	mustExec(t, f.db,
		"INSERT INTO nodes (id, name, host, port, driver_type, status, enabled) VALUES (?, ?, ?, 443, 'xray', ?, 1)",
		id, name, host, status)
	mustExec(t, f.db,
		"INSERT INTO xray_inbounds (node_id, tag, protocol, port, enabled) VALUES (?, ?, 'vless', 443, 1)", id, fmt.Sprintf("in-%d", id))
}

// addGroupNode 插一个已归属地区的节点（3x-ui + node_inbounds）。
func (f *region03Fixture) addGroupNode(t *testing.T, id int64, name, status string, regionID int64) {
	t.Helper()
	host := fmt.Sprintf("10.1.0.%d", id)
	mustExec(t, f.db,
		"INSERT INTO nodes (id, name, host, port, driver_type, status, enabled, region_id) VALUES (?, ?, ?, 443, 'xray', ?, 1, ?)",
		id, name, host, status, regionID)
	mustExec(t, f.db,
		"INSERT INTO xray_inbounds (node_id, tag, protocol, port, enabled) VALUES (?, ?, 'vless', 443, 1)", id, fmt.Sprintf("in-%d", id))
}

// addFullNode 插一个旧式 dispatch_mode='full' 的裸机（兼容用例）。
func (f *region03Fixture) addFullNode(t *testing.T, id int64, name, status string) {
	t.Helper()
	host := fmt.Sprintf("10.2.0.%d", id)
	mustExec(t, f.db,
		"INSERT INTO nodes (id, name, host, port, driver_type, status, enabled, dispatch_mode) VALUES (?, ?, ?, 443, 'xray', ?, 1, 'full')",
		id, name, host, status)
	mustExec(t, f.db,
		"INSERT INTO xray_inbounds (node_id, tag, protocol, port, enabled) VALUES (?, ?, 'vless', 443, 1)", id, fmt.Sprintf("in-%d", id))
}

// addRegion 建地区（strict=true 即严格组）。
func (f *region03Fixture) addRegion(t *testing.T, id int64, name string, strict bool) {
	t.Helper()
	mustExec(t, f.db, "INSERT INTO regions (id, name, sort, strict) VALUES (?, ?, 0, ?)", id, name, strict)
}

// bind 写一条 user_nodes 绑定。
func (f *region03Fixture) bind(t *testing.T, userID, nodeID int64) {
	t.Helper()
	mustExec(t, f.db, "INSERT INTO user_nodes (user_id, node_id) VALUES (?, ?)", userID, nodeID)
}

// addLegacy 把用户写进某节点的存量名单（user_nodes 不写）。
func (f *region03Fixture) addLegacy(t *testing.T, userID, nodeID int64) {
	t.Helper()
	mustExec(t, f.db, "INSERT INTO node_group_legacy (node_id, user_id) VALUES (?, ?)", nodeID, userID)
}

// addPlan 建套餐；grants 传 "" 表示 plan_grants=NULL（只拿裸机+默认组）。
func (f *region03Fixture) addPlan(t *testing.T, id int64, grants string) {
	t.Helper()
	var raw any
	if grants != "" {
		raw = grants
	}
	mustExec(t, f.db, "INSERT INTO plans (id, name, plan_grants) VALUES (?, ?, ?)",
		id, fmt.Sprintf("plan-%d", id), raw)
}

// addUser 建用户并挂套餐（planID=0 表示没套餐）。
func (f *region03Fixture) addUser(t *testing.T, userID int64, planID int64) {
	t.Helper()
	var raw any
	if planID > 0 {
		raw = planID
	}
	mustExec(t, f.db, "INSERT INTO users (id, plan_id) VALUES (?, ?)", userID, raw)
}

// ids 把节点列表压成 id 序列。
func nodeIDs(nodes []Node) []int64 {
	out := make([]int64, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.ID)
	}
	return out
}

// equalIDs 断言两个 id 序列完全相等（顺序也算）。
func equalIDs(t *testing.T, got, want []int64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("节点 id 数量不符：期望 %v，实际 %v", want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("节点 id 不符：期望 %v，实际 %v", want, got)
		}
	}
}

// ─────────── 用例 1：裸机（未归组）→ 全量，人人可见 ───────────

func TestRegion03BareNodesVisibleToAll(t *testing.T) {
	f := newRegion03Fixture(t, "ch_region03_bare")
	f.addNode(t, 1, "node-1", "online")
	f.addNode(t, 2, "node-2", "online")
	f.addNode(t, 3, "node-3", "online")

	nodes, err := f.repo.SubscribableNodes(context.Background(), "vless", 99)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	equalIDs(t, nodeIDs(nodes), []int64{1, 2, 3})
}

// ─────────── 用例 2：默认组「只发绑定 / 存量」：没绑没存量→0；绑了→只看绑的那台 ───────────

func TestRegion03DefaultGroupOnlyBoundOrLegacy(t *testing.T) {
	f := newRegion03Fixture(t, "ch_region03_follow")
	f.addRegion(t, 10, "默认组", false)
	f.addGroupNode(t, 1, "node-1", "online", 10)
	f.addGroupNode(t, 2, "node-2", "online", 10)

	// 用户 99：本组一条绑定都没有、也不在存量名单 → 默认不下发，0 台可见。
	nodes, err := f.repo.SubscribableNodes(context.Background(), "vless", 99)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	equalIDs(t, nodeIDs(nodes), []int64{})

	// 用户 99 写进 node-1 的存量名单（user_nodes 仍为 0）→ 只看到 node-1。
	f.addLegacy(t, 99, 1)
	nodes, err = f.repo.SubscribableNodes(context.Background(), "vless", 99)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	equalIDs(t, nodeIDs(nodes), []int64{1})

	// 用户 7：在本组绑了 node-1 → 只看 node-1（每人 1 台）。
	f.bind(t, 7, 1)
	nodes, err = f.repo.SubscribableNodes(context.Background(), "vless", 7)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	equalIDs(t, nodeIDs(nodes), []int64{1})
}

// ─────────── 用例 3：严格组默认不可见；套餐勾整组 → 整组全给 ───────────

func TestRegion03StrictRegionInvisibleUnlessGranted(t *testing.T) {
	f := newRegion03Fixture(t, "ch_region03_strict")
	f.addRegion(t, 20, "严格组", true)
	f.addGroupNode(t, 1, "node-1", "online", 20)
	f.addGroupNode(t, 2, "node-2", "online", 20)

	// 无勾选（没套餐）：严格组一台看不到。
	nodes, err := f.repo.SubscribableNodes(context.Background(), "vless", 99)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	equalIDs(t, nodeIDs(nodes), []int64{})

	// 套餐勾整组 20 → 整组两台都给，不均衡。
	f.addPlan(t, 5, `{"regions":[20]}`)
	f.addUser(t, 7, 5)
	nodes, err = f.repo.SubscribableNodes(context.Background(), "vless", 7)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	equalIDs(t, nodeIDs(nodes), []int64{1, 2})
}

// ─────────── 用例 4：严格组只勾整台 → 只有那台 ───────────

func TestRegion03StrictNodeGrant(t *testing.T) {
	f := newRegion03Fixture(t, "ch_region03_node")
	f.addRegion(t, 20, "严格组", true)
	f.addGroupNode(t, 1, "node-1", "online", 20)
	f.addGroupNode(t, 2, "node-2", "online", 20)

	f.addPlan(t, 5, `{"nodes":[2]}`)
	f.addUser(t, 7, 5)
	nodes, err := f.repo.SubscribableNodes(context.Background(), "vless", 7)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	equalIDs(t, nodeIDs(nodes), []int64{2})
}

// ─────────── 用例 5：严格组离线节点排除 ───────────

func TestRegion03StrictOfflineExcluded(t *testing.T) {
	f := newRegion03Fixture(t, "ch_region03_off")
	f.addRegion(t, 20, "严格组", true)
	f.addGroupNode(t, 1, "node-1", "online", 20)
	f.addGroupNode(t, 2, "node-2", "offline", 20)
	f.addPlan(t, 5, `{"regions":[20]}`)
	f.addUser(t, 7, 5)
	nodes, err := f.repo.SubscribableNodes(context.Background(), "vless", 7)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	equalIDs(t, nodeIDs(nodes), []int64{1})
}

// ─────────── 用例 6：旧 dispatch_mode='full' 兼容 → 仍全量可见 ───────────

func TestRegion03LegacyFullStillVisible(t *testing.T) {
	f := newRegion03Fixture(t, "ch_region03_fullcompat")
	f.addFullNode(t, 1, "node-1", "online")
	f.addFullNode(t, 2, "node-2", "online")
	nodes, err := f.repo.SubscribableNodes(context.Background(), "vless", 99)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	equalIDs(t, nodeIDs(nodes), []int64{1, 2})
}

// ─────────── 用例 7：默认组两个用户各绑各的 → 各看各的 1 台 ───────────

func TestRegion03TwoUsersOwnNodes(t *testing.T) {
	f := newRegion03Fixture(t, "ch_region03_two")
	f.addRegion(t, 10, "默认组", false)
	f.addGroupNode(t, 1, "node-1", "online", 10)
	f.addGroupNode(t, 2, "node-2", "online", 10)
	f.addGroupNode(t, 3, "node-3", "online", 10)
	f.bind(t, 11, 1)
	f.bind(t, 12, 3)

	nodes, err := f.repo.SubscribableNodes(context.Background(), "vless", 11)
	if err != nil {
		t.Fatalf("用户 11 查询失败: %v", err)
	}
	equalIDs(t, nodeIDs(nodes), []int64{1})

	nodes, err = f.repo.SubscribableNodes(context.Background(), "vless", 12)
	if err != nil {
		t.Fatalf("用户 12 查询失败: %v", err)
	}
	equalIDs(t, nodeIDs(nodes), []int64{3})
}
