package admin

// issue #175：HY2 端口跳跃的区间对账单测（面板侧）。
//
// 现场缺陷：面板改了入站跳跃区间（20000-20199 → 20300-20499）后，已下发的 nat
// 规则不会同步，客户端按新订阅打新端口、防火墙还重定向旧端口，跳跃失效。
//
// 这里覆盖：
//   - 入站保存后 apply 成功、节点读回区间与期望不一致 → 自动重下发一次并标 drift_fixed；
//   - 区间一致时只 apply 一次，不重复下发；
//   - 节点读不到状态（离线）时不下发第二次，标 drift_check=unknown；
//   - 回执的 families / ipv6_skipped 原样带到 hop 段（v4-only 节点必须能看到原因）。

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"
)

// ── 对账路径（node_hop_drift.go）的单测 ─────────────────────
// hopDriftStore 只实现端口跳跃路径用到的方法：按调用顺序返回预设回执。
type hopDriftStore struct {
	NodeStore
	node *NodeRecord
	// actions 依次记录入队的 action（断言 apply → status → apply 的顺序）。
	actions []string
	// results 与 commands 一一对应：每条指令的回执（status 字段）。
	results []CommandRecord
	nextID  uint64
	// failOn 非空时，第 N 条（1-based）指令返回服务端入队错误。
	failOn int
	// inbounds 供 ReconcileNodeHysteriaHops 使用。
	inbounds []XrayInboundRecord
}

func (s *hopDriftStore) NodeByID(context.Context, uint64) (*NodeRecord, error) {
	return s.node, nil
}

func (s *hopDriftStore) XrayInboundsByNode(context.Context, uint64) ([]XrayInboundRecord, error) {
	return s.inbounds, nil
}

func (s *hopDriftStore) CreateCommand(_ context.Context, nodeID uint64, action string, payload any) (*CommandRecord, error) {
	s.nextID++
	if s.failOn == int(s.nextID) {
		return nil, fmt.Errorf("db unavailable")
	}
	s.actions = append(s.actions, action)
	status := "success"
	out := "{}"
	if int(s.nextID) <= len(s.results) {
		status = s.results[s.nextID-1].Status
		if s.results[s.nextID-1].Result != nil {
			out = *s.results[s.nextID-1].Result
		}
	}
	return &CommandRecord{ID: s.nextID, NodeID: nodeID, Action: action, Status: status, Result: &out}, nil
}

func (s *hopDriftStore) CommandByID(_ context.Context, id uint64) (*CommandRecord, error) {
	// 同步等待会回读状态：这里把 CreateCommand 预先存好的终态原样返回。
	if int(id) <= len(s.results) {
		rec := s.results[id-1]
		rec.ID = id
		if rec.Result == nil {
			out := "{}"
			rec.Result = &out
		}
		return &rec, nil
	}
	out := "{}"
	return &CommandRecord{ID: id, Status: "success", Result: &out}, nil
}

func hopResultJSON(pairs ...any) *string {
	obj := jo(pairs...)

	raw := string(phpEncode(obj))
	return &raw
}

// newHopDriftDomain 组一个只带 store 的节点域；轮询间隔设为 0 秒、等到即返回终态。
func newHopDriftDomain(store *hopDriftStore) *NodeDomain {
	d := NewNodeDomain(NodeDeps{Store: store})
	d.cfg.HopWait = 1
	d.pollInterval = 0
	d.sleepFn = func(time.Duration) {}
	return d
}

// statusWaitFor 让测试里的读回对账等待与 HopWait 同步缩短（避免真等默认 10 秒）。
// 生产口径见 hopDriftCheckWait：读回上限还受 apply 已耗时约束。
func statusWaitFor(t *testing.T, d *NodeDomain) {
	t.Helper()
	t.Setenv(hopDriftCheckWaitEnv, "1")
	d.cfg.HopWait = 1
}

