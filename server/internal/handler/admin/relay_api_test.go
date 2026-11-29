package admin

// 中转域接口集成测试（真连 MySQL，独立库 ch_relay01_*，自建自删）。
//
// 为什么必须连真库：这一域的核心全是 SQL 语义 ——
//   - 列表的「规则数 / 入口节点」是两次聚合 + Go 侧归组（JOIN 写错就漏行或重复）；
//   - 入口端口是「整体替换」（先删后插，事务失败要回滚）；
//   - 删线路要连带删规则和端口（漏删会留下孤儿行，真库才看得出来）。
//
// 变异测试锚点：
//   - 把 RelayForwardSetPorts 的 DELETE 去掉 → TestRelay02SetPortsReplaces 会红（端口变多）；
//   - 把 RelayTunnelDelete 的级联删去掉 → TestRelay04TunnelDeleteCascades 会红；
//   - 把 validateRelayForward 的端口去重去掉 → TestRelay05DuplicatePortRejected 会红。

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/go-sql-driver/mysql"
)

func relay01DSN() string {
	if dsn := os.Getenv("RELAY01_MYSQL_DSN"); dsn != "" {
		return dsn
	}
	// parseTime=true 必须带：中转三张表有 created_at / updated_at（time.Time），
	// 生产 DSN 是 parseTime=true&loc=UTC（见 internal/config），测试要与生产一致。
	return "root:@tcp(127.0.0.1:3306)/?timeout=3s&parseTime=true&loc=UTC&clientFoundRows=true"
}

func relay01WithSchema(dsn, schema string) string {
	slash := strings.LastIndex(dsn, "/")
	if slash < 0 {
		return dsn
	}
	head := dsn[:slash+1]
	tail := ""
	if q := strings.Index(dsn[slash:], "?"); q >= 0 {
		tail = dsn[slash+q:]
	}
	return head + schema + tail
}

// relay01DDL 只建中转三张表 + 节点表（列表要回显入口节点名）。

// relay01TunnelDTO / relay01ForwardDTO 是测试侧的解析结构。
//
// 为什么不直接复用 RelayTunnel：模型里 CreatedAt 是 time.Time，而接口按 PHP
// 口径输出 "2006-01-02 15:04:05"（不是 RFC3339），直接 Unmarshal 到 time.Time
// 会在 created_at 处中断，**后续字段（ports 等）全部丢空** —— 断言就会误报
// 「端口丢失」。测试只解析它真正断言的字段，时间不解析。
type relay01TunnelDTO struct {
	ID           uint64   `json:"id"`
	Name         string   `json:"name"`
	Protocol     string   `json:"protocol"`
	TrafficRatio float64  `json:"traffic_ratio"`
	ForwardCount int      `json:"forward_count"`
	EntryNodes   []uint64 `json:"entry_nodes"`
	EntryNames   []string `json:"entry_names"`
}

type relay01ForwardDTO struct {
	ID       uint64 `json:"id"`
	TunnelID uint64 `json:"tunnel_id"`
	Name     string `json:"name"`
	Ports    []struct {
		ID        uint64 `json:"id"`
		ForwardID uint64 `json:"forward_id"`
		NodeID    uint64 `json:"node_id"`
		Port      int    `json:"port"`
		InIP      string `json:"in_ip"`
	} `json:"ports"`
}

