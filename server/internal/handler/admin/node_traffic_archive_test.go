package admin

// 删节点前流量流水归档的真库回归（复用 region24 基建，独立库 ch_region25_*，自建自删）。
//
// 背景（2026-12-12「流量被重置」排查定案的关键）：user_traffic_daily/hourly 都挂着
// node_id 外键 ON DELETE CASCADE，删节点会把该节点全部用户的流水静默毁掉 —— 而流水是
// 「已用流量对不上」类纠纷的唯一取证链。DeleteNode 现在在同一事务里先把流水搬进
// user_traffic_daily_archive（无外键），再删节点。
//
// 验证的全是 SQL 语义（fake store 证明不了）：
//   - 强制删除后归档表里有源表的全部行，node_name 冗余正确，源表清空；
//   - 隔壁节点的流水一行不动；
//   - 归档表没有外键 —— 节点/用户行删掉后归档行必须原地存活（取证链不能跟着没）；
//   - 审计 error 字段带「流量流水已归档 N 行」。
//
// 变异测试锚点：删掉 DeleteNode 里的 archiveNodeTraffic 调用 → 两条用例都红。

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

// region25DDL 在 region24 基础上补流水三张表（无外键版：本仓测试库约定「故意不带外键」，
// 老库可能没有级联，靠 DeleteNode 自己清干净 —— 归档逻辑必须在外键缺失时也成立）。
//
// users 表带 name 列：证明归档时优先抄 users.name；个别自建库没有 name 列时会退回
// email（见 TestRegion25ArchiveUserNameFallsBackToEmail）。
var region25DDL = append(append([]string{}, region24DDL...),
	`CREATE TABLE user_traffic_daily (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		user_id bigint unsigned NOT NULL,
		node_id bigint unsigned NOT NULL,
		date date NOT NULL,
		up_delta bigint unsigned NOT NULL DEFAULT 0,
		down_delta bigint unsigned NOT NULL DEFAULT 0,
		weighted_delta bigint unsigned NOT NULL DEFAULT 0,
		created_at timestamp NULL DEFAULT NULL,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id),
		UNIQUE KEY user_traffic_daily_user_id_node_id_date_unique (user_id, node_id, date)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE user_traffic_hourly (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		user_id bigint unsigned NOT NULL,
		node_id bigint unsigned NOT NULL,
		hour_start datetime NOT NULL,
		up_delta bigint unsigned NOT NULL DEFAULT 0,
		down_delta bigint unsigned NOT NULL DEFAULT 0,
		weighted_delta bigint unsigned NOT NULL DEFAULT 0,
		created_at timestamp NULL DEFAULT NULL,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id),
		UNIQUE KEY user_traffic_hourly_unique (user_id, node_id, hour_start)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE users (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		name varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
		email varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE user_traffic_daily_archive (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		user_id bigint unsigned NOT NULL,
		node_id bigint unsigned NOT NULL,
		user_name varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
		node_name varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
		date date NOT NULL,
		up_delta bigint unsigned NOT NULL DEFAULT 0,
		down_delta bigint unsigned NOT NULL DEFAULT 0,
		weighted_delta bigint unsigned NOT NULL DEFAULT 0,
		archived_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id),
		KEY user_traffic_daily_archive_user_id_date_index (user_id, date)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
)

// region25SeedTraffic 给节点铺流水：daily 一行、hourly 一行，返回行数。
func region25SeedTraffic(t *testing.T, db *sql.DB, nodeID, userID uint64) {
	t.Helper()
	now := time.Now().UTC()
	if _, err := db.Exec(
		"INSERT INTO user_traffic_daily (user_id, node_id, date, up_delta, down_delta, weighted_delta, created_at, updated_at) "+
			"VALUES (?, ?, ?, 111, 222, 333, ?, ?)", userID, nodeID, now.AddDate(0, 0, -1).Format("2006-01-02"), now, now); err != nil {
		t.Fatalf("铺 daily 流水失败: %v", err)
	}
	if _, err := db.Exec(
		"INSERT INTO user_traffic_hourly (user_id, node_id, hour_start, up_delta, down_delta, weighted_delta, created_at, updated_at) "+
			"VALUES (?, ?, ?, 10, 20, 30, ?, ?)", userID, nodeID, now.Truncate(time.Hour), now, now); err != nil {
		t.Fatalf("铺 hourly 流水失败: %v", err)
	}
}

// TestRegion25ForceDeleteArchivesTraffic：强制删除节点，流水先进归档表再随源表清空；
// 隔壁节点流水不动；审计写明归档行数。
func TestRegion25ForceDeleteArchivesTraffic(t *testing.T) {
	db := newRegion24DBWithDDL(t, "ch_region25_archive", region25DDL)
	region24SeedRegion(t, db)
	store := NewNodeSQLStore(db, nil)
	ctx := context.Background()

	doomed := region24SeedNode(t, db, "HK-1")
	other := region24SeedNode(t, db, "HK-2")
	region25SeedTraffic(t, db, doomed, 7)
	region25SeedTraffic(t, db, other, 8)

	if err := store.DeleteNode(ctx, NodeDeleteInput{ID: doomed, Force: true, Actor: "ops-admin"}); err != nil {
		t.Fatalf("强制删除应成功: %v", err)
	}

	// 源表该节点的行清空、归档表收下 2 行（daily+hourly），user/node 信息保真。
	if n := region24Count(t, db, "SELECT COUNT(*) FROM user_traffic_daily WHERE node_id = ?", doomed); n != 0 {
		t.Fatalf("删除后 user_traffic_daily 应无该节点残留，实际 %d 行", n)
	}
	if n := region24Count(t, db, "SELECT COUNT(*) FROM user_traffic_hourly WHERE node_id = ?", doomed); n != 0 {
		t.Fatalf("删除后 user_traffic_hourly 应无该节点残留，实际 %d 行", n)
	}
	if n := region24Count(t, db, "SELECT COUNT(*) FROM user_traffic_daily_archive WHERE node_id = ?", doomed); n != 2 {
		t.Fatalf("归档表应收下 2 行（daily+hourly），实际 %d 行", n)
	}
	var userID, nodeName string
	var dateVal, weighted string
	if err := db.QueryRow(
		"SELECT user_id, node_name, CAST(date AS CHAR), CAST(weighted_delta AS CHAR) "+
			"FROM user_traffic_daily_archive WHERE node_id = ? ORDER BY id LIMIT 1", doomed).
		Scan(&userID, &nodeName, &dateVal, &weighted); err != nil {
		t.Fatalf("读归档行失败: %v", err)
	}
	if userID != "7" || nodeName != "HK-1" || weighted != "333" {
		t.Fatalf("归档行内容不对: user=%s node_name=%s weighted=%s", userID, nodeName, weighted)
	}

	// 隔壁节点流水一行不动。
	if n := region24Count(t, db, "SELECT COUNT(*) FROM user_traffic_daily WHERE node_id = ?", other); n != 1 {
		t.Fatalf("隔壁节点 daily 流水被误删，实际剩 %d 行", n)
	}
	if n := region24Count(t, db, "SELECT COUNT(*) FROM user_traffic_daily_archive WHERE node_id = ?", other); n != 0 {
		t.Fatalf("隔壁节点不该有归档行，实际 %d 行", n)
	}

	// 审计带归档行数。
	var note string
	if err := db.QueryRow(
		"SELECT error FROM operation_logs ORDER BY id DESC LIMIT 1").Scan(&note); err != nil {
		t.Fatalf("读审计失败: %v", err)
	}
	if !strings.Contains(note, "流量流水已归档 2 行") {
		t.Fatalf("审计应写明归档行数，实际 %q", note)
	}
}

// TestRegion25ArchiveOutlivesNode：归档表无外键 —— 节点删除后归档行必须原地存活
// （取证链不能跟着节点一起没）。用归档行存活 + nodes 行已删来钉死这一点。
func TestRegion25ArchiveOutlivesNode(t *testing.T) {
	db := newRegion24DBWithDDL(t, "ch_region25_outlive", region25DDL)
	region24SeedRegion(t, db)
	store := NewNodeSQLStore(db, nil)
	ctx := context.Background()

	doomed := region24SeedNode(t, db, "JP-9")
	region25SeedTraffic(t, db, doomed, 9)

	if err := store.DeleteNode(ctx, NodeDeleteInput{ID: doomed, Force: true}); err != nil {
		t.Fatalf("强制删除应成功: %v", err)
	}
	if n := region24Count(t, db, "SELECT COUNT(*) FROM nodes WHERE id = ?", doomed); n != 0 {
		t.Fatalf("节点应已删除，实际还在")
	}
	if n := region24Count(t, db, "SELECT COUNT(*) FROM user_traffic_daily_archive WHERE node_id = ?", doomed); n != 2 {
		t.Fatalf("节点没了归档行必须还在（取证链），实际 %d 行", n)
	}
}

// region25SeedUser 插一个用户（归档时用户名优先取 name，没有 name 列时退回 email）。
func region25SeedUser(t *testing.T, db *sql.DB, id uint64, name, email string) {
	t.Helper()
	if _, err := db.Exec("INSERT INTO users (id, name, email) VALUES (?, ?, ?)", id, name, email); err != nil {
		t.Fatalf("插用户失败: %v", err)
	}
}

// TestRegion25ArchiveRedundantUserName 测的是归档行把用户名一起抄过去：优先 users.name；
// 该行为 NULL/空串时退回 email（自建库加了 name 列却没回填）。取证链里没有用户行可 JOIN，
// 只剩 user_id 无法对账。
func TestRegion25ArchiveRedundantUserName(t *testing.T) {
	db := newRegion24DBWithDDL(t, "ch_region25_username", region25DDL)
	region24SeedRegion(t, db)
	store := NewNodeSQLStore(db, nil)
	ctx := context.Background()

	region25SeedUser(t, db, 7, "张三", "zhang@example.com")
	region25SeedUser(t, db, 8, "", "li@example.com") // name 空串 → 退回 email

	doomed := region24SeedNode(t, db, "HK-1")
	region25SeedTraffic(t, db, doomed, 7)
	region25SeedTraffic(t, db, doomed, 8)

	if err := store.DeleteNode(ctx, NodeDeleteInput{ID: doomed, Force: true}); err != nil {
		t.Fatalf("强制删除应成功: %v", err)
	}

	got := map[uint64]string{}
	rows, err := db.Query("SELECT user_id, CAST(user_name AS CHAR) FROM user_traffic_daily_archive WHERE node_id = ?", doomed)
	if err != nil {
		t.Fatalf("读归档行失败: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			uid  uint64
			name string
		)
		if err := rows.Scan(&uid, &name); err != nil {
			t.Fatalf("扫归档行失败: %v", err)
		}
		got[uid] = name
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("遍历归档行失败: %v", err)
	}
	if got[7] != "张三" {
		t.Fatalf("user 7 的归档用户名 = %q，期望 users.name「张三」", got[7])
	}
	if got[8] != "li@example.com" {
		t.Fatalf("user 8 的归档用户名 = %q，期望回退到 email「li@example.com」", got[8])
	}
}

// region25NoNameDDL 与 region25DDL 相同，但 users 只有 email（本仓 schema 的真实形态）。
var region25NoNameDDL = func() []string {
	out := append([]string{}, region24DDL...)
	out = append(out,
		`CREATE TABLE users (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			email varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
			PRIMARY KEY (id)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)
	return out
}()

