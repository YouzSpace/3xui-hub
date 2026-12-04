package task

// REALITY 死目标自动切备用（xray:reality-failover）的测试（issue #174-A）。
//
// 覆盖需求验收四条：
//  ① 连续 3 次失败后切到第一个可用备用；
//  ② 备用全不可用时不切、有告警；
//  ③ 冷却期内不重复切换；
//  ④ 主 dest 恢复但开关关闭时不切回。
//
// 探测一律用桩（不连外网）；集成用例用真库验证「切换真的落库 + bump + 审计」。

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// fakeProbe 是可控的探测桩：dest → 是否可用。
type fakeProbe struct {
	up map[string]bool
}

func (f *fakeProbe) call(dest string) error {
	if f.up[dest] {
		return nil
	}
	return fmt.Errorf("unreachable: %s", dest)
}

// failoverTarget 造一条评估用的入站。
func failoverTarget(dest string, spares ...realitySpare) realityFailoverTarget {
	return realityFailoverTarget{
		NodeID:    1,
		InboundID: 10,
		NodeName:  "n1",
		Tag:       "in-443",
		Dest:      dest,
		Spares:    spares,
		streamSettings: fmt.Sprintf(
			`{"security":"reality","realitySettings":{"dest":%q,"serverNames":["a.com"],"shortIds":["ab"],"publicKey":"PK"}}`,
			dest),
	}
}

// TestRealityFailoverSwitchAfterThreshold（验收 ①）：
// 主目标连续失败 3 次后切到第一个可用备用；前两次不切换。
func TestRealityFailoverSwitchAfterThreshold(t *testing.T) {
	probe := &fakeProbe{up: map[string]bool{"spare1.com:443": true, "spare2.com:443": true}}
	state := newRealityFailoverState()
	cfg := realityFailoverConfig{Threshold: 3, Cooldown: 30 * time.Minute}
	target := failoverTarget("dead.example.com:443",
		realitySpare{Dest: "spare1.com:443"},
		realitySpare{Dest: "spare2.com:443"},
	)
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	for i := 1; i <= 2; i++ {
		out := state.evaluate(target, probe.call, cfg, now.Add(time.Duration(i)*time.Minute))
		if out.Action != realityFailoverNone {
			t.Fatalf("第 %d 次失败不该切换，实际动作 %q", i, out.Action)
		}
	}
	out := state.evaluate(target, probe.call, cfg, now.Add(3*time.Minute))
	if out.Action != realityFailoverSwitch {
		t.Fatalf("连续 3 次失败后应切换，实际动作 %q（原因：%s）", out.Action, out.Reason)
	}
	if out.To != "spare1.com:443" {
		t.Fatalf("应切到第一个可用备用 spare1，实际 %q", out.To)
	}
	if out.From != "dead.example.com:443" {
		t.Fatalf("from 应为主目标，实际 %q", out.From)
	}
}

// TestRealityFailoverPicksFirstAvailable（选择第一个可用备用）：第一个备用不可用 → 选第二个。
func TestRealityFailoverPicksFirstAvailable(t *testing.T) {
	probe := &fakeProbe{up: map[string]bool{"spare2.com:443": true}}
	state := newRealityFailoverState()
	cfg := realityFailoverConfig{Threshold: 1, Cooldown: 30 * time.Minute}
	target := failoverTarget("dead.example.com:443",
		realitySpare{Dest: "spare1.com:443"}, // 不可用
		realitySpare{Dest: "spare2.com:443"}, // 可用
		realitySpare{Dest: "spare3.com:443"},
	)
	out := state.evaluate(target, probe.call, cfg, time.Now())
	if out.Action != realityFailoverSwitch || out.To != "spare2.com:443" {
		t.Fatalf("应切到第一个可用的 spare2，实际动作 %q to=%q", out.Action, out.To)
	}
}

// TestRealityFailoverNoSpareWarns（验收 ②）：备用全不可用 → 不切换，动作是告警。
func TestRealityFailoverNoSpareWarns(t *testing.T) {
	probe := &fakeProbe{up: map[string]bool{}} // 全挂
	state := newRealityFailoverState()
	cfg := realityFailoverConfig{Threshold: 3, Cooldown: 30 * time.Minute}
	target := failoverTarget("dead.example.com:443",
		realitySpare{Dest: "spare1.com:443"},
		realitySpare{Dest: "spare2.com:443"},
	)
	now := time.Now()
	var out realityFailoverOutcome
	for i := 0; i < 3; i++ {
		out = state.evaluate(target, probe.call, cfg, now.Add(time.Duration(i)*time.Minute))
	}
	if out.Action != realityFailoverWarn {
		t.Fatalf("备用全不可用时应告警（warn），实际动作 %q", out.Action)
	}
	if out.To != "" {
		t.Fatalf("备用全不可用不应选目标，实际 to=%q", out.To)
	}
}

