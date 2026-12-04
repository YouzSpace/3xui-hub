package nodeapi_test

// UDP 护栏对拍：同一份 fixture 分别经 nodeapi.RenderJSON 与 driver/xray.RenderJSON
// 渲染，routing.rules 必须逐字节相等 —— 两处护栏（nodeapi/render.go 与
// driver/xray/routing.go）是同一判定的两份实现，任何一边走样都会让「管理员预览」
// 与「节点实际下发」产生分歧。
//
// 用例覆盖：
//  ① http 出站 + network=nil → 注入 udp→direct，原规则收窄 tcp
//  ② socks 未探测 → 同 ①
//  ③ socks 已确认支持（指纹匹配）→ 不注入
//  ④ socks 记录支持但探测指纹失配 → 注入
//  ⑤ 非 socks/http 出站（vless）→ 不注入

import (
	"bytes"
	"encoding/json"
	"testing"

	"controlhub-server/internal/driver/xray"
	"controlhub-server/internal/nodeapi"
	"controlhub-server/internal/protocol"
)

// 同一条出站 + 一条「不限网络」的路由规则：护栏一旦生效就会把 UDP 拉回 direct。
const udpPairSocksSettings = `{"servers":[{"address":"203.0.113.10","port":1080,"users":[{"user":"alice","pass":"secret"}]}]}`

func udpPairRule() nodeapi.RenderRoutingRule {
	return nodeapi.RenderRoutingRule{Domains: json.RawMessage(`["example.com"]`), OutboundTag: "socks-us"}
}

// udpPairNodeapiData 造一份 nodeapi 渲染输入。
func udpPairNodeapiData(protocolName string, settings string, capability *bool) *nodeapi.RenderData {
	return &nodeapi.RenderData{
		Node: nodeapi.RenderNode{ID: 1, Name: "T", Host: "t.example.com", DriverType: "xray"},
		Outbounds: []nodeapi.RenderOutbound{{
			Tag:           "socks-us",
			Protocol:      protocolName,
			Settings:      json.RawMessage(settings),
			UDPCapability: capability,
		}},
		RoutingRules: []nodeapi.RenderRoutingRule{udpPairRule()},
	}
}

// udpPairDriverData 造一份与 udpPairNodeapiData 语义等价的 driver 渲染输入。
func udpPairDriverData(protocolName string, settings string, capability *bool) *xray.Data {
	return &xray.Data{
		Node: xray.Node{ID: 1, Name: "T", Host: "t.example.com", DriverType: "xray"},
		Outbounds: []xray.Outbound{{
			Tag:           "socks-us",
			Protocol:      protocolName,
			Settings:      json.RawMessage(settings),
			UDPCapability: capability,
		}},
		RoutingRules: []xray.RoutingRule{{
			Domains:     json.RawMessage(`["example.com"]`),
			OutboundTag: "socks-us",
		}},
	}
}

// routingRulesOf 从完整渲染输出里取出 routing.rules 的原始 JSON 片段。
//
// 用 decoder 定位（保留字节）而不是重新 marshal，才能做真正的逐字节比较。
func routingRulesOf(t *testing.T, body []byte) []byte {
	t.Helper()
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatalf("解析渲染输出失败: %v\n%s", err, body)
	}
	var routing map[string]json.RawMessage
	if err := json.Unmarshal(top["routing"], &routing); err != nil {
		t.Fatalf("解析 routing 失败: %v", err)
	}
	rules, ok := routing["rules"]
	if !ok {
		t.Fatalf("routing 缺 rules: %s", top["routing"])
	}
	return rules
}

// renderBoth 用同一份输入跑两端渲染，返回 rules 字节。
func renderBoth(t *testing.T, protocolName, settings string, capability *bool) []byte {
	t.Helper()
	nodeBody, err := nodeapi.RenderJSON(udpPairNodeapiData(protocolName, settings, capability), nil)
	if err != nil {
		t.Fatalf("nodeapi 渲染失败: %v", err)
	}
	driverBody, err := xray.RenderJSON(udpPairDriverData(protocolName, settings, capability), nil)
	if err != nil {
		t.Fatalf("driver 渲染失败: %v", err)
	}
	nodeRules := routingRulesOf(t, nodeBody)
	driverRules := routingRulesOf(t, driverBody)
	if !bytes.Equal(nodeRules, driverRules) {
		t.Fatalf("routing.rules 不一致：\n nodeapi: %s\n driver:  %s", nodeRules, driverRules)
	}
	return nodeRules
}

// wantUDPGuard 断言给定 rules 是否为「内置 2 条 + 注入 udp + 收窄 tcp」的形态。
func wantUDPGuard(t *testing.T, rules []byte, injected bool) {
	t.Helper()
	hasUDP := bytes.Contains(rules, []byte(`"network":"udp"`))
	hasTCP := bytes.Contains(rules, []byte(`"network":"tcp"`))
	if hasUDP != injected {
		t.Fatalf("UDP 护栏注入 = %v（含 network:udp = %v），期望 %v\nrules: %s", hasUDP, hasUDP, injected, rules)
	}
	if hasTCP != injected {
		t.Fatalf("原规则收窄 tcp = %v，期望 %v\nrules: %s", hasTCP, injected, rules)
	}
	// 内置规则必须始终保留并打头。
	if !bytes.HasPrefix(rules, []byte(`[{"type":"field","ip":["geoip:private"],"outboundTag":"blocked"},`)) {
		t.Fatalf("内置 blocked 规则不是首条: %s", rules)
	}
}

