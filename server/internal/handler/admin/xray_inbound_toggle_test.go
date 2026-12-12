package admin

// 入站「只改开关」窄路径的回归测试（fix/inbound-toggle-only-update）。
//
// 现场问题（2026-12-11）：列表页启停开关只提交 {enabled}，update 端点复用创建时的
// 全量校验（protocol / port 必填）→ 每次点都 500「The protocol field is required.」，
// 库里一个字没变，用户以为停用了实际还在跑。
//
// 这里钉住四件事：
//  1. {enabled:false} 能成功，且 enabled 真的落库；
//  2. 其余列（tag / protocol / port / settings / stream_settings）原样保留 ——
//     store 的 UPDATE 是整行覆盖，漏回填就会被写成零值；
//  3. 带任何协议字段的请求**不**走窄路径（不能被短路成只改开关）；
//  4. 重新启用要过端口冲突，关闭方向不查。

import (
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// ibToggleCreate 造一条 shadowsocks 入站并返回它的 id。
//
// 选 shadowsocks 是因为它的 settings 里有服务端 PSK：一旦窄路径漏回填，
// 密码会被写成零值，断言能立刻发现（比只看 tag 更严）。
func ibToggleCreate(t *testing.T, db *sql.DB, nodeID int64) int64 {
	t.Helper()
	res, err := db.Exec(
		"INSERT INTO xray_inbounds (node_id, tag, remark, protocol, port, listen, settings, stream_settings, sniffing, enabled, sort) "+
			"VALUES (?, 'ss-relay', '香港中转', 'shadowsocks', 2097, '0.0.0.0', ?, ?, ?, 1, 3)",
		nodeID,
		`{"method":"2022-blake3-aes-256-gcm","password":"KEEP-ME","network":"tcp,udp"}`,
		`{"network":"tcp","security":"none"}`,
		`{"enabled":true,"destOverride":["http","tls"]}`)
	if err != nil {
		t.Fatalf("造入站失败: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// TestInboundToggleOnlyDisables：只提交 {enabled:false} 必须成功并真的关掉。
func TestInboundToggleOnlyDisables(t *testing.T) {
	db := newIBPageDB(t, "toggle_off")
	engine := ibPageEngine(t, db)
	nodeID, _, _ := ibPageSetup(t, db)
	inboundID := ibToggleCreate(t, db, nodeID)

	code, resp := region31Call(t, engine, http.MethodPut,
		fmt.Sprintf("/admin-api/nodes/%d/xray-inbounds/%d", nodeID, inboundID),
		`{"enabled":false}`)
	if code != http.StatusOK || resp["code"] != float64(0) {
		t.Fatalf("只改开关应成功，实际 code=%d resp=%#v", code, resp)
	}
	data, _ := resp["data"].(map[string]any)
	inbound, _ := data["inbound"].(map[string]any)
	if inbound["enabled"] != false {
		t.Fatalf("响应里 enabled 应为 false，实际 %v", inbound["enabled"])
	}

	var enabled, sortVal, port int
	var tag, protocol, settings, stream string
	if err := db.QueryRow(
		"SELECT enabled, sort, tag, protocol, port, settings, stream_settings FROM xray_inbounds WHERE id = ?", inboundID).
		Scan(&enabled, &sortVal, &tag, &protocol, &port, &settings, &stream); err != nil {
		t.Fatalf("回读入站失败: %v", err)
	}
	if enabled != 0 {
		t.Fatalf("库里 enabled 应为 0，实际 %d", enabled)
	}
	// 其余列一个字都不能变（整行覆盖语义下最容易在这里出错）。
	if tag != "ss-relay" || protocol != "shadowsocks" || port != 2097 {
		t.Fatalf("窄路径把别的列写坏了: tag=%q protocol=%q port=%d", tag, protocol, port)
	}
	if settings == "" || settings == "null" {
		t.Fatalf("settings 被写成空值（漏回填），实际 %q", settings)
	}
	if !strings.Contains(stream, `"security"`) || !strings.Contains(stream, `"none"`) {
		t.Fatalf("stream_settings 被写坏，实际 %q", stream)
	}
	if sortVal != 3 {
		t.Fatalf("没带 sort 时应保持原值 3，实际 %d", sortVal)
	}
}

// TestInboundToggleOnlyKeepsSettings：settings 里的服务端密码必须原样保留。
func TestInboundToggleOnlyKeepsSettings(t *testing.T) {
	db := newIBPageDB(t, "toggle_psk")
	engine := ibPageEngine(t, db)
	nodeID, _, _ := ibPageSetup(t, db)
	inboundID := ibToggleCreate(t, db, nodeID)

	if _, resp := region31Call(t, engine, http.MethodPut,
		fmt.Sprintf("/admin-api/nodes/%d/xray-inbounds/%d", nodeID, inboundID),
		`{"enabled":false}`); resp["code"] != float64(0) {
		t.Fatalf("关入站失败: %#v", resp)
	}
	// 再打开：验证双向都能走窄路径。
	if _, resp := region31Call(t, engine, http.MethodPut,
		fmt.Sprintf("/admin-api/nodes/%d/xray-inbounds/%d", nodeID, inboundID),
		`{"enabled":true}`); resp["code"] != float64(0) {
		t.Fatalf("开入站失败: %#v", resp)
	}

	var settings string
	if err := db.QueryRow("SELECT settings FROM xray_inbounds WHERE id = ?", inboundID).Scan(&settings); err != nil {
		t.Fatalf("回读 settings 失败: %v", err)
	}
	if !strings.Contains(settings, "KEEP-ME") {
		t.Fatalf("服务端密码被写丢，settings = %q", settings)
	}
}

// TestInboundToggleOnlyAlsoCarriesSort：批量启停会连 sort 一起提交，也要走窄路径。
func TestInboundToggleOnlyAlsoCarriesSort(t *testing.T) {
	db := newIBPageDB(t, "toggle_sort")
	engine := ibPageEngine(t, db)
	nodeID, _, _ := ibPageSetup(t, db)
	inboundID := ibToggleCreate(t, db, nodeID)

	if _, resp := region31Call(t, engine, http.MethodPut,
		fmt.Sprintf("/admin-api/nodes/%d/xray-inbounds/%d", nodeID, inboundID),
		`{"enabled":false,"sort":9}`); resp["code"] != float64(0) {
		t.Fatalf("带 sort 的启停失败: %#v", resp)
	}
	var sortVal int
	if err := db.QueryRow("SELECT sort FROM xray_inbounds WHERE id = ?", inboundID).Scan(&sortVal); err != nil {
		t.Fatalf("回读 sort 失败: %v", err)
	}
	if sortVal != 9 {
		t.Fatalf("sort 应写成 9，实际 %d", sortVal)
	}
}

// TestInboundToggleOnlyGuard：带协议字段的请求不能被判成「只改开关」。
func TestInboundToggleOnlyGuard(t *testing.T) {
	cases := []struct {
		name  string
		input map[string]any
		want  bool
	}{
		{"只 enabled", map[string]any{"enabled": false}, true},
		{"enabled+sort", map[string]any{"enabled": true, "sort": float64(2)}, true},
		{"空负载", map[string]any{}, false},
		{"带 protocol", map[string]any{"enabled": false, "protocol": "vless"}, false},
		{"带 port", map[string]any{"enabled": false, "port": float64(443)}, false},
		{"带 remark", map[string]any{"enabled": false, "remark": "x"}, false},
		{"只有 sort", map[string]any{"sort": float64(1)}, true},
	}
	for _, tc := range cases {
		if got := inboundToggleOnly(tc.input); got != tc.want {
			t.Fatalf("%s: inboundToggleOnly = %v，期望 %v", tc.name, got, tc.want)
		}
	}
}

// TestInboundToggleOnlyEnablePortConflict：重新启用时端口被别的启用入站占着要拦下。
func TestInboundToggleOnlyEnablePortConflict(t *testing.T) {
	db := newIBPageDB(t, "toggle_conflict")
	engine := ibPageEngine(t, db)
	nodeID, _, _ := ibPageSetup(t, db)

	// 同节点两条同端口（2097/tcp）入站：一条启用、一条停用。
	if _, err := db.Exec(
		"INSERT INTO xray_inbounds (node_id, tag, protocol, port, listen, settings, stream_settings, sniffing, enabled) "+
			"VALUES (?, 'ss-live', 'shadowsocks', 2097, '0.0.0.0', '{\"network\":\"tcp,udp\"}', '{\"network\":\"tcp\",\"security\":\"none\"}', '{\"enabled\":true}', 1)",
		nodeID); err != nil {
		t.Fatalf("造启用入站失败: %v", err)
	}
	res, err := db.Exec(
		"INSERT INTO xray_inbounds (node_id, tag, protocol, port, listen, settings, stream_settings, sniffing, enabled) "+
			"VALUES (?, 'ss-idle', 'shadowsocks', 2097, '0.0.0.0', '{\"network\":\"tcp,udp\"}', '{\"network\":\"tcp\",\"security\":\"none\"}', '{\"enabled\":true}', 0)",
		nodeID)
	if err != nil {
		t.Fatalf("造停用入站失败: %v", err)
	}
	idleID, _ := res.LastInsertId()

	_, resp := region31Call(t, engine, http.MethodPut,
		fmt.Sprintf("/admin-api/nodes/%d/xray-inbounds/%d", nodeID, idleID),
		`{"enabled":true}`)
	if resp["code"] == float64(0) {
		t.Fatalf("端口被占用时不该放行，实际成功: %#v", resp)
	}
	msg, _ := resp["msg"].(string)
	if !strings.Contains(msg, "端口已被") {
		t.Fatalf("文案应是端口占用，实际 %q", msg)
	}
	// 拒绝之后库里 enabled 仍应为 0（不能「报错但已经写了一半」）。
	var enabled int
	if err := db.QueryRow("SELECT enabled FROM xray_inbounds WHERE id = ?", idleID).Scan(&enabled); err != nil {
		t.Fatalf("回读 enabled 失败: %v", err)
	}
	if enabled != 0 {
		t.Fatalf("拒绝后 enabled 应保持 0，实际 %d", enabled)
	}
}

// TestInboundToggleOnlyDisableSkipsPortConflict：关闭方向不查端口冲突。
// 同端口两条都启用（历史脏数据）时，把其中一条关掉必须成功 —— 否则用户永远关不掉。
func TestInboundToggleOnlyDisableSkipsPortConflict(t *testing.T) {
	db := newIBPageDB(t, "toggle_conflict_off")
	engine := ibPageEngine(t, db)
	nodeID, _, _ := ibPageSetup(t, db)

	ids := make([]int64, 0, 2)
	for _, tag := range []string{"ss-a", "ss-b"} {
		res, err := db.Exec(
			"INSERT INTO xray_inbounds (node_id, tag, protocol, port, listen, settings, stream_settings, sniffing, enabled) "+
				"VALUES (?, ?, 'shadowsocks', 2097, '0.0.0.0', '{\"network\":\"tcp,udp\"}', '{\"network\":\"tcp\",\"security\":\"none\"}', '{\"enabled\":true}', 1)",
			nodeID, tag)
		if err != nil {
			t.Fatalf("造入站失败: %v", err)
		}
		id, _ := res.LastInsertId()
		ids = append(ids, id)
	}

	_, resp := region31Call(t, engine, http.MethodPut,
		fmt.Sprintf("/admin-api/nodes/%d/xray-inbounds/%d", nodeID, ids[1]),
		`{"enabled":false}`)
	if resp["code"] != float64(0) {
		t.Fatalf("关闭方向不应查端口冲突，实际失败: %#v", resp)
	}
}