var relay01DDL = []string{
	`CREATE TABLE relay_tunnels (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		name varchar(100) COLLATE utf8mb4_unicode_ci NOT NULL,
		protocol varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'tls',
		engine varchar(20) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
		ip_preference varchar(8) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
		probe_target_host varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
		probe_target_port int NOT NULL DEFAULT 0,
		traffic_ratio decimal(6,2) NOT NULL DEFAULT 1.00,
		in_flow bigint NOT NULL DEFAULT 0,
		out_flow bigint NOT NULL DEFAULT 0,
		status tinyint NOT NULL DEFAULT 1,
		sort int NOT NULL DEFAULT 0,
		created_at timestamp NULL DEFAULT NULL,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id),
		KEY relay_tunnels_status (status)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE relay_forwards (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		tunnel_id bigint unsigned NOT NULL,
		name varchar(100) COLLATE utf8mb4_unicode_ci NOT NULL,
		remote_addr varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
		strategy varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'fifo',
		in_flow bigint NOT NULL DEFAULT 0,
		out_flow bigint NOT NULL DEFAULT 0,
		speed_id bigint unsigned DEFAULT NULL,
		ip_speed_id bigint unsigned DEFAULT NULL,
		max_conn int NOT NULL DEFAULT 0,
		ip_max_conn int NOT NULL DEFAULT 0,
		proxy_protocol tinyint NOT NULL DEFAULT 0,
		proxy_protocol_receive tinyint NOT NULL DEFAULT 0,
		proxy_protocol_send tinyint NOT NULL DEFAULT 0,
		status tinyint NOT NULL DEFAULT 1,
		created_at timestamp NULL DEFAULT NULL,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id),
		KEY relay_forwards_tunnel (tunnel_id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE relay_forward_ports (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		forward_id bigint unsigned NOT NULL,
		node_id bigint unsigned NOT NULL,
		port int NOT NULL,
		in_ip varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
		PRIMARY KEY (id),
		KEY relay_forward_ports_forward (forward_id),
		KEY relay_forward_ports_node (node_id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	`CREATE TABLE nodes (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		name varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
		host varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
		status varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'offline',
		created_at timestamp NULL DEFAULT NULL,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
}

func newRelay01DB(t *testing.T, schema string) *sql.DB {
	t.Helper()

	admin, err := sql.Open("mysql", relay01DSN())
	if err != nil {
		t.Skipf("打不开 MySQL（%v），跳过中转接口集成测试", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("连不上 MySQL（%v），跳过中转接口集成测试", err)
	}
	t.Cleanup(func() { admin.Close() })

	if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + schema + "`"); err != nil {
		t.Fatalf("清理旧测试库失败: %v", err)
	}
	if _, err := admin.Exec("CREATE DATABASE `" + schema + "` DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci"); err != nil {
		t.Fatalf("建测试库失败: %v", err)
	}
	t.Cleanup(func() {
		admin2, err := sql.Open("mysql", relay01DSN())
		if err != nil {
			return
		}
		defer admin2.Close()
		admin2.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
	})

	db, err := sql.Open("mysql", relay01WithSchema(relay01DSN(), schema))
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	db.SetMaxOpenConns(4)
	t.Cleanup(func() { db.Close() })

	for _, ddl := range relay01DDL {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("建表失败: %v\nSQL: %s", err, ddl)
		}
	}
	return db
}

func newRelay01Router(t *testing.T, db *sql.DB) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	NewRelayDomain(RelayDeps{Store: NewRelaySQLStore(db)}).Register(engine.Group("/admin-api"))
	return engine
}

type relay01Response struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

func relay01Do(t *testing.T, e *gin.Engine, method, path, body string) (int, relay01Response) {
	t.Helper()
	var rdr *strings.Reader
	if body == "" {
		rdr = strings.NewReader("")
	} else {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)

	var resp relay01Response
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s %s 响应不是 JSON: %v\nbody=%s", method, path, err, w.Body.String())
		}
	}
	return w.Code, resp
}

// TestRelay00EmptyListKeepsLegacy 空表时必须返回空数组（老用户升级后列表不能报错）。
func TestRelay00EmptyListKeepsLegacy(t *testing.T) {
	db := newRelay01DB(t, fmt.Sprintf("ch_relay00_%d", time.Now().UnixNano()%100000))
	e := newRelay01Router(t, db)

	status, resp := relay01Do(t, e, http.MethodGet, "/admin-api/relay/tunnels", "")
	if status != http.StatusOK || resp.Code != 0 {
		t.Fatalf("空列表应 200/code=0，得到 %d/%d (%s)", status, resp.Code, resp.Msg)
	}
	var list []relay01TunnelDTO
	if err := json.Unmarshal(resp.Data, &list); err != nil {
		t.Fatalf("data 不是数组: %v (%s)", err, string(resp.Data))
	}
	if len(list) != 0 {
		t.Fatalf("空库应返回空数组，得到 %d 条", len(list))
	}

	status, resp = relay01Do(t, e, http.MethodGet, "/admin-api/relay/forwards", "")
	if status != http.StatusOK || resp.Code != 0 {
		t.Fatalf("空转发列表应 200/code=0，得到 %d/%d", status, resp.Code)
	}
	var fw []relay01ForwardDTO
	if err := json.Unmarshal(resp.Data, &fw); err != nil {
		t.Fatalf("data 不是数组: %v", err)
	}
	if len(fw) != 0 {
		t.Fatalf("空库应返回空数组，得到 %d 条", len(fw))
	}
}