// 区间漂移：apply 成功，但 status 读回节点仍是旧区间 → 自动重下发并标 drift_fixed。
func TestHopApplyAfterSaveFixesRangeDrift(t *testing.T) {
	store := &hopDriftStore{
		node: hopTestNode("1.2.2"),
		results: []CommandRecord{
			// ① firewall_hop_apply：agent 回执成功（它按收到的区间写对了旧的？——这里模拟
			//    节点上残留旧规则：apply 本身成功但实际区间由 status 决定）。
			{Status: "success", Result: hopResultJSON("verified", true, "persisted", true, "families", jsArr{"v4"})},
			// ② firewall_hop_status：节点上仍是旧区间 20000:20199。
			{Status: "success", Result: hopResultJSON("chains", jsArr{
				jo("family", "v4", "name", "HY2HOP-30", "jumps", jsArr{
					"-A PREROUTING -p udp -m udp --dport 20000:20199 -j HY2HOP-30",
				}),
			})},
			// ③ 重下发 apply（对账修复）。
			{Status: "success", Result: hopResultJSON("verified", true, "persisted", true, "families", jsArr{"v4", "v6"})},
		},
	}
	d := newHopDriftDomain(store)
	statusWaitFor(t, d)
	ib := &XrayInboundRecord{ID: 30, NodeID: 42, Protocol: "hysteria", Port: 56123, StreamSettings: hopStream("20300-20499")}

	hop := d.applyHysteriaHopAfterSave(nil, store.node, ib, false, "")
	if hop == nil {
		t.Fatalf("应返回 hop 段")
	}
	if got := joinActionTrace(store.actions); got != "firewall_hop_apply,firewall_hop_status,firewall_hop_apply" {
		t.Fatalf("指令顺序应为 apply→status→apply（漂移修复），实得 %s", got)
	}
	if v := scalarBool(hop, "applied"); !v {
		t.Fatalf("首次 apply 成功应标 applied=true")
	}
	if v := scalarBool(hop, "drift"); !v {
		t.Fatalf("区间不一致应标 drift=true")
	}
	if v := scalarBool(hop, "drift_fixed"); !v {
		t.Fatalf("重下发成功应标 drift_fixed=true")
	}
	if got := jsonGetString(hop, "actual_ports"); got != "20000-20199" {
		t.Fatalf("actual_ports 应为节点旧区间 20000-20199，实得 %q", got)
	}
	// 重下发回执的 families 覆盖为 v4+v6（说明修复后双栈都写上了）。
	fams := jsonGet(hop, "families")
	if arr, ok := fams.(jsArr); !ok || len(arr) != 2 {
		t.Fatalf("drift 修复后 families 应更新为两族，实得 %#v", fams)
	}
}

// 区间一致：apply 后 status 读回同一区间 → 只下发一次，不重发。
func TestHopApplyAfterSaveSkipsWhenNoDrift(t *testing.T) {
	store := &hopDriftStore{
		node: hopTestNode("1.2.2"),
		results: []CommandRecord{
			{Status: "success", Result: hopResultJSON("verified", true, "persisted", true)},
			{Status: "success", Result: hopResultJSON("chains", jsArr{
				jo("family", "v4", "name", "HY2HOP-30", "jumps", jsArr{
					"-A PREROUTING -p udp -m udp --dport 20300:20499 -j HY2HOP-30",
				}),
			})},
		},
	}
	d := newHopDriftDomain(store)
	statusWaitFor(t, d)
	ib := &XrayInboundRecord{ID: 30, NodeID: 42, Protocol: "hysteria", Port: 56123, StreamSettings: hopStream("20300-20499")}

	hop := d.applyHysteriaHopAfterSave(nil, store.node, ib, false, "")
	if got := joinActionTrace(store.actions); got != "firewall_hop_apply,firewall_hop_status" {
		t.Fatalf("区间一致时不应重下发，指令顺序实得 %s", got)
	}
	if v, ok := hop.get("drift_fixed"); ok {
		t.Fatalf("无漂移时不应出现 drift_fixed，实得 %v", v)
	}
	if v := scalarBool(hop, "drift"); v {
		t.Fatalf("区间一致时 drift 应为 false")
	}
}

// 节点离线读不到状态：不下发第二次，标记 unknown（读不到 ≠ 不一致）。
func TestHopApplyAfterSaveUnknownWhenStatusUnavailable(t *testing.T) {
	store := &hopDriftStore{
		node: hopTestNode("1.2.2"),
		results: []CommandRecord{
			{Status: "success", Result: hopResultJSON("verified", true, "persisted", true)},
			{Status: "failed", Result: hopResultJSON("reason", "ipermission denied")},
		},
	}
	d := newHopDriftDomain(store)
	statusWaitFor(t, d)
	ib := &XrayInboundRecord{ID: 30, NodeID: 42, Protocol: "hysteria", Port: 56123, StreamSettings: hopStream("20300-20499")}

	hop := d.applyHysteriaHopAfterSave(nil, store.node, ib, false, "")
	if got := joinActionTrace(store.actions); got != "firewall_hop_apply,firewall_hop_status" {
		t.Fatalf("读不到状态时不应重下发，指令顺序实得 %s", got)
	}
	if got := jsonGetString(hop, "drift_check"); got != "unknown" {
		t.Fatalf("读不到状态应标 drift_check=unknown，实得 %q", got)
	}
}

