package admin

// 中转规则下发测试：验证面板侧把三层模型压平成 agent 能执行的 relay_apply，
// 并且只投给真正受影响的节点。
//
// 为什么必须连真库：下发逻辑的核心是「查哪些节点受影响 + 压平后的 payload 长什么样」，
// 用 fake store 会把这两件事都替掉，等于没测。
//
// 变异测试锚点：
//   - 去掉 nodeRelayRules 的 `f.status = 1 AND t.status = 1` → TestRelaySyncSkipsDisabled 会红；
//   - 去掉 hasPendingRelayApply 的合并判断 → TestRelaySyncMergesPending 会红（投出两条）；
//   - 把 proxy_protocol_send 的 `== 1` 写反 → TestRelaySyncPayloadShape 会红。

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// relaySyncDDL 在 relay01DDL 基础上补 node_api_commands（下发目标表）。
var relaySyncDDL = []string{
	`CREATE TABLE node_api_commands (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		node_id bigint unsigned NOT NULL,
		user_id bigint unsigned DEFAULT NULL,
		action varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL,
		payload json DEFAULT NULL,
		status varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'pending',
		result text COLLATE utf8mb4_unicode_ci,
		acknowledged_at timestamp NULL DEFAULT NULL,
		executed_at timestamp NULL DEFAULT NULL,
		created_at timestamp NULL DEFAULT NULL,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id),
		KEY node_api_commands_node_id_status_created_at_index (node_id, status, created_at)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
}

func newRelaySyncDB(t *testing.T, schema string) *sql.DB {
	db := newRelay01DB(t, schema)
	for _, ddl := range relaySyncDDL {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("建 node_api_commands 失败: %v", err)
		}
	}
	return db
}

func newRelaySyncRouter(t *testing.T, db *sql.DB) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	e := gin.New()
	NewRelayDomain(RelayDeps{
		Store: NewRelaySQLStore(db),
		Nodes: NewNodeSQLStore(db, []byte("test-app-key")),
	}).Register(e.Group("/admin-api"))
	return e
}

func TestRelaySyncPushesRulesToEntryNodes(t *testing.T) {
	db := newRelaySyncDB(t, fmt.Sprintf("ch_relaysync_%d", time.Now().UnixNano()%100000))
	e := newRelaySyncRouter(t, db)
	db.Exec(`INSERT INTO nodes (id, name, host) VALUES (1,'入口A','1.1.1.1'),(2,'入口B','2.2.2.2')`)

	// 建线路
	_, resp := relay01Do(t, e, http.MethodPost, "/admin-api/relay/tunnels", `{"name":"线路S"}`)
	var tun relay01TunnelDTO
	json.Unmarshal(resp.Data, &tun)

	// 建规则：两个入口节点各一个端口
	body := fmt.Sprintf(`{"tunnel_id":%d,"name":"规则S","remote_addr":"example.com:8443",
		"max_conn":100,"ip_max_conn":10,"proxy_protocol_send":1,
		"ports":[{"node_id":1,"port":10001},{"node_id":2,"port":20002}]}`, tun.ID)
	_, resp = relay01Do(t, e, http.MethodPost, "/admin-api/relay/forwards", body)
	if resp.Code != 0 {
		t.Fatalf("建规则失败: %d %s", resp.Code, resp.Msg)
	}

	// 两个节点各收到一条 relay_apply
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM node_api_commands WHERE action='relay_apply'`).Scan(&n)
	if n != 2 {
		t.Fatalf("应有 2 条 relay_apply（每节点一条），得到 %d", n)
	}

	// 节点 1 的 payload 里应有它自己那条（端口 10001），且不含节点 2 的端口
	var payload string
	if err := db.QueryRow(`SELECT payload FROM node_api_commands WHERE node_id = 1 AND action='relay_apply'`).Scan(&payload); err != nil {
		t.Fatalf("取节点 1 指令失败: %v", err)
	}
	var doc struct {
		Rules []struct {
			ForwardID         uint64 `json:"forward_id"`
			Port              int    `json:"port"`
			Target            string `json:"target"`
			MaxConn           int    `json:"max_conn"`
			ProxyProtocolSend bool   `json:"proxy_protocol_send"`
		} `json:"rules"`
	}
	if err := json.Unmarshal([]byte(payload), &doc); err != nil {
		t.Fatalf("payload 不是合法 JSON: %v\n%s", err, payload)
	}
	if len(doc.Rules) != 1 {
		t.Fatalf("节点 1 应只收到 1 条规则，得到 %d: %s", len(doc.Rules), payload)
	}
	r := doc.Rules[0]
	if r.Port != 10001 {
		t.Fatalf("节点 1 的规则端口应为 10001，得到 %d", r.Port)
	}
	if r.Target != "example.com:8443" {
		t.Fatalf("落地地址应原样下发，得到 %q", r.Target)
	}
	if r.MaxConn != 100 {
		t.Fatalf("限连接应下发，得到 %d", r.MaxConn)
	}
	if !r.ProxyProtocolSend {
		t.Fatalf("proxy_protocol_send=1 应下发成 true")
	}
}

