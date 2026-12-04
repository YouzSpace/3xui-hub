package admin

// socks 出站 UDP 探测：HTTP 层测试（假 store + 桩网络层，不连库、不连外网）。
//
// 覆盖：http 出站拒绝探测（固定结论）、非 socks 出站拒绝、socks 探测结论回写三列。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// udpProbeFakeStore 只实现探测路径用到的方法，其余经嵌入的 nil 接口占位。
type udpProbeFakeStore struct {
	NodeStore
	node        *NodeRecord
	ob          *XrayOutboundRecord
	lastUpdate  XrayOutboundInput
	updateCalls int
	bumpCalls   int
}

func (s *udpProbeFakeStore) NodeByID(context.Context, uint64) (*NodeRecord, error) {
	return s.node, nil
}

func (s *udpProbeFakeStore) XrayOutboundByID(context.Context, uint64, uint64) (*XrayOutboundRecord, error) {
	return s.ob, nil
}

func (s *udpProbeFakeStore) UpdateXrayOutbound(_ context.Context, _ uint64, in XrayOutboundInput) (*XrayOutboundRecord, error) {
	s.updateCalls++
	s.lastUpdate = in
	return s.ob, nil
}

func (s *udpProbeFakeStore) BumpConfigVersion(context.Context, uint64) (int64, error) {
	s.bumpCalls++
	return 7, nil
}

// udpProbeResponse 是管理端 {code,msg,data} 响应（data 用 map 方便断言）。
type udpProbeResponse struct {
	Code int            `json:"code"`
	Msg  string         `json:"msg"`
	Data map[string]any `json:"data"`
}

func mountUDPProbe(t *testing.T, store *udpProbeFakeStore) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	NewNodeDomain(NodeDeps{Store: store}).Register(engine.Group("/admin-api"))
	return engine
}

func callUDPProbe(t *testing.T, engine *gin.Engine) (*httptest.ResponseRecorder, udpProbeResponse) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin-api/nodes/1/xray-outbounds/9/udp-probe", strings.NewReader(""))
	engine.ServeHTTP(rec, req)
	var resp udpProbeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应不是合法 JSON: %v（body=%s）", err, rec.Body.String())
	}
	return rec, resp
}

// TestUDPProbeHTTPOutboundRejected ⑥：http 出站返回固定结论「内核不支持 UDP（不可绕过）」，
// 不触发探测、不写库。
func TestUDPProbeHTTPOutboundRejected(t *testing.T) {
	store := &udpProbeFakeStore{
		node: &NodeRecord{ID: 1, DriverType: "xray"},
		ob: &XrayOutboundRecord{
			ID:       9,
			NodeID:   1,
			Tag:      "http-out",
			Protocol: "http",
			Settings: []byte(`{"servers":[{"address":"203.0.113.10","port":8080}]}`),
		},
	}
	engine := mountUDPProbe(t, store)

	rec, resp := callUDPProbe(t, engine)
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("http 出站探测应 HTTP 200 + code=0，实际 HTTP %d code=%d msg=%q", rec.Code, resp.Code, resp.Msg)
	}
	if resp.Data["support"] != false {
		t.Fatalf("http 出站 support 应为 false，实际 %#v", resp.Data["support"])
	}
	if resp.Data["note"] != udpProbeHTTPNote {
		t.Fatalf("http 出站 note 不符: %#v", resp.Data["note"])
	}
	if store.updateCalls != 0 || store.bumpCalls != 0 {
		t.Fatalf("http 出站不应写库：update=%d bump=%d", store.updateCalls, store.bumpCalls)
	}
}

// TestUDPProbeNonSocksRejected：非 socks（如 vless）拒绝探测。
func TestUDPProbeNonSocksRejected(t *testing.T) {
	store := &udpProbeFakeStore{
		node: &NodeRecord{ID: 1, DriverType: "xray"},
		ob: &XrayOutboundRecord{
			ID:       9,
			NodeID:   1,
			Tag:      "vless-out",
			Protocol: "vless",
			Settings: []byte(`{"vnext":[]}`),
		},
	}
	engine := mountUDPProbe(t, store)

	_, resp := callUDPProbe(t, engine)
	if resp.Code == 0 {
		t.Fatalf("非 socks 出站应拒绝，实际 code=0 msg=%q", resp.Msg)
	}
	if store.updateCalls != 0 {
		t.Fatalf("拒绝时不应写库，实际 update=%d", store.updateCalls)
	}
}

// TestUDPProbeSocksWritesThreeColumns：socks 出站探测后把结论写进三列并推进配置版本。
func TestUDPProbeSocksWritesThreeColumns(t *testing.T) {
	old := newUDPProbeNet
	defer func() { newUDPProbeNet = old }()
	newUDPProbeNet = func() udpProbeNet {
		return &udpProbeNetStub{tcpConn: &udpProbeScript{
			replies: [][]byte{greetReply(0x02), {0x01, 0x00}, assocReply(0x07, 0)},
		}}
	}

	settings := `{"servers":[{"address":"203.0.113.10","port":1080,"users":[{"user":"alice","pass":"secret"}]}]}`
	store := &udpProbeFakeStore{
		node: &NodeRecord{ID: 1, DriverType: "xray"},
		ob: &XrayOutboundRecord{
			ID:             9,
			NodeID:         1,
			Tag:            "socks-us",
			Protocol:       "socks",
			Settings:       []byte(settings),
			StreamSettings: []byte(`{}`),
		},
	}
	engine := mountUDPProbe(t, store)

	_, resp := callUDPProbe(t, engine)
	if resp.Code != 0 {
		t.Fatalf("socks 探测应成功，实际 code=%d msg=%q", resp.Code, resp.Msg)
	}
	if resp.Data["support"] != false {
		t.Fatalf("REP=7 应回 support=false，实际 %#v", resp.Data["support"])
	}
	if resp.Data["target"] != "203.0.113.10:1080|alice" {
		t.Fatalf("target 指纹不符: %#v", resp.Data["target"])
	}
	if resp.Data["probed_at"] == nil {
		t.Fatal("probed_at 不应为空")
	}

	if store.updateCalls != 1 {
		t.Fatalf("应写一次探测结果，实际 %d 次", store.updateCalls)
	}
	upd := store.lastUpdate
	if !upd.UDPProbeSet || upd.UDPSupport == nil || *upd.UDPSupport {
		t.Fatalf("写库结论不对: probeSet=%v support=%v", upd.UDPProbeSet, upd.UDPSupport)
	}
	if upd.UDPProbeTarget == nil || *upd.UDPProbeTarget != "203.0.113.10:1080|alice" {
		t.Fatalf("写库目标指纹不对: %v", upd.UDPProbeTarget)
	}
	if upd.UDPProbeAt == nil || upd.UDPProbeAt.IsZero() {
		t.Fatalf("写库探测时间不对: %v", upd.UDPProbeAt)
	}
	if store.bumpCalls != 1 {
		t.Fatalf("探测结论变化应推进配置版本，实际 bump=%d", store.bumpCalls)
	}
}