// TestRealityFailoverCooldown（验收 ③）：切换后冷却期内，即使再达阈值也不重复切换。
func TestRealityFailoverCooldown(t *testing.T) {
	probe := &fakeProbe{up: map[string]bool{"spare1.com:443": true, "spare2.com:443": true}}
	state := newRealityFailoverState()
	cfg := realityFailoverConfig{Threshold: 1, Cooldown: 30 * time.Minute}
	t0 := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	// 第一次：主目标挂 → 切到 spare1。
	first := failoverTarget("dead.example.com:443",
		realitySpare{Dest: "spare1.com:443"}, realitySpare{Dest: "spare2.com:443"})
	if out := state.evaluate(first, probe.call, cfg, t0); out.Action != realityFailoverSwitch {
		t.Fatalf("首次应切换，实际 %q", out.Action)
	}

	// 冷却期内：当前备用（spare1）也挂了，换一条入站视角再评估，仍不应切换。
	probe.up["spare1.com:443"] = false
	during := failoverTarget("spare1.com:443",
		realitySpare{Dest: "spare2.com:443"})
	out := state.evaluate(during, probe.call, cfg, t0.Add(5*time.Minute))
	if out.Action != realityFailoverNone {
		t.Fatalf("冷却期内不应再次切换，实际动作 %q（原因：%s）", out.Action, out.Reason)
	}
	if out.Reason == "" {
		t.Fatal("冷却期内应给出原因")
	}

	// 冷却过期后：允许再切换。
	after := state.evaluate(during, probe.call, cfg, t0.Add(31*time.Minute))
	if after.Action != realityFailoverSwitch || after.To != "spare2.com:443" {
		t.Fatalf("冷却过期后应切换到 spare2，实际动作 %q to=%q", after.Action, after.To)
	}
}

// TestRealityFailoverNoFailbackWhenDisabled（验收 ④）：
// 主 dest 已恢复但开关关闭 → 不切回，继续保持备用目标。
func TestRealityFailoverNoFailbackWhenDisabled(t *testing.T) {
	probe := &fakeProbe{up: map[string]bool{"main.example.com:443": true, "spare1.com:443": true}}
	state := newRealityFailoverState()
	// 开关关（FailbackEnabled=false），阈值 1。
	cfg := realityFailoverConfig{Threshold: 1, FailbackEnabled: false, Cooldown: 30 * time.Minute}
	t0 := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	// 先让主目标挂、切到 spare1，建立「已切换」状态。
	probe.up["main.example.com:443"] = false
	first := failoverTarget("main.example.com:443", realitySpare{Dest: "spare1.com:443"})
	if out := state.evaluate(first, probe.call, cfg, t0); out.Action != realityFailoverSwitch {
		t.Fatalf("首次应切换，实际 %q", out.Action)
	}

	// 主目标恢复；开关关闭 → 不切回。
	probe.up["main.example.com:443"] = true
	after := failoverTarget("spare1.com:443", realitySpare{Dest: "spare2.com:443"})
	out := state.evaluate(after, probe.call, cfg, t0.Add(40*time.Minute))
	if out.Action == realityFailoverFailback {
		t.Fatalf("开关关闭时不应切回，实际动作 %q", out.Action)
	}
	if out.Action != realityFailoverNone {
		t.Fatalf("开关关闭、备用可用时应无动作，实际 %q", out.Action)
	}
}

// TestRealityFailoverFailbackWhenEnabled：开关开启、冷却已过、主目标恢复 → 切回原目标。
func TestRealityFailoverFailbackWhenEnabled(t *testing.T) {
	probe := &fakeProbe{up: map[string]bool{"main.example.com:443": true, "spare1.com:443": true}}
	state := newRealityFailoverState()
	cfg := realityFailoverConfig{Threshold: 1, FailbackEnabled: true, Cooldown: 30 * time.Minute}
	t0 := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	probe.up["main.example.com:443"] = false
	first := failoverTarget("main.example.com:443", realitySpare{Dest: "spare1.com:443"})
	if out := state.evaluate(first, probe.call, cfg, t0); out.Action != realityFailoverSwitch {
		t.Fatalf("首次应切换，实际 %q", out.Action)
	}

	probe.up["main.example.com:443"] = true
	after := failoverTarget("spare1.com:443", realitySpare{Dest: "spare1.com:443"})
	out := state.evaluate(after, probe.call, cfg, t0.Add(31*time.Minute))
	if out.Action != realityFailoverFailback || out.To != "main.example.com:443" {
		t.Fatalf("开关开启且冷却已过应切回主目标，实际动作 %q to=%q", out.Action, out.To)
	}
}