// v4-only 节点：回执 families=["v4"]、带 ipv6_skipped 原因 —— 前端据此告警「IPv6 跳跃不生效」。
func TestHopApplyAfterSaveSurfacesIPv6Skipped(t *testing.T) {
	store := &hopDriftStore{
		node: hopTestNode("1.2.2"),
		results: []CommandRecord{
			{Status: "success", Result: hopResultJSON(
				"verified", true, "persisted", true,
				"families", jsArr{"v4"},
				"ipv6_skipped", "节点没有可用的 ip6tables（未安装或不可执行），IPv6 客户端跳跃端口不生效",
			)},
			{Status: "success", Result: hopResultJSON("chains", jsArr{
				jo("family", "v4", "name", "HY2HOP-30", "jumps", jsArr{
					"-A PREROUTING -p udp -m udp --dport 20300:20499 -j HY2HOP-30",
				}),
			})},
		},
	}
	d := newHopDriftDomain(store)
	statusWaitFor(t, d)
	ib := &XrayInboundRecord{ID: 30, NodeID: 42, Protocol: "hysteria", Port: 56123, StreamSettings: hopStream("20300-20499")}

	hop := d.applyHysteriaHopAfterSave(nil, store.node, ib, false, "")
	fams, _ := jsonGetOK(hop, "families")
	if arr, ok := fams.(jsArr); !ok || len(arr) != 1 || nodeScalarString(arr[0]) != "v4" {
		t.Fatalf("families 应为 [v4]，实得 %#v", fams)
	}
	if why := jsonGetString(hop, "ipv6_skipped"); why == "" {
		t.Fatalf("v4-only 节点回执必须带 ipv6_skipped 原因")
	}
}

// ── 纯函数：status 回执解析与区间比对 ─────────────────────

func TestHopStatusPortsOf(t *testing.T) {
	// v4 + v6 同名链：取 v4 的区间。
	status := jo("chains", jsArr{
		jo("family", "v4", "name", "HY2HOP-7", "jumps", jsArr{
			"-A PREROUTING -p udp -m udp --dport 20300:20499 -j HY2HOP-7",
		}),
		jo("family", "v6", "name", "HY2HOP-7", "jumps", jsArr{
			"-A PREROUTING -p udp -m udp --dport 20300:20499 -j HY2HOP-7",
		}),
	})
	if got, ok := hopStatusPortsOf(status, "HY2HOP-7"); !ok || got != "20300-20499" {
		t.Fatalf("应取到 v4 区间 20300-20499，实得 %q ok=%v", got, ok)
	}

	// 只有 v6：回落到 v6。
	v6Only := jo("chains", jsArr{
		jo("family", "v6", "name", "HY2HOP-7", "jumps", jsArr{
			"-A PREROUTING -p udp -m udp --dport 40000:40100 -j HY2HOP-7",
		}),
	})
	if got, _ := hopStatusPortsOf(v6Only, "HY2HOP-7"); got != "40000-40100" {
		t.Fatalf("只有 v6 时应取 v6 区间，实得 %q", got)
	}

	// 链存在但没有跳转 → 明确的空区间（节点上没有生效的跳跃）。
	empty := jo("chains", jsArr{jo("family", "v4", "name", "HY2HOP-7", "jumps", jsArr{})})
	if got, ok := hopStatusPortsOf(empty, "HY2HOP-7"); !ok || got != "" {
		t.Fatalf("无跳转应返回空区间且 ok=true，实得 %q ok=%v", got, ok)
	}

	// 链不存在 → 空区间（漂移成立）。
	if got, ok := hopStatusPortsOf(jo("chains", jsArr{}), "HY2HOP-7"); !ok || got != "" {
		t.Fatalf("链不存在应返回空区间且 ok=true，实得 %q ok=%v", got, ok)
	}
}

func TestHopPortsMatch(t *testing.T) {
	cases := []struct {
		actual, want string
		match        bool
	}{
		{"20300-20499", "20300-20499", true},
		{"20300:20499", "20300-20499", true},
		{"20000-20199", "20300-20499", false},
		{"", "20300-20499", false}, // 节点无规则 = 漂移
		{"56123", "56123-56123", true},
		{"bad", "20300-20499", false},
	}
	for _, c := range cases {
		if got := hopPortsMatch(c.actual, c.want); got != c.match {
			t.Errorf("hopPortsMatch(%q,%q)=%v，期望 %v", c.actual, c.want, got, c.match)
		}
	}
}