// TestRelay01TunnelCRUD 线路增改查删 + 名称去重。
func TestRelay01TunnelCRUD(t *testing.T) {
	db := newRelay01DB(t, fmt.Sprintf("ch_relay01_%d", time.Now().UnixNano()%100000))
	e := newRelay01Router(t, db)

	status, resp := relay01Do(t, e, http.MethodPost, "/admin-api/relay/tunnels",
		`{"name":"香港中转","protocol":"tls","traffic_ratio":1.5}`)
	if status != http.StatusOK || resp.Code != 0 {
		t.Fatalf("建线路失败: %d/%d %s", status, resp.Code, resp.Msg)
	}
	var created relay01TunnelDTO
	json.Unmarshal(resp.Data, &created)
	if created.ID == 0 || created.Name != "香港中转" || created.Protocol != "tls" {
		t.Fatalf("返回的线路不对: %+v", created)
	}
	if created.TrafficRatio != 1.5 {
		t.Fatalf("流量倍率应为 1.5，得到 %v", created.TrafficRatio)
	}

	// 重名必须拒绝
	status, resp = relay01Do(t, e, http.MethodPost, "/admin-api/relay/tunnels",
		`{"name":"香港中转"}`)
	if resp.Code == 0 {
		t.Fatalf("重名应当被拒绝，却成功了")
	}

	// 非法协议
	status, resp = relay01Do(t, e, http.MethodPost, "/admin-api/relay/tunnels",
		`{"name":"坏协议","protocol":"quic"}`)
	if resp.Code == 0 {
		t.Fatalf("非法协议应当被拒绝")
	}

	// 改名
	status, resp = relay01Do(t, e, http.MethodPut,
		fmt.Sprintf("/admin-api/relay/tunnels/%d", created.ID), `{"name":"香港中转A"}`)
	if status != http.StatusOK || resp.Code != 0 {
		t.Fatalf("改名失败: %d/%d %s", status, resp.Code, resp.Msg)
	}

	// 列表能查到
	_, resp = relay01Do(t, e, http.MethodGet, "/admin-api/relay/tunnels", "")
	var list []relay01TunnelDTO
	json.Unmarshal(resp.Data, &list)
	if len(list) != 1 || list[0].Name != "香港中转A" {
		t.Fatalf("列表不对: %+v", list)
	}

	// 删除
	status, resp = relay01Do(t, e, http.MethodDelete,
		fmt.Sprintf("/admin-api/relay/tunnels/%d", created.ID), "")
	if status != http.StatusOK || resp.Code != 0 {
		t.Fatalf("删除失败: %d/%d", status, resp.Code)
	}
	status, resp = relay01Do(t, e, http.MethodGet,
		fmt.Sprintf("/admin-api/relay/tunnels/%d", created.ID), "")
	if status != http.StatusNotFound {
		t.Fatalf("删除后应 404，得到 %d", status)
	}
}

