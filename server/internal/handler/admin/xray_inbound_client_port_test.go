package admin

// 入站「对外端口」client_port（入口网关 / CDN 前置端口）的落库往返测试。
//
// 打桩证明不了三件事，所以这里真连 MySQL：
//  1. ensureSchema 加的列真的能写能读（列名 / 类型 / NULL 语义）；
//  2. 新建时不带 client_port → 库里是 NULL，不是 0；
//  3. 编辑时「清空」能真的写成 NULL（否则旧值残留，订阅会一直下发旧入口端口）。
//
// 同时锁住 present 的回显：null 必须是 JSON null（前端按「空」判断），不是 0。

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestClientPortRoundTrip 落库 → 读回 → 回显的完整链路。
func TestClientPortRoundTrip(t *testing.T) {
	db := newIBPageDB(t, "cport")
	store := NewNodeSQLStore(db, nil)
	ctx := context.Background()

	// 造一台 xray 节点（入站挂在它下面）。
	res, err := db.Exec("INSERT INTO nodes (name, host, driver_type, status) VALUES ('gw-1', 'gw.example.com', 'xray', 'online')")
	if err != nil {
		t.Fatalf("造节点失败: %v", err)
	}
	nodeID, _ := res.LastInsertId()

	port := int64(30001)
	created, err := store.CreateXrayInbound(ctx, XrayInboundInput{
		NodeID:         uint64(nodeID),
		Tag:            "vless-gw",
		Protocol:       "vless",
		Port:           443,
		Listen:         "0.0.0.0",
		ClientHost:     strPtr("gw.example.com"),
		ClientPort:     &port,
		ClientPortSet:  true,
		Settings:       []byte(`{"decryption":"none"}`),
		StreamSettings: []byte(`{"network":"tcp","security":"none"}`),
		Sniffing:       []byte(`{"enabled":true}`),
	})
	if err != nil {
		t.Fatalf("创建入站失败: %v", err)
	}
	if created.ClientPort == nil || *created.ClientPort != port {
		t.Fatalf("新建后 client_port 应为 %d，实际 %v", port, created.ClientPort)
	}
	// 真实端口必须原样保留：它决定节点侧监听。
	if created.Port != 443 {
		t.Fatalf("入站 port 应为 443，实际 %d", created.Port)
	}

	// 编辑：清空 client_port → 库里回到 NULL。
	empty, err := store.UpdateXrayInbound(ctx, created.ID, XrayInboundInput{
		Tag:            created.Tag,
		Protocol:       created.Protocol,
		Port:           created.Port,
		Listen:         created.Listen,
		Settings:       created.Settings,
		StreamSettings: created.StreamSettings,
		Sniffing:       created.Sniffing,
		ClientPort:     nil,
		ClientPortSet:  true,
	})
	if err != nil {
		t.Fatalf("清空 client_port 失败: %v", err)
	}
	if empty.ClientPort != nil {
		t.Fatalf("清空后 client_port 应为 nil，实际 %v", *empty.ClientPort)
	}

	// 直接查库确认落的是 NULL（不是 0）：0 会让「没设」与「设成 0」两种状态混在一起。
	var raw sql.NullInt64
	if err := db.QueryRow("SELECT client_port FROM xray_inbounds WHERE id = ?", created.ID).Scan(&raw); err != nil {
		t.Fatalf("查 client_port 失败: %v", err)
	}
	if raw.Valid {
		t.Fatalf("清空后库里应为 NULL，实际 %d", raw.Int64)
	}
}

// TestClientPortUpdateKeepsValueWhenFieldOmitted：编辑请求不带 client_port 字段时保持原值。
//
// 这是老客户端 / 老表单的兼容路径：它们不知道这个字段，保存别的改动不能顺手把入口端口抹掉。
func TestClientPortUpdateKeepsValueWhenFieldOmitted(t *testing.T) {
	db := newIBPageDB(t, "cport_keep")
	store := NewNodeSQLStore(db, nil)
	ctx := context.Background()

	res, err := db.Exec("INSERT INTO nodes (name, host, driver_type, status) VALUES ('gw-2', 'gw2.example.com', 'xray', 'online')")
	if err != nil {
		t.Fatalf("造节点失败: %v", err)
	}
	nodeID, _ := res.LastInsertId()

	port := int64(30002)
	created, err := store.CreateXrayInbound(ctx, XrayInboundInput{
		NodeID:         uint64(nodeID),
		Tag:            "vless-gw2",
		Protocol:       "vless",
		Port:           443,
		Listen:         "0.0.0.0",
		ClientPort:     &port,
		ClientPortSet:  true,
		Settings:       []byte(`{"decryption":"none"}`),
		StreamSettings: []byte(`{"network":"tcp","security":"none"}`),
		Sniffing:       []byte(`{"enabled":true}`),
	})
	if err != nil {
		t.Fatalf("创建入站失败: %v", err)
	}

	// 不带 ClientPortSet 的编辑（老表单路径）：只改备注。
	remark := "改个备注"
	updated, err := store.UpdateXrayInbound(ctx, created.ID, XrayInboundInput{
		Tag:            created.Tag,
		Remark:         &remark,
		Protocol:       created.Protocol,
		Port:           created.Port,
		Listen:         created.Listen,
		Settings:       created.Settings,
		StreamSettings: created.StreamSettings,
		Sniffing:       created.Sniffing,
	})
	if err != nil {
		t.Fatalf("编辑入站失败: %v", err)
	}
	if updated.ClientPort == nil || *updated.ClientPort != port {
		t.Fatalf("未带该字段的编辑应保留 client_port=%d，实际 %v", port, updated.ClientPort)
	}
}