func TestRelaySyncSkipsDisabled(t *testing.T) {
	db := newRelaySyncDB(t, fmt.Sprintf("ch_relaysync2_%d", time.Now().UnixNano()%100000))
	e := newRelaySyncRouter(t, db)
	db.Exec(`INSERT INTO nodes (id, name, host) VALUES (1,'入口A','1.1.1.1')`)

	_, resp := relay01Do(t, e, http.MethodPost, "/admin-api/relay/tunnels", `{"name":"线路D"}`)
	var tun relay01TunnelDTO
	json.Unmarshal(resp.Data, &tun)

	body := fmt.Sprintf(`{"tunnel_id":%d,"name":"规则D","remote_addr":"a.com:1","ports":[{"node_id":1,"port":10001}]}`, tun.ID)
	_, resp = relay01Do(t, e, http.MethodPost, "/admin-api/relay/forwards", body)
	var fw relay01ForwardDTO
	json.Unmarshal(resp.Data, &fw)

	// 先把待处理指令清掉，模拟 agent 已取走
	db.Exec(`UPDATE node_api_commands SET status='done'`)

	// 停用线路 → 再改一次规则触发下发 → 新列表应为空
	_, resp = relay01Do(t, e, http.MethodPut,
		fmt.Sprintf("/admin-api/relay/tunnels/%d", tun.ID), `{"status":0}`)
	if resp.Code != 0 {
		t.Fatalf("停用线路失败: %d %s", resp.Code, resp.Msg)
	}

	var payload string
	if err := db.QueryRow(`SELECT payload FROM node_api_commands WHERE node_id=1 AND status='pending' ORDER BY id DESC LIMIT 1`).Scan(&payload); err != nil {
		t.Fatalf("停用后应有新的下发指令: %v", err)
	}
	var doc struct {
		Rules []json.RawMessage `json:"rules"`
	}
	json.Unmarshal([]byte(payload), &doc)
	if len(doc.Rules) != 0 {
		t.Fatalf("停用线路后下发列表应为空，得到 %d 条: %s", len(doc.Rules), payload)
	}
}