// TestRelay02SetPortsReplaces 入口端口整体替换（先删后插）。
func TestRelay02SetPortsReplaces(t *testing.T) {
	db := newRelay01DB(t, fmt.Sprintf("ch_relay02_%d", time.Now().UnixNano()%100000))
	e := newRelay01Router(t, db)

	// 两个节点
	db.Exec(`INSERT INTO nodes (id, name, host) VALUES (1,'入口A','1.1.1.1'),(2,'入口B','2.2.2.2')`)

	_, resp := relay01Do(t, e, http.MethodPost, "/admin-api/relay/tunnels", `{"name":"线路1"}`)
	var tun relay01TunnelDTO
	json.Unmarshal(resp.Data, &tun)

	// 建规则带 2 个入口端口
	body := fmt.Sprintf(`{"tunnel_id":%d,"name":"规则1","remote_addr":"example.com:8443",
		"ports":[{"node_id":1,"port":10001},{"node_id":2,"port":10002}]}`, tun.ID)
	status, resp := relay01Do(t, e, http.MethodPost, "/admin-api/relay/forwards", body)
	if status != http.StatusOK || resp.Code != 0 {
		t.Fatalf("建规则失败: %d/%d %s", status, resp.Code, resp.Msg)
	}
	var fw relay01ForwardDTO
	json.Unmarshal(resp.Data, &fw)
	var nPort int
	if err := db.QueryRow(`SELECT COUNT(*) FROM relay_forward_ports WHERE forward_id = ?`, fw.ID).Scan(&nPort); err != nil {
		t.Fatalf("查库失败: %v", err)
	}
	t.Logf("库里 relay_forward_ports 行数=%d", nPort)

	// 详情应带 2 个端口
	_, resp = relay01Do(t, e, http.MethodGet,
		fmt.Sprintf("/admin-api/relay/forwards/%d", fw.ID), "")
	var view relay01ForwardDTO
	json.Unmarshal(resp.Data, &view)
	if len(view.Ports) != 2 {
		t.Fatalf("应有 2 个入口端口，得到 %d: %+v", len(view.Ports), view.Ports)
	}

	// 整体替换成 1 个（换节点和端口）
	upd := fmt.Sprintf(`{"ports":[{"node_id":2,"port":20002}]}`)
	status, resp = relay01Do(t, e, http.MethodPut,
		fmt.Sprintf("/admin-api/relay/forwards/%d", fw.ID), upd)
	if status != http.StatusOK || resp.Code != 0 {
		t.Fatalf("替换端口失败: %d/%d %s", status, resp.Code, resp.Msg)
	}
	_, resp = relay01Do(t, e, http.MethodGet,
		fmt.Sprintf("/admin-api/relay/forwards/%d", fw.ID), "")
	json.Unmarshal(resp.Data, &view)
	if len(view.Ports) != 1 || view.Ports[0].Port != 20002 || view.Ports[0].NodeID != 2 {
		t.Fatalf("替换后应为 1 个端口(node2:20002)，得到 %+v", view.Ports)
	}

	// 线路列表的入口节点应按规则聚合
	_, resp = relay01Do(t, e, http.MethodGet, "/admin-api/relay/tunnels", "")
	var tunnels []relay01TunnelDTO
	json.Unmarshal(resp.Data, &tunnels)
	if len(tunnels) != 1 || tunnels[0].ForwardCount != 1 {
		t.Fatalf("线路应带 1 条规则，得到 %+v", tunnels)
	}
	if len(tunnels[0].EntryNodes) != 1 || tunnels[0].EntryNodes[0] != 2 {
		t.Fatalf("入口节点应为 [2]，得到 %+v", tunnels[0].EntryNodes)
	}
	if len(tunnels[0].EntryNames) != 1 || tunnels[0].EntryNames[0] != "入口B" {
		t.Fatalf("入口节点名应为 [入口B]，得到 %+v", tunnels[0].EntryNames)
	}
}