// TestRealityFailoverSpareServerName：serverNames 不动，除非备用自带 server_name 且当前为空。
func TestRealityFailoverSpareServerName(t *testing.T) {
	out := realityFailoverOutcome{}
	applySpareServerName(&out, []string{"a.com"}, realitySpare{Dest: "s:443", ServerName: "b.com"})
	if out.SetServerNames {
		t.Fatal("当前 serverNames 非空时不应被备用覆盖")
	}
	out = realityFailoverOutcome{}
	applySpareServerName(&out, nil, realitySpare{Dest: "s:443", ServerName: "b.com"})
	if !out.SetServerNames || len(out.NewServerNames) != 1 || out.NewServerNames[0] != "b.com" {
		t.Fatalf("serverNames 为空时应采用备用自带的 server_name，实际 %+v", out)
	}
	out = realityFailoverOutcome{}
	applySpareServerName(&out, nil, realitySpare{Dest: "s:443"})
	if out.SetServerNames {
		t.Fatal("备用没带 server_name 时不应写 serverNames")
	}
}

// TestParseRealityFailoverStream：只认 reality 入站，正确解析 dest / serverNames / targetSpares。
func TestParseRealityFailoverStream(t *testing.T) {
	stream := `{"security":"reality","realitySettings":{"dest":"main.com:443","serverNames":["a.com"],"targetSpares":[{"dest":"s1.com:443","serverName":"s1.com"},{"dest":"s2.com:443"}]}}`
	dest, names, spares, ok := parseRealityFailoverStream(stream)
	if !ok || dest != "main.com:443" || len(names) != 1 || len(spares) != 2 || spares[0].ServerName != "s1.com" {
		t.Fatalf("解析结果不对: ok=%v dest=%q names=%v spares=%v", ok, dest, names, spares)
	}
	if _, _, _, ok := parseRealityFailoverStream(`{"security":"tls"}`); ok {
		t.Fatal("非 reality 入站不应被当作切换目标")
	}
	if _, _, _, ok := parseRealityFailoverStream(`not json`); ok {
		t.Fatal("非法 JSON 应返回 false")
	}
}

