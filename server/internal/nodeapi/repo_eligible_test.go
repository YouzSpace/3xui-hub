package nodeapi

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

// ───────────────────── 地区分片：节点下发按绑定过滤（实连 MySQL） ─────────────────────
//
// 只验证 eligibleUsers 的过滤语义，不碰 render()/订阅/对账（按 nodes.dispatch_mode）：
//   - full → 全量（不看绑定）
//   - group → 只返回绑到本节点的用户
//   - inherit（默认）→ 本节点没有任何绑定记录 → 全量（老部署升级后行为不变）；
//     本节点有绑定记录 → 只返回绑到本节点的用户
//   - plan_id 为空 / enabled=0 / traffic_disabled_at 非空的用户，绑定了也不返回
//
// 刻意不用 controlhub_test 做主战场（那里有真实业务数据会被断言干扰）；
// 这里自建 ch_region02_eligible 库，跑完 DROP，不污染本机任何已有库。

// region02TestDSN 连本机 MySQL（root/空密码），可用 REGION02_MYSQL_DSN 覆盖。
func region02TestDSN() string {
	if dsn := os.Getenv("REGION02_MYSQL_DSN"); dsn != "" {
		return dsn
	}
	return "root:@tcp(127.0.0.1:3306)/?timeout=3s"
}

// region02WithSchema 把 DSN 的默认库换成 schema，并补齐生产同款参数
// （parseTime=true&loc=UTC 与 config.DBConfig.DSN() 一致，否则 datetime 扫不进 time.Time）。
func region02WithSchema(dsn, schema string) string {
	slash := strings.LastIndex(dsn, "/")
	if slash < 0 {
		return dsn
	}
	return dsn[:slash+1] + schema + "?charset=utf8mb4&collation=utf8mb4_unicode_ci&parseTime=true&loc=UTC&timeout=3s"
}

// region02DDL 建本次断言用到的表（组级下发模型：users + user_nodes + nodes + regions + xray_inbounds + plans）。
const region02DDL = `
CREATE TABLE users (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  uuid char(36) COLLATE utf8mb4_unicode_ci NOT NULL,
  protocol varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'vless',
  plan_id bigint unsigned DEFAULT NULL,
  traffic_limit bigint NOT NULL DEFAULT '0',
  expired_at datetime DEFAULT NULL,
  enabled tinyint(1) NOT NULL DEFAULT '1',
  traffic_disabled_at timestamp NULL DEFAULT NULL,
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE user_nodes (
  user_id bigint unsigned NOT NULL,
  node_id bigint unsigned NOT NULL,
  PRIMARY KEY (user_id, node_id),
  KEY idx_node (node_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE node_group_legacy (
  node_id bigint unsigned NOT NULL,
  user_id bigint unsigned NOT NULL,
  created_at timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY (node_id, user_id),
  KEY idx_user (user_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE regions (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  name varchar(64) NOT NULL DEFAULT '',
  sort int NOT NULL DEFAULT 0,
  strict tinyint(1) NOT NULL DEFAULT 0,
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE nodes (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  region_id bigint unsigned DEFAULT NULL,
  dispatch_mode varchar(16) NOT NULL DEFAULT 'inherit',
  enabled tinyint(1) NOT NULL DEFAULT 1,
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE xray_inbounds (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  node_id bigint unsigned NOT NULL,
  region_id bigint unsigned DEFAULT NULL,
  enabled tinyint(1) NOT NULL DEFAULT 1,
  PRIMARY KEY (id),
  KEY idx_node (node_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE plans (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  include_local tinyint(1) NOT NULL DEFAULT 1,
  plan_grants json DEFAULT NULL,
  region_ids json DEFAULT NULL,
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
`