// TestRelay03ForwardValidation 落地地址 / 端口 / 线路存在性校验。
func TestRelay03ForwardValidation(t *testing.T) {
	db := newRelay01DB(t, fmt.Sprintf("ch_relay03_%d", time.Now().UnixNano()%100000))
	e := newRelay01Router(t, db)

	_, resp := relay01Do(t, e, http.MethodPost, "/admin-api/relay/tunnels", `{"name":"线路X"}`)
	var tun relay01TunnelDTO
	json.Unmarshal(resp.Data, &tun)

	cases := []struct {
		name string
		body string
	}{
		{"缺落地地址", fmt.Sprintf(`{"tunnel_id":%d,"name":"r"}`, tun.ID)},
		{"落地地址无端口", fmt.Sprintf(`{"tunnel_id":%d,"name":"r","remote_addr":"example.com"}`, tun.ID)},
		{"落地端口越界", fmt.Sprintf(`{"tunnel_id":%d,"name":"r","remote_addr":"example.com:70000"}`, tun.ID)},
		{"非法策略", fmt.Sprintf(`{"tunnel_id":%d,"name":"r","remote_addr":"a:1","strategy":"random"}`, tun.ID)},
		{"线路不存在", `{"tunnel_id":9999,"name":"r","remote_addr":"a:1"}`},
		{"端口越界", fmt.Sprintf(`{"tunnel_id":%d,"name":"r","remote_addr":"a:1","ports":[{"node_id":1,"port":0}]}`, tun.ID)},
	}
	for _, tc := range cases {
		_, resp := relay01Do(t, e, http.MethodPost, "/admin-api/relay/forwards", tc.body)
		if resp.Code == 0 {
			t.Fatalf("%s 应当被拒绝，却成功了", tc.name)
		}
	}
}

// TestRelay05DuplicatePortRejected 同一节点上的端口不能重复。
func TestRelay05DuplicatePortRejected(t *testing.T) {
	db := newRelay01DB(t, fmt.Sprintf("ch_relay05_%d", time.Now().UnixNano()%100000))
	e := newRelay01Router(t, db)

	_, resp := relay01Do(t, e, http.MethodPost, "/admin-api/relay/tunnels", `{"name":"线路Y"}`)
	var tun relay01TunnelDTO
	json.Unmarshal(resp.Data, &tun)

	body := fmt.Sprintf(`{"tunnel_id":%d,"name":"r","remote_addr":"a:1",
		"ports":[{"node_id":1,"port":10001},{"node_id":1,"port":10001}]}`, tun.ID)
	_, resp = relay01Do(t, e, http.MethodPost, "/admin-api/relay/forwards", body)
	if resp.Code == 0 {
		t.Fatalf("同一节点重复端口应当被拒绝")
	}
}

// TestRelay04TunnelDeleteCascades 删线路要连带删规则和入口端口。
func TestRelay04TunnelDeleteCascades(t *testing.T) {
	db := newRelay01DB(t, fmt.Sprintf("ch_relay04_%d", time.Now().UnixNano()%100000))
	e := newRelay01Router(t, db)

	_, resp := relay01Do(t, e, http.MethodPost, "/admin-api/relay/tunnels", `{"name":"线路Z"}`)
	var tun relay01TunnelDTO
	json.Unmarshal(resp.Data, &tun)

	body := fmt.Sprintf(`{"tunnel_id":%d,"name":"r","remote_addr":"a:1","ports":[{"node_id":3,"port":10003}]}`, tun.ID)
	_, resp = relay01Do(t, e, http.MethodPost, "/admin-api/relay/forwards", body)
	var fw relay01ForwardDTO
	json.Unmarshal(resp.Data, &fw)

	status, resp := relay01Do(t, e, http.MethodDelete,
		fmt.Sprintf("/admin-api/relay/tunnels/%d", tun.ID), "")
	if status != http.StatusOK || resp.Code != 0 {
		t.Fatalf("删线路失败: %d/%d", status, resp.Code)
	}

	var nForward, nPort int
	db.QueryRow(`SELECT COUNT(*) FROM relay_forwards WHERE tunnel_id = ?`, tun.ID).Scan(&nForward)
	db.QueryRow(`SELECT COUNT(*) FROM relay_forward_ports WHERE forward_id = ?`, fw.ID).Scan(&nPort)
	if nForward != 0 {
		t.Fatalf("删线路后规则应清零，还剩 %d 条", nForward)
	}
	if nPort != 0 {
		t.Fatalf("删线路后入口端口应清零，还剩 %d 条（级联删漏了）", nPort)
	}
}