// TestRewriteRealityDest：只改 dest（可选 serverNames），其余字段原样保留。
func TestRewriteRealityDest(t *testing.T) {
	stream := `{"security":"reality","network":"tcp","realitySettings":{"dest":"old:443","serverNames":["a.com"],"publicKey":"PK"}}`
	got, err := rewriteRealityDest(stream, "new:443", false, nil)
	if err != nil {
		t.Fatalf("重写失败: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("重写结果不是合法 JSON: %v", err)
	}
	rs := doc["realitySettings"].(map[string]any)
	if rs["dest"] != "new:443" {
		t.Fatalf("dest 未更新: %v", rs["dest"])
	}
	if rs["publicKey"] != "PK" {
		t.Fatalf("其它字段被破坏: publicKey=%v", rs["publicKey"])
	}
	// serverNames 未要求改动时保持原值
	names := rs["serverNames"].([]any)
	if len(names) != 1 || names[0] != "a.com" {
		t.Fatalf("serverNames 被意外改动: %v", rs["serverNames"])
	}
}

// ─────────── 集成：真库验证「切换落库 + bump + 审计」───────────

// TestRealityFailoverIntegrationSwitch（验收 ①③ 落库侧）：
// 连续失败达阈值后，stream_settings.dest 改写、bump 被调用、operation_logs 落一条 reality-failover。
func TestRealityFailoverIntegrationSwitch(t *testing.T) {
	db := newStd02TaskDB(t, "reality_failover")
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	mustExecTask(t, db, `INSERT INTO nodes (id, name, host, driver_type, enabled) VALUES (1,'n1','1.1.1.1','xray',1)`)
	stream := `{"security":"reality","realitySettings":{"dest":"dead.example.com:443","serverNames":["a.com"],"shortIds":["ab"],"publicKey":"PK","targetSpares":[{"dest":"spare1.com:443"}]}}`
	mustExecTask(t, db, `INSERT INTO xray_inbounds (id, node_id, tag, protocol, port, stream_settings, enabled)
		VALUES (10,1,'in-443','vless',443,?,1)`, stream)

	probe := &fakeProbe{up: map[string]bool{"spare1.com:443": true}}
	bumped := 0
	deps := CommandDeps{
		DB:                 db,
		Now:                func() time.Time { return now },
		Logf:               func(string, ...any) {},
		ProbeRealityTarget: probe.call,
		BumpConfigVersion: func(context.Context, uint64) (int64, error) {
			bumped++
			return 1, nil
		},
	}
	r := NewCommandRunner(deps).(*commandRunner)

	// 第一次、第二次探测失败不应切换。
	for i := 0; i < 2; i++ {
		if err := r.Run(ctx, "xray:reality-failover", nil); err != nil {
			t.Fatalf("第 %d 轮失败: %v", i+1, err)
		}
	}
	if got := destOf(t, db, 10); got != "dead.example.com:443" {
		t.Fatalf("未达阈值不应切换，dest=%q", got)
	}

	// 第三次：应切换。
	if err := r.Run(ctx, "xray:reality-failover", nil); err != nil {
		t.Fatalf("第三轮失败: %v", err)
	}
	if got := destOf(t, db, 10); got != "spare1.com:443" {
		t.Fatalf("连续 3 次失败后应切到 spare1，实际 dest=%q", got)
	}
	if bumped != 1 {
		t.Fatalf("切换应 bump 配置版本 1 次，实际 %d", bumped)
	}
	if n := countRows(t, db, `SELECT COUNT(*) FROM operation_logs WHERE action='reality-failover' AND status=200`); n != 1 {
		t.Fatalf("应写 1 条 reality-failover 审计，实际 %d", n)
	}
	// 冷却期：再跑一轮，备用可用 → 不动作，不重复 bump。
	if err := r.Run(ctx, "xray:reality-failover", nil); err != nil {
		t.Fatalf("第四轮失败: %v", err)
	}
	if bumped != 1 {
		t.Fatalf("冷却期/正常态不应重复 bump，实际 %d 次", bumped)
	}
}

// TestRealityFailoverIntegrationNoSpareWarns（验收 ② 落库侧）：备用全挂 → dest 不变，落一条告警。
func TestRealityFailoverIntegrationNoSpareWarns(t *testing.T) {
	db := newStd02TaskDB(t, "reality_failover_warn")
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	mustExecTask(t, db, `INSERT INTO nodes (id, name, host, driver_type, enabled) VALUES (1,'n1','1.1.1.1','xray',1)`)
	stream := `{"security":"reality","realitySettings":{"dest":"dead.example.com:443","targetSpares":[{"dest":"spare1.com:443"}]}}`
	mustExecTask(t, db, `INSERT INTO xray_inbounds (id, node_id, tag, protocol, port, stream_settings, enabled)
		VALUES (10,1,'in-443','vless',443,?,1)`, stream)

	probe := &fakeProbe{up: map[string]bool{}} // 全挂
	r := NewCommandRunner(CommandDeps{
		DB:                 db,
		Now:                func() time.Time { return now },
		Logf:               func(string, ...any) {},
		ProbeRealityTarget: probe.call,
	}).(*commandRunner)

	for i := 0; i < 3; i++ {
		if err := r.Run(ctx, "xray:reality-failover", nil); err != nil {
			t.Fatalf("第 %d 轮失败: %v", i+1, err)
		}
	}
	if got := destOf(t, db, 10); got != "dead.example.com:443" {
		t.Fatalf("备用全不可用不应切换，dest=%q", got)
	}
	if n := countRows(t, db, `SELECT COUNT(*) FROM operation_logs WHERE action='reality-failover' AND status=500`); n != 1 {
		t.Fatalf("应写 1 条告警审计，实际 %d", n)
	}
}

// destOf 读入站当前 dest。
func destOf(t *testing.T, db *sql.DB, inboundID int64) string {
	t.Helper()
	var stream string
	if err := db.QueryRow("SELECT COALESCE(stream_settings,'') FROM xray_inbounds WHERE id = ?", inboundID).Scan(&stream); err != nil {
		t.Fatalf("读入站失败: %v", err)
	}
	dest, _, _, ok := parseRealityFailoverStream(stream)
	if !ok {
		t.Fatalf("入站 stream_settings 解析失败: %s", stream)
	}
	return dest
}