// newRegion02Repo 建干净测试库 + 两张表，返回 Repo；t.Cleanup 负责 DROP。
func newRegion02Repo(t *testing.T) *Repo {
	t.Helper()

	// 库名带 pid：多个 lane/多次运行可能同时跑这个用例，
	// 固定库名会互相 DROP（实测会把对方的库在自己跑到一半时删掉，报 1049）。
	schema := fmt.Sprintf("ch_region02_eligible_%d", os.Getpid())

	admin, err := sql.Open("mysql", region02TestDSN())
	if err != nil {
		t.Skipf("打不开 MySQL（%v），跳过节点下发过滤集成测试", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("连不上 MySQL（%v），跳过节点下发过滤集成测试", err)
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

// seedRegion02Users 准备 6 个用户：u1/u2/u3 合格，u4 无套餐、u5 禁用、u6 流量禁用。
// u2 带 expired_at，用来顺带确认扫进 RenderUser 的时间列没被这次改动动到。
func seedRegion02Users(t *testing.T, r *Repo) {
	t.Helper()

	const ins = "INSERT INTO users (id, uuid, protocol, plan_id, traffic_limit, expired_at, enabled, traffic_disabled_at) VALUES "
	rows := []struct {
		id      int64
		planID  any
		expired any
		enabled int
		// trafficDisabled 为 true 时写 now()
		trafficDisabled bool
	}{
		{id: 1, planID: 1, expired: nil, enabled: 1},
		{id: 2, planID: 1, expired: time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC), enabled: 1},
		{id: 3, planID: 2, expired: nil, enabled: 1},
		{id: 4, planID: nil, expired: nil, enabled: 1},                      // 无套餐
		{id: 5, planID: 1, expired: nil, enabled: 0},                        // 禁用
		{id: 6, planID: 1, expired: nil, enabled: 1, trafficDisabled: true}, // 流量禁用
	}
	var values []string
	for _, u := range rows {
		dis := "NULL"
		if u.trafficDisabled {
			dis = "NOW()"
		}
		values = append(values, fmt.Sprintf(
			"(%d, '%s', 'vless', %s, 107374182400, %s, %d, %s)",
			u.id, fmt.Sprintf("00000000-0000-0000-0000-00000000000%d", u.id),
			sqlLiteral(u.planID), sqlLiteral(u.expired), u.enabled, dis))
	}
	if _, err := r.DB.Exec(ins + strings.Join(values, ", ")); err != nil {
		t.Fatalf("插入测试用户失败: %v", err)
	}
	// 套餐：1 号普通（无严格勾选），2 号勾了严格组 8。
	mustExecR(r, "INSERT INTO plans (id, include_local, plan_grants) VALUES (1, 1, NULL)")
	mustExecR(r, `INSERT INTO plans (id, include_local, plan_grants) VALUES (2, 1, '{"regions":[8]}')`)
	// 组：7 默认组，8 严格组。
	mustExecR(r, "INSERT INTO regions (id, name, strict) VALUES (7, '香港', 0)")
	mustExecR(r, "INSERT INTO regions (id, name, strict) VALUES (8, '美国静态', 1)")
}

// mustExecR 是测试里的「执行失败就 Fatal」小工具。
func mustExecR(r *Repo, query string, args ...any) {
	// 由调用方的 t 记录失败不方便（没有 t 参数），这里直接 panic：测试会立刻暴露。
	if _, err := r.DB.Exec(query, args...); err != nil {
		panic(err)
	}
}

// sqlLiteral 把 nil / int64 / time.Time 转成 SQL 字面量（测试数据量小，不走占位符更直观）。
func sqlLiteral(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case int:
		return fmt.Sprintf("%d", x)
	case int64:
		return fmt.Sprintf("%d", x)
	case time.Time:
		return "'" + x.Format("2006-01-02 15:04:05") + "'"
	default:
		return "NULL"
	}
}

func bindRegion02(t *testing.T, r *Repo, nodeID int64, userIDs ...int64) {
	t.Helper()
	for _, uid := range userIDs {
		if _, err := r.DB.Exec("INSERT INTO user_nodes (user_id, node_id) VALUES (?, ?)", uid, nodeID); err != nil {
			t.Fatalf("插入绑定 (%d,%d) 失败: %v", uid, nodeID, err)
		}
	}
}

// eligibleIDs 跑一次 eligibleUsers 并把结果压成排序后的 id 列表。
func eligibleIDs(t *testing.T, r *Repo, node Node) []int64 {
	t.Helper()
	users, err := r.eligibleUsers(context.Background(), node)
	if err != nil {
		t.Fatalf("eligibleUsers(node=%d) 出错: %v", node.ID, err)
	}
	ids := make([]int64, 0, len(users))
	for _, u := range users {
		ids = append(ids, u.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// nodeIn 构造一个 inherit（默认）节点：下发是否按绑定切片由「本节点有没有绑定」决定。
func nodeIn(id int64) Node { return Node{ID: id} }

// nodeMode 构造一个指定分发模式的节点。
func nodeMode(id int64, mode string) Node { return Node{ID: id, DispatchMode: mode} }

func int64p(v int64) *int64 { return &v }

func assertIDs(t *testing.T, label string, got, want []int64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s：得到 %v，期望 %v", label, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s：得到 %v，期望 %v", label, got, want)
		}
	}
}

// TestEligibleUsersByGroupModel 是节点注入口径的验收用例（组级下发模型）：
//
//	裸机                        → 全量（纯严格套餐用户除外）
//	默认组：本组绑过某台          → 只看那一台（每人 1 台）
//	严格组：套餐勾了才注入        → 没勾的一个都不注入
//
// 对账 / 订阅 / App 节点列表共用同一套判定（groupdispatch），这里钉住裸内核注入这一路。
func TestEligibleUsersByGroupModel(t *testing.T) {
	r := newRegion02Repo(t)
	seedRegion02Users(t, r)

	// 节点布局：101/102 在默认组 7；103 裸机；104/105 在严格组 8。
	mustExecR(r, "INSERT INTO nodes (id, region_id) VALUES (101, 7), (102, 7), (103, NULL), (104, 8), (105, 8)")

	// 默认组 7 里：u1 绑 101，u2/u3 绑 102。
	bindRegion02(t, r, 101, 1)
	bindRegion02(t, r, 102, 2, 3)

	t.Run("默认组：绑过本组某台→只看那一台", func(t *testing.T) {
		// 101 上：u1 绑的就是它 → 可见；u2/u3 绑的是同组 102 → 不可见。
		assertIDs(t, "默认组 101（仅 u1 绑它）", eligibleIDs(t, r, Node{ID: 101}), []int64{1})
		// u3 的套餐勾了严格组且含本地节点 → 合并套餐，默认组口径与普通套餐一致：
		// 他绑的就是 102 → 照常注入。
		assertIDs(t, "默认组 102（u2/u3 绑它）", eligibleIDs(t, r, Node{ID: 102}), []int64{2, 3})
	})

	t.Run("裸机：全量（纯严格套餐用户除外）", func(t *testing.T) {
		// u3 的套餐 2 勾了严格组 8 且含本地 → 合并套餐，裸机照常注入；u1/u2 是普通套餐。
		assertIDs(t, "裸机 103", eligibleIDs(t, r, Node{ID: 103}), []int64{1, 2, 3})
	})

	t.Run("严格组：套餐勾了才注入", func(t *testing.T) {
		// 套餐 2 勾了严格组 8 → u3；u1/u2 的套餐 1 没勾 → 不注入。
		assertIDs(t, "严格组 104（套餐 2 勾了组 8）", eligibleIDs(t, r, Node{ID: 104}), []int64{3})
		mustExecR(r, "UPDATE plans SET plan_grants = NULL WHERE id = 2")
		assertIDs(t, "撤销勾选后严格组 104 不再注入", eligibleIDs(t, r, Node{ID: 104}), []int64{})
	})

	t.Run("禁用/流量禁用/无套餐用户永远不注入", func(t *testing.T) {
		// u4 无套餐、u5 禁用、u6 流量禁用 —— 即使绑在节点上也不出现。
		mustExecR(r, "UPDATE plans SET plan_grants = NULL WHERE id = 2")
		bindRegion02(t, r, 105, 4, 5, 6)
		assertIDs(t, "严格组 105（只绑了不合格用户）", eligibleIDs(t, r, Node{ID: 105}), []int64{})
	})
}