func TestPortExprFromJumpText(t *testing.T) {
	cases := map[string]string{
		"-A PREROUTING -p udp -m udp --dport 20300:20499 -j HY2HOP-27": "20300-20499",
		"-p udp --destination-port 443 -j HY2HOP-1":                    "443",
		"-A PREROUTING -j HY2HOP-27":                                   "",
	}
	for in, want := range cases {
		if got := portExprFromJumpText(in); got != want {
			t.Errorf("portExprFromJumpText(%q)=%q，期望 %q", in, got, want)
		}
	}
}

// 节点上线/周期对账入口：区间漂移时自动重下发；区间一致时不动。
func TestHopReconcileNodeHysteriaHops(t *testing.T) {
	store := &hopDriftStore{
		node: hopTestNode("1.2.2"),
		inbounds: []XrayInboundRecord{
			{ID: 30, NodeID: 42, Protocol: "hysteria", Port: 56123, Enabled: true, StreamSettings: hopStream("20300-20499")},
		},
		results: []CommandRecord{
			// ① status：节点仍是旧区间。
			{Status: "success", Result: hopResultJSON("chains", jsArr{
				jo("family", "v4", "name", "HY2HOP-30", "jumps", jsArr{
					"-A PREROUTING -p udp -m udp --dport 20000:20199 -j HY2HOP-30",
				}),
			})},
			// ② 重下发 apply。
			{Status: "success", Result: hopResultJSON("verified", true, "persisted", true)},
		},
	}
	d := newHopDriftDomain(store)

	out, err := d.ReconcileNodeHysteriaHops(context.Background(), store.node)
	if err != nil {
		t.Fatalf("对账不应报错: %v", err)
	}
	if len(out) != 1 || !out[0].Drift || !out[0].DriftFixed {
		t.Fatalf("应检出漂移并修复，实得 %+v", out)
	}
	if got := joinActionTrace(store.actions); got != "firewall_hop_status,firewall_hop_apply" {
		t.Fatalf("指令顺序应为 status→apply，实得 %s", got)
	}
}

func TestHopReconcileNodeHysteriaHopsNoDrift(t *testing.T) {
	store := &hopDriftStore{
		node: hopTestNode("1.2.2"),
		inbounds: []XrayInboundRecord{
			{ID: 30, NodeID: 42, Protocol: "hysteria", Port: 56123, Enabled: true, StreamSettings: hopStream("20300-20499")},
		},
		results: []CommandRecord{
			{Status: "success", Result: hopResultJSON("chains", jsArr{
				jo("family", "v4", "name", "HY2HOP-30", "jumps", jsArr{
					"-A PREROUTING -p udp -m udp --dport 20300:20499 -j HY2HOP-30",
				}),
			})},
		},
	}
	d := newHopDriftDomain(store)

	out, err := d.ReconcileNodeHysteriaHops(context.Background(), store.node)
	if err != nil {
		t.Fatalf("对账不应报错: %v", err)
	}
	if len(out) != 1 || out[0].Drift || out[0].DriftFixed {
		t.Fatalf("区间一致时不应判漂移，实得 %+v", out)
	}
	if got := joinActionTrace(store.actions); got != "firewall_hop_status" {
		t.Fatalf("区间一致时不应重下发，实得 %s", got)
	}
}

// ── 测试辅助 ──────────────────────────────────────────────

// scalarBool 读 jsObj 的布尔字段（缺失/false 都返回 false）。
func scalarBool(o *jsObj, key string) bool {
	if o == nil {
		return false
	}
	v, _ := o.get(key)
	b, _ := v.(bool)
	return b
}

// joinActionTrace 把入队的 action 拼成可读串。
func joinActionTrace(actions []string) string {
	out := ""
	for i, a := range actions {
		if i > 0 {
			out += ","
		}
		out += a
	}
	return out
}

// hopStream 造一个带 udpHop.ports 的 stream_settings JSON。
func hopStream(ports string) []byte {
	return []byte(`{"network":"hysteria","finalmask":{"quicParams":{"udpHop":{"ports":"` + ports + `"}}}}`)
}

var _ = sql.ErrNoRows // 保持 database/sql 引用（store 形状与其它 admin 测试一致）