// TestRegion25ArchiveUserNameFallsBackToEmail 验证现役库的 users 没有 name 列 —— 归档
// 查询绝不能因此报 1054 而阻断删除，用户名按 email 抄。
func TestRegion25ArchiveUserNameFallsBackToEmail(t *testing.T) {
	db := newRegion24DBWithDDL(t, "ch_region25_noname", append(append([]string{}, region25NoNameDDL...),
		`CREATE TABLE user_traffic_daily (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			user_id bigint unsigned NOT NULL,
			node_id bigint unsigned NOT NULL,
			date date NOT NULL,
			up_delta bigint unsigned NOT NULL DEFAULT 0,
			down_delta bigint unsigned NOT NULL DEFAULT 0,
			weighted_delta bigint unsigned NOT NULL DEFAULT 0,
			PRIMARY KEY (id)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		`CREATE TABLE user_traffic_daily_archive (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			user_id bigint unsigned NOT NULL,
			node_id bigint unsigned NOT NULL,
			user_name varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
			node_name varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
			date date NOT NULL,
			up_delta bigint unsigned NOT NULL DEFAULT 0,
			down_delta bigint unsigned NOT NULL DEFAULT 0,
			weighted_delta bigint unsigned NOT NULL DEFAULT 0,
			archived_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`))
	region24SeedRegion(t, db)
	store := NewNodeSQLStore(db, nil)
	ctx := context.Background()

	if _, err := db.Exec("INSERT INTO users (id, email) VALUES (7, 'zhang@example.com')"); err != nil {
		t.Fatalf("插用户失败: %v", err)
	}
	doomed := region24SeedNode(t, db, "HK-1")
	if _, err := db.Exec(
		"INSERT INTO user_traffic_daily (user_id, node_id, date, up_delta, down_delta, weighted_delta) "+
			"VALUES (7, ?, '2026-12-11', 1, 2, 3)", doomed); err != nil {
		t.Fatalf("铺 daily 流水失败: %v", err)
	}

	if err := store.DeleteNode(ctx, NodeDeleteInput{ID: doomed, Force: true}); err != nil {
		t.Fatalf("没有 users.name 列时归档应回退 email、不阻断删除，实际失败: %v", err)
	}
	var name string
	if err := db.QueryRow(
		"SELECT CAST(user_name AS CHAR) FROM user_traffic_daily_archive WHERE node_id = ?", doomed).Scan(&name); err != nil {
		t.Fatalf("读归档行失败: %v", err)
	}
	if name != "zhang@example.com" {
		t.Fatalf("归档用户名 = %q，期望 email「zhang@example.com」", name)
	}
}

// TestRegion25ArchiveFailureBlocksDelete 验证归档出现 SQL 错误时删除必须回滚 ——
// 节点还在、源表流水还在、不留审计。
//
// 用一张缺 date 列的归档表制造真实的 INSERT 失败（不是伪造错误）。
// 变异锚点：把 DeleteNode 里 archiveNodeTraffic 的错误判定改回「只记审计不阻断」，
// 本用例变红（节点被删、流水丢失）。
func TestRegion25ArchiveFailureBlocksDelete(t *testing.T) {
	ddl := append(append([]string{}, region24DDL...),
		`CREATE TABLE user_traffic_daily (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			user_id bigint unsigned NOT NULL,
			node_id bigint unsigned NOT NULL,
			date date NOT NULL,
			up_delta bigint unsigned NOT NULL DEFAULT 0,
			down_delta bigint unsigned NOT NULL DEFAULT 0,
			weighted_delta bigint unsigned NOT NULL DEFAULT 0,
			PRIMARY KEY (id)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		// 归档表缺 date 列：INSERT 一定失败（1054 Unknown column 'date'）。
		`CREATE TABLE user_traffic_daily_archive (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			user_id bigint unsigned NOT NULL,
			node_id bigint unsigned NOT NULL,
			user_name varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
			node_name varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
			up_delta bigint unsigned NOT NULL DEFAULT 0,
			down_delta bigint unsigned NOT NULL DEFAULT 0,
			weighted_delta bigint unsigned NOT NULL DEFAULT 0,
			archived_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)
	db := newRegion24DBWithDDL(t, "ch_region25_fail", ddl)
	region24SeedRegion(t, db)
	store := NewNodeSQLStore(db, nil)
	ctx := context.Background()

	doomed := region24SeedNode(t, db, "HK-1")
	if _, err := db.Exec(
		"INSERT INTO user_traffic_daily (user_id, node_id, date, up_delta, down_delta, weighted_delta) "+
			"VALUES (7, ?, '2026-12-11', 1, 2, 3)", doomed); err != nil {
		t.Fatalf("铺 daily 流水失败: %v", err)
	}

	err := store.DeleteNode(ctx, NodeDeleteInput{ID: doomed, Force: true})
	if err == nil {
		t.Fatalf("归档失败时必须中止删除，实际删除成功")
	}
	if !strings.Contains(err.Error(), "流量流水归档失败，已中止删除") {
		t.Fatalf("错误文案应说明已中止删除，实际 %q", err.Error())
	}
	// 整笔事务回滚：节点、流水、审计都不能有变化。
	if n := region24Count(t, db, "SELECT COUNT(*) FROM nodes WHERE id = ?", doomed); n != 1 {
		t.Fatalf("归档失败后节点应仍在，实际 %d 行", n)
	}
	if n := region24Count(t, db, "SELECT COUNT(*) FROM user_traffic_daily WHERE node_id = ?", doomed); n != 1 {
		t.Fatalf("归档失败后源表流水应原样保留，实际 %d 行", n)
	}
	if n := region24Count(t, db, "SELECT COUNT(*) FROM operation_logs"); n != 0 {
		t.Fatalf("归档失败中止时不该留审计，实际 %d 行", n)
	}
}

// region26SeedArchive 直接往归档表铺一行（查询接口只读归档表，不必真走删节点）。
func region26SeedArchive(t *testing.T, db *sql.DB, userID, nodeID uint64, userName, nodeName, date string, weighted uint64) {
	t.Helper()
	now := time.Now().UTC()
	if _, err := db.Exec(
		"INSERT INTO user_traffic_daily_archive "+
			"(user_id, node_id, user_name, node_name, date, up_delta, down_delta, weighted_delta, archived_at) "+
			"VALUES (?, ?, ?, ?, ?, 1, 2, ?, ?)", userID, nodeID, userName, nodeName, date, weighted, now); err != nil {
		t.Fatalf("铺归档行失败: %v", err)
	}
}

// archiveIDs 取当前页归档行的 id（按接口返回的顺序），断言排序用。
func archiveIDs(t *testing.T, rows []TrafficArchiveRow) []uint64 {
	t.Helper()
	out := make([]uint64, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.ID)
	}
	return out
}

// TestRegion26ArchiveQueryFilters：归档查询的筛选 SQL 语义（真库才能证明）。
//
//   - user_id / node_id 各自筛、组合筛取交集；
//   - date 区间是闭区间，且只给一端也能筛；
//   - 排序 date DESC, id DESC；
//   - 分页 total 是筛选后的总数，越界页回空。
//
// 变异测试锚点：把 trafficArchiveWhere 里任一条件去掉、或把 ORDER BY 改掉，对应用例变红。
func TestRegion26ArchiveQueryFilters(t *testing.T) {
	db := newRegion24DBWithDDL(t, "ch_region26_archive_query", region25DDL)
	store := NewTrafficArchiveSQLStore(db)
	ctx := context.Background()

	// id 自增即插入顺序；date 故意与 id 不同序，才能分清按哪个排。
	region26SeedArchive(t, db, 7, 30, "u7", "HK-1", "2026-12-10", 100) // id 1
	region26SeedArchive(t, db, 8, 30, "u8", "HK-1", "2026-12-11", 200) // id 2
	region26SeedArchive(t, db, 7, 31, "u7", "JP-2", "2026-12-12", 300) // id 3
	region26SeedArchive(t, db, 7, 30, "u7", "HK-1", "2026-12-12", 400) // id 4
	region26SeedArchive(t, db, 9, 32, "", "SG-3", "2026-12-09", 500)   // id 5

	id := func(v uint64) *uint64 { return &v }
	eq := func(name string, got, want []uint64) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: 行 = %v，期望 %v", name, got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%s: 行 = %v，期望 %v", name, got, want)
			}
		}
	}

	// 不筛：全部 5 行，date DESC, id DESC。
	rows, total, err := store.ArchivePage(ctx, TrafficArchiveFilter{}, 1, 50)
	if err != nil {
		t.Fatalf("查询归档失败: %v", err)
	}
	if total != 5 {
		t.Fatalf("total = %d，期望 5", total)
	}
	eq("全量排序", archiveIDs(t, rows), []uint64{4, 3, 2, 1, 5})

	// 按用户筛。
	rows, total, err = store.ArchivePage(ctx, TrafficArchiveFilter{UserID: id(7)}, 1, 50)
	if err != nil || total != 3 {
		t.Fatalf("user_id=7: total = %d err = %v，期望 3", total, err)
	}
	eq("user_id=7", archiveIDs(t, rows), []uint64{4, 3, 1})

	// 按节点筛。
	rows, total, err = store.ArchivePage(ctx, TrafficArchiveFilter{NodeID: id(30)}, 1, 50)
	if err != nil || total != 3 {
		t.Fatalf("node_id=30: total = %d err = %v，期望 3", total, err)
	}
	eq("node_id=30", archiveIDs(t, rows), []uint64{4, 2, 1})

	// 用户 + 节点取交集。
	rows, total, err = store.ArchivePage(ctx, TrafficArchiveFilter{UserID: id(7), NodeID: id(30)}, 1, 50)
	if err != nil || total != 2 {
		t.Fatalf("user_id=7+node_id=30: total = %d err = %v，期望 2", total, err)
	}
	eq("user+node", archiveIDs(t, rows), []uint64{4, 1})

	// 日期闭区间：两端都含。
	rows, total, err = store.ArchivePage(ctx, TrafficArchiveFilter{DateFrom: "2026-12-10", DateTo: "2026-12-11"}, 1, 50)
	if err != nil || total != 2 {
		t.Fatalf("date 12-10..12-11: total = %d err = %v，期望 2", total, err)
	}
	eq("日期闭区间", archiveIDs(t, rows), []uint64{2, 1})

	// 只给起点 / 只给终点。
	if _, total, err = store.ArchivePage(ctx, TrafficArchiveFilter{DateFrom: "2026-12-12"}, 1, 50); err != nil || total != 2 {
		t.Fatalf("date_from=12-12: total = %d err = %v，期望 2", total, err)
	}
	if _, total, err = store.ArchivePage(ctx, TrafficArchiveFilter{DateTo: "2026-12-09"}, 1, 50); err != nil || total != 1 {
		t.Fatalf("date_to=12-09: total = %d err = %v，期望 1", total, err)
	}

	// 行字段原样读出；user_name 为空串时保留空串（归档时读不到用户名落的 ''），不是 null。
	rows, _, err = store.ArchivePage(ctx, TrafficArchiveFilter{NodeID: id(32)}, 1, 50)
	if err != nil || len(rows) != 1 {
		t.Fatalf("node_id=32: rows = %d err = %v", len(rows), err)
	}
	r := rows[0]
	if r.UserID != 9 || r.UserName == nil || *r.UserName != "" || r.NodeName == nil || *r.NodeName != "SG-3" ||
		r.Date != "2026-12-09" || r.UpDelta != 1 || r.DownDelta != 2 || r.WeightedDelta != 500 || r.ArchivedAt == nil {
		t.Fatalf("行字段不对: %+v", r)
	}

	// 分页：每页 2 条共 3 页；越界页回空但 total 仍是筛选后的总数。
	rows, total, err = store.ArchivePage(ctx, TrafficArchiveFilter{UserID: id(7)}, 2, 2)
	if err != nil || total != 3 || len(rows) != 1 {
		t.Fatalf("第 2 页: total = %d rows = %d err = %v，期望 total 3、1 行", total, len(rows), err)
	}
	eq("第 2 页", archiveIDs(t, rows), []uint64{1})
	rows, total, err = store.ArchivePage(ctx, TrafficArchiveFilter{UserID: id(7)}, 9, 2)
	if err != nil || total != 3 || len(rows) != 0 {
		t.Fatalf("越界页: total = %d rows = %d err = %v，期望 total 3、0 行", total, len(rows), err)
	}
}
