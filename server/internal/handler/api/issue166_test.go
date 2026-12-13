package api

import (
	"context"
	"database/sql"
	"testing"
)

// issue #166：节点级可见、但入站全部归了用户没勾的严格组 → 不该出现在用户端列表。
//
// 场景：
//   - 节点 10 HK-B 归默认组 1，唯一入站 20 归严格组 2；
//   - 节点 11 HK-C 归默认组 1，入站 21 跟随节点（region_id = NULL）；
//   - 用户 200 普通套餐（plan_grants 为空）；用户 201 勾了严格组 2。
func TestOnlineNodesIssue166EmptyNodeHidden(t *testing.T) {
	db := newNodesBindingDB(t, "ch_issue166")
	seedIssue166(t, db)
	store := NewSQLStore(db)

	// 普通套餐：HK-B 上唯一入站归严格组 → 节点不该出现；HK-C（入站跟随）出现。
	nodes, err := store.OnlineNodesForProtocol(context.Background(), "vless", 200)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	assertNodeIDs(t, nodes, []uint64{11})

	// 勾了严格组 2 的用户：HK-B 通过「机器上挂着勾选严格组的入站」可见；HK-C 是默认组，隔离套餐不发。
	nodes2, err := store.OnlineNodesForProtocol(context.Background(), "vless", 201)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	assertNodeIDs(t, nodes2, []uint64{10})
}

func seedIssue166(t *testing.T, db *sql.DB) {
	t.Helper()
	stmts := []string{
		`INSERT INTO regions (id, name, strict) VALUES (1, '香港', 0), (2, '美国静态', 1)`,
		`INSERT INTO nodes (id, name, host, enabled, driver_type, status, region_id, dispatch_mode) VALUES
			(10, 'HK-B', 'hb.example.com', 1, 'xray', 'online', 1, 'inherit'),
			(11, 'HK-C', 'hc.example.com', 1, 'xray', 'online', 1, 'inherit')`,
		`INSERT INTO xray_inbounds (id, node_id, tag, protocol, port, enabled, region_id) VALUES
			(20, 10, 'us-static', 'vless', 443, 1, 2),
			(21, 11, 'hk-vless', 'vless', 443, 1, NULL)`,
		`INSERT INTO users (id, plan_id) VALUES (200, 1), (201, 2)`,
		// 均衡组默认不下发：普通用户 200 需绑定到 10/11 才看得到默认组节点（模拟建号已分配）。
		`INSERT INTO user_nodes (user_id, node_id) VALUES (200, 10), (200, 11)`,
		`INSERT INTO plans (id, name, include_local, plan_grants) VALUES
			(1, 'HK Standard', 1, NULL),
			(2, '美国静态', 1, '{"regions":[2],"nodes":[],"inbounds":[]}')`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("插数据失败: %v（SQL: %s）", err, s)
		}
	}
}

// TestOnlineNodesIssue166StrictNodeWithOtherStrictInbounds 是 #166 真正的空节点场景：
// 服务器归严格组 A（用户勾了 → 节点级可见），但它上面的入站全归严格组 B（用户没勾）
// → 逐条算下来一条可见的都没有 → 列表会出现一个没有链接的空节点。
func TestOnlineNodesIssue166StrictNodeWithOtherStrictInbounds(t *testing.T) {
	db := newNodesBindingDB(t, "ch_issue166b")
	seedIssue166b(t, db)
	store := NewSQLStore(db)

	// 用户 300 勾了严格组 2、没勾 3：节点 30 归 2（可见），入站 40 归 3（不可见）→ 剔除。
	nodes, err := store.OnlineNodesForProtocol(context.Background(), "vless", 300)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	assertNodeIDs(t, nodes, []uint64{})

	// 用户 301 勾了严格组 3：节点 30 通过「机器上挂着勾选严格组的入站」可见，入站 40 也可见。
	nodes2, err := store.OnlineNodesForProtocol(context.Background(), "vless", 301)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	assertNodeIDs(t, nodes2, []uint64{30})
}

func seedIssue166b(t *testing.T, db *sql.DB) {
	t.Helper()
	stmts := []string{
		`INSERT INTO regions (id, name, strict) VALUES (2, '美国静态', 1), (3, '美国精品', 1)`,
		`INSERT INTO nodes (id, name, host, enabled, driver_type, status, region_id, dispatch_mode) VALUES
			(30, 'US-EDGE', 'us.example.com', 1, 'xray', 'online', 2, 'inherit')`,
		`INSERT INTO xray_inbounds (id, node_id, tag, protocol, port, enabled, region_id) VALUES
			(40, 30, 'us-premium', 'vless', 443, 1, 3)`,
		`INSERT INTO users (id, plan_id) VALUES (300, 3), (301, 4)`,
		`INSERT INTO plans (id, name, include_local, plan_grants) VALUES
			(3, '美国静态', 1, '{"regions":[2],"nodes":[],"inbounds":[]}'),
			(4, '美国精品', 1, '{"regions":[3],"nodes":[],"inbounds":[]}')`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("插数据失败: %v（SQL: %s）", err, s)
		}
	}
}