// TestClientPortPresentedAsJSON：回显里 client_port 有值给数字、无值给 null。
func TestClientPortPresentedAsJSON(t *testing.T) {
	db := newIBPageDB(t, "cport_json")
	store := NewNodeSQLStore(db, nil)
	ctx := context.Background()

	res, err := db.Exec("INSERT INTO nodes (name, host, driver_type, status) VALUES ('gw-3', 'gw3.example.com', 'xray', 'online')")
	if err != nil {
		t.Fatalf("造节点失败: %v", err)
	}
	nodeID, _ := res.LastInsertId()

	port := int64(30003)
	if _, err := store.CreateXrayInbound(ctx, XrayInboundInput{
		NodeID:         uint64(nodeID),
		Tag:            "with-port",
		Protocol:       "vless",
		Port:           443,
		Listen:         "0.0.0.0",
		ClientPort:     &port,
		ClientPortSet:  true,
		Settings:       []byte(`{"decryption":"none"}`),
		StreamSettings: []byte(`{"network":"tcp","security":"none"}`),
		Sniffing:       []byte(`{"enabled":true}`),
	}); err != nil {
		t.Fatalf("创建入站失败: %v", err)
	}
	if _, err := store.CreateXrayInbound(ctx, XrayInboundInput{
		NodeID:         uint64(nodeID),
		Tag:            "no-port",
		Protocol:       "vless",
		Port:           8443,
		Listen:         "0.0.0.0",
		Settings:       []byte(`{"decryption":"none"}`),
		StreamSettings: []byte(`{"network":"tcp","security":"none"}`),
		Sniffing:       []byte(`{"enabled":true}`),
	}); err != nil {
		t.Fatalf("创建入站失败: %v", err)
	}

	engine := ibPageEngine(t, db)
	rows, _ := ibPageCall(t, engine, "/admin-api/xray-inbounds?per_page=10")
	byTag := map[string]map[string]any{}
	for _, row := range rows {
		if tag, ok := row["tag"].(string); ok {
			byTag[tag] = row
		}
	}

	withPort, ok := byTag["with-port"]
	if !ok {
		t.Fatalf("回显里没有 with-port：%#v", rows)
	}
	if withPort["client_port"] != float64(30003) {
		t.Fatalf("client_port 应回显 30003，实际 %#v", withPort["client_port"])
	}
	noPort, ok := byTag["no-port"]
	if !ok {
		t.Fatalf("回显里没有 no-port：%#v", rows)
	}
	if noPort["client_port"] != nil {
		t.Fatalf("未设对外端口时应回显 null，实际 %#v", noPort["client_port"])
	}
}

// TestClientPortValidationRejectsOutOfRange：校验层拦掉非法端口，不让它落库。
func TestClientPortValidationRejectsOutOfRange(t *testing.T) {
	d := NewNodeDomain(NodeDeps{Store: newProtocolStore()})
	gin.SetMode(gin.TestMode)

	for _, bad := range []any{70000, -1, "abc"} {
		input := inboundInput("vless")
		input["client_port"] = bad
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/nodes/42/xray-inbounds", nil)
		if d.validateInboundPayload(c, input) {
			t.Errorf("client_port=%v 应被校验拦下，实际通过", bad)
			continue
		}
		// 报错要提到字段（校验器的文案把下划线转成了空格：client port），
		// 管理员才知道改哪个框。
		if !strings.Contains(rec.Body.String(), "client port") {
			t.Errorf("client_port=%v 的报错文案应含字段名，实际 %s", bad, rec.Body.String())
		}
	}
}

// strPtr 取字符串地址（测试内联用）。
func strPtr(s string) *string { return &s }