func ptrTo(s string) *string { return &s }

func TestRenderRoutingUDPGuardParity(t *testing.T) {
	yes, no := true, false
	// 指纹匹配（与 fixture 里 servers[0] 的 address:port|user 一致）→ 认 udp_support=1。
	matchCap := protocol.OutboundUDPCapability("socks", []byte(udpPairSocksSettings), &yes, ptrTo("203.0.113.10:1080|alice"))
	cases := []struct {
		name       string
		protocol   string
		settings   string
		capability *bool
		injected   bool
	}{
		{"http", "http", `{"servers":[]}`, nil, true},
		{"socks-unknown", "socks", udpPairSocksSettings, nil, true},
		{"socks-confirmed", "socks", udpPairSocksSettings, matchCap, false},
		{"socks-probed-unsupported", "socks", udpPairSocksSettings, &no, true},
		{"socks-probe-target-mismatch", "socks", udpPairSocksSettings,
			protocol.OutboundUDPCapability("socks", []byte(udpPairSocksSettings), &yes, ptrTo("198.51.100.1:1080|alice")), true},
		{"vless", "vless", `{"vnext":[]}`, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rules := renderBoth(t, tc.protocol, tc.settings, tc.capability)
			wantUDPGuard(t, rules, tc.injected)
		})
	}
}

// TestOutboundUDPCapabilityFingerprint 验证「探测结果按目标指纹失效」：
// 指纹完全匹配才认 udp_support；失配/空目标/非 socks 一律 nil（未知）。
func TestOutboundUDPCapabilityFingerprint(t *testing.T) {
	yes, no := true, false
	target := "203.0.113.10:1080|alice"
	settings := []byte(udpPairSocksSettings)

	t.Run("匹配支持", func(t *testing.T) {
		got := protocol.OutboundUDPCapability("socks", settings, &yes, &target)
		if got == nil || !*got {
			t.Fatalf("指纹匹配且 udp_support=1，应返回 true，实际 %v", got)
		}
	})
	t.Run("匹配不支持", func(t *testing.T) {
		got := protocol.OutboundUDPCapability("socks", settings, &no, &target)
		if got == nil || *got {
			t.Fatalf("指纹匹配且 udp_support=0，应返回 false，实际 %v", got)
		}
	})
	t.Run("指纹失配", func(t *testing.T) {
		stale := "203.0.113.10:1080|bob"
		if got := protocol.OutboundUDPCapability("socks", settings, &yes, &stale); got != nil {
			t.Fatalf("指纹失配应返回 nil，实际 %v", *got)
		}
	})
	t.Run("从未探测", func(t *testing.T) {
		if got := protocol.OutboundUDPCapability("socks", settings, nil, &target); got != nil {
			t.Fatalf("udp_support=NULL 应返回 nil，实际 %v", *got)
		}
		if got := protocol.OutboundUDPCapability("socks", settings, &yes, nil); got != nil {
			t.Fatalf("udp_probe_target=NULL 应返回 nil，实际 %v", *got)
		}
	})
	t.Run("非 socks", func(t *testing.T) {
		if got := protocol.OutboundUDPCapability("http", settings, &yes, &target); got != nil {
			t.Fatalf("http 出站没有探测语义，应返回 nil，实际 %v", *got)
		}
	})
	t.Run("指纹拼接口径", func(t *testing.T) {
		if got := protocol.OutboundUDPTarget(settings); got != target {
			t.Fatalf("目标指纹 = %q，期望 %q", got, target)
		}
		if got := protocol.OutboundUDPTarget([]byte(`{}`)); got != "" {
			t.Fatalf("缺 servers 时指纹应为空，实际 %q", got)
		}
	})
}

// TestOutboundCarriesUDP 钉住唯一判定函数本身的三态语义。
func TestOutboundCarriesUDP(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name       string
		protocol   string
		capability *bool
		want       bool
	}{
		{"http-永远false", "http", nil, false},
		{"http-即使带true", "http", &yes, false},
		{"socks-未知", "socks", nil, false},
		{"socks-不支持", "socks", &no, false},
		{"socks-支持", "socks", &yes, true},
		{"vless", "vless", nil, true},
		{"wireguard", "wireguard", nil, true},
		{"freedom", "freedom", nil, true},
	}
	for _, tc := range cases {
		if got := protocol.OutboundCarriesUDP(tc.protocol, tc.capability); got != tc.want {
			t.Errorf("%s: OutboundCarriesUDP(%q) = %v，期望 %v", tc.name, tc.protocol, got, tc.want)
		}
	}
}