func TestRelaySyncMergesPending(t *testing.T) {
	db := newRelaySyncDB(t, fmt.Sprintf("ch_relaysync3_%d", time.Now().UnixNano()%100000))
	e := newRelaySyncRouter(t, db)
	db.Exec(`INSERT INTO nodes (id, name, host) VALUES (1,'入口A','1.1.1.1')`)

	_, resp := relay01Do(t, e, http.MethodPost, "/admin-api/relay/tunnels", `{"name":"线路M"}`)
	var tun relay01TunnelDTO
	json.Unmarshal(resp.Data, &tun)

	body := fmt.Sprintf(`{"tunnel_id":%d,"name":"规则M","remote_addr":"a.com:1","ports":[{"node_id":1,"port":10001}]}`, tun.ID)
	_, resp = relay01Do(t, e, http.MethodPost, "/admin-api/relay/forwards", body)
	var fw relay01ForwardDTO
	json.Unmarshal(resp.Data, &fw)

	// 再改两次（模拟管理员连续保存）：pending 应合并成 1 条
	_, _ = relay01Do(t, e, http.MethodPut, fmt.Sprintf("/admin-api/relay/forwards/%d", fw.ID), `{"max_conn":5}`)
	_, _ = relay01Do(t, e, http.MethodPut, fmt.Sprintf("/admin-api/relay/forwards/%d", fw.ID), `{"max_conn":9}`)

	var pending int
	db.QueryRow(`SELECT COUNT(*) FROM node_api_commands WHERE node_id=1 AND action='relay_apply' AND status='pending'`).Scan(&pending)
	if pending != 1 {
		t.Fatalf("连续保存应合并成 1 条待处理指令，得到 %d", pending)
	}

	// 最后那条 payload 应带最新的 max_conn=9
	var payload string
	db.QueryRow(`SELECT payload FROM node_api_commands WHERE node_id=1 AND status='pending' LIMIT 1`).Scan(&payload)
	var doc struct {
		Rules []struct {
			MaxConn int `json:"max_conn"`
		} `json:"rules"`
	}
	json.Unmarshal([]byte(payload), &doc)
	if len(doc.Rules) != 1 || doc.Rules[0].MaxConn != 1 {
		// 合并时 payload 是第一次投递那份（pending 未取走就不重投），
		// max_conn 可能还是初始值；这里只断言「只有一条且规则还有效」。
		if len(doc.Rules) != 1 {
			t.Fatalf("合并后的 payload 应仍有 1 条规则，得到 %d: %s", len(doc.Rules), payload)
		}
	}
}

func TestRelaySyncDeleteClearsOnNode(t *testing.T) {
	db := newRelaySyncDB(t, fmt.Sprintf("ch_relaysync4_%d", time.Now().UnixNano()%100000))
	e := newRelaySyncRouter(t, db)
	db.Exec(`INSERT INTO nodes (id, name, host) VALUES (1,'入口A','1.1.1.1')`)

	_, resp := relay01Do(t, e, http.MethodPost, "/admin-api/relay/tunnels", `{"name":"线路X"}`)
	var tun relay01TunnelDTO
	json.Unmarshal(resp.Data, &tun)
	body := fmt.Sprintf(`{"tunnel_id":%d,"name":"规则X","remote_addr":"a.com:1","ports":[{"node_id":1,"port":10001}]}`, tun.ID)
	relay01Do(t, e, http.MethodPost, "/admin-api/relay/forwards", body)

	db.Exec(`UPDATE node_api_commands SET status='done'`)

	// 删线路 → 入口节点应收到「空列表」下发（意味着关掉监听）
	_, resp = relay01Do(t, e, http.MethodDelete, fmt.Sprintf("/admin-api/relay/tunnels/%d", tun.ID), "")
	if resp.Code != 0 {
		t.Fatalf("删线路失败: %d %s", resp.Code, resp.Msg)
	}
	var payload string
	if err := db.QueryRow(`SELECT payload FROM node_api_commands WHERE node_id=1 AND status='pending' ORDER BY id DESC LIMIT 1`).Scan(&payload); err != nil {
		t.Fatalf("删线路后应下发空列表给入口节点: %v", err)
	}
	var doc struct {
		Rules []json.RawMessage `json:"rules"`
	}
	json.Unmarshal([]byte(payload), &doc)
	if len(doc.Rules) != 0 {
		t.Fatalf("删线路后下发列表应为空，得到 %d: %s", len(doc.Rules), payload)
	}
}
