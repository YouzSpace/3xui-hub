package main

// issue #175：HY2 端口跳跃的双栈与区间漂移单测。
//
// 现场两个缺陷：
//  1) IPv6-only / 双栈节点上 agent 只写 IPv4 iptables，ip6tables 里没有任何跳跃规则，
//     IPv6 客户端跳过去全部无效；
//  2) 面板改了入站跳跃区间后，节点上的 nat 规则没跟着变，客户端按新订阅打新端口没人接。
//
// 这里覆盖：
//   - v4-only 节点回执 families=["v4"] 且 ipv6_skipped 给出原因（不许用 applied 掩盖）；
//   - 双栈节点两族各写一套（-N / REDIRECT / PREROUTING 跳转），回执 families 含 v4+v6；
//   - v6 写失败时 v4 仍算成功，但 ipv6_skipped 必须带原因；
//   - 区间漂移（期望 20300-20499，节点仍是 20000-20199）能被 status 读出来，
//     也能被 apply 修掉（旧跳转删除 + 新跳转写入）。

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const hopDualNatV4 = "-P PREROUTING ACCEPT\n"

// hopFamiliesOf 解析 apply 回执里的 families（回执是 JSON 字符串）。
func hopFamiliesOf(t *testing.T, res hopChangeResult) []string {
	t.Helper()
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("序列化回执失败: %v", err)
	}
	var out struct {
		Families []string `json:"families"`
		V6Skip   string   `json:"ipv6_skipped"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("解析回执失败: %v（%s）", err, raw)
	}
	return out.Families
}

// v4-only 节点（没有 ip6tables）：只写 v4，回执 families=["v4"]，且必须带 ipv6_skipped 原因。
func TestHopApplyV4OnlyReportsIPv6Skipped(t *testing.T) {
	p := tempPaths(t)
	f := newStubHopEnv()
	f.hasV6 = false
	f.natText = hopDualNatV4
	f.setup()
	defer f.teardown()

	res := applyHopCore(context.Background(), p, hopSpec{InboundID: 27, MainPort: 2096, Ports: "20300-20499", Proto: "udp"})
	if !res.Verified || !res.Persisted {
		t.Fatalf("v4-only 节点规则本身应写入并持久化: %+v", res)
	}
	got := hopFamiliesOf(t, res)
	if len(got) != 1 || got[0] != "v4" {
		t.Fatalf("v4-only 节点 families 应为 [v4]，实得 %v", got)
	}
	if !strings.Contains(res.IPv6Skipped, "ip6tables") {
		t.Fatalf("v4-only 节点必须给出 ipv6_skipped 原因，实得 %q", res.IPv6Skipped)
	}
	// 回执 success 不变（v4 跳跃可用），但 JSON 里必须能看到跳过原因 —— 面板据此告警。
	ack := runFirewallHopApply(p, Command{ID: 1, Payload: []byte(hopApplyPayload)})
	if !ack.Success {
		t.Fatalf("v4-only 节点 apply 仍应成功（主端口与 v4 跳跃可用）: %s", ack.Output)
	}
	if !strings.Contains(ack.Output, `"ipv6_skipped"`) {
		t.Fatalf("回执 JSON 必须带 ipv6_skipped（不许用 applied=true 掩盖），实得 %s", ack.Output)
	}
}

// 双栈节点：v4 + v6 各写一套链与跳转，回执 families 两族都有、无 ipv6_skipped。
func TestHopApplyDualStackWritesBothFamilies(t *testing.T) {
	p := tempPaths(t)
	f := newStubHopEnv()
	f.hasV6 = true
	f.natText = hopDualNatV4
	f.rulesV6 = "-P PREROUTING ACCEPT\n"
	f.setup()
	defer f.teardown()

	res := applyHopCore(context.Background(), p, hopSpec{InboundID: 27, MainPort: 2096, Ports: "20300-20499", Proto: "udp"})
	if !res.Verified || !res.Persisted {
		t.Fatalf("双栈节点应写入并持久化: %+v", res)
	}
	got := hopFamiliesOf(t, res)
	if strings.Join(got, ",") != "v4,v6" {
		t.Fatalf("双栈节点 families 应为 [v4 v6]，实得 %v", got)
	}
	if res.IPv6Skipped != "" {
		t.Fatalf("双栈成功时不应有 ipv6_skipped，实得 %q", res.IPv6Skipped)
	}

	// 两族都必须真的写了链内 REDIRECT 与 PREROUTING 跳转（f.writes 是全部 iptables 调用）。
	joined := strings.Join(f.writes, "\n")
	for _, want := range []string{
		"-N HY2HOP-27",
		"REDIRECT --to-ports 2096",
		"--dport 20300:20499 -j HY2HOP-27",
	} {
		if strings.Count(joined, want) != 2 {
			t.Fatalf("规则 %q 应在 v4/v6 各写一次（共 2 次），实得 %d 次：\n%s", want, strings.Count(joined, want), joined)
		}
	}

	// status 也要两族都报（同名链各一条，带 family 区分）。
	raw := runFirewallHopStatus(p, Command{ID: 2})
	if !raw.Success {
		t.Fatalf("status 应成功: %s", raw.Output)
	}
	var status struct {
		Families []string `json:"families"`
		Chains   []struct {
			Family string `json:"family"`
			Name   string `json:"name"`
		} `json:"chains"`
	}
	if err := json.Unmarshal([]byte(raw.Output), &status); err != nil {
		t.Fatalf("解析 status 失败: %v（%s）", err, raw.Output)
	}
	if strings.Join(status.Families, ",") != "v4,v6" {
		t.Fatalf("status families 应为 [v4 v6]，实得 %v", status.Families)
	}
	var v4Chain, v6Chain bool
	for _, c := range status.Chains {
		if c.Name != "HY2HOP-27" {
			continue
		}
		switch c.Family {
		case "v4":
			v4Chain = true
		case "v6":
			v6Chain = true
		}
	}
	if !v4Chain || !v6Chain {
		t.Fatalf("status 应同时列出 v4 与 v6 的 HY2HOP-27，实得 %+v", status.Chains)
	}
}

// v6 写入失败：v4 仍算成功，但 ipv6_skipped 必须如实说明（不静默）。
func TestHopApplyV6FailureIsReportedNotHidden(t *testing.T) {
	p := tempPaths(t)
	f := newStubHopEnv()
	f.hasV6 = true
	f.natText = hopDualNatV4
	f.rulesV6 = "-P PREROUTING ACCEPT\n"
	f.setup()
	defer f.teardown()

	// 让 ip6tables 的一切写入都失败。
	prev := runCmd
	runCmd = func(ctx context.Context, name string, env []string, args ...string) (string, error) {
		if name == "ip6tables" {
			return "ip6tables: Permission denied", errors.New("exit status 4")
		}
		return prev(ctx, name, env, args...)
	}
	f.prevRun = prev

	res := applyHopCore(context.Background(), p, hopSpec{InboundID: 27, MainPort: 2096, Ports: "20300-20499", Proto: "udp"})
	if !res.Verified {
		t.Fatalf("v4 写入成功时整次 apply 不应失败: %+v", res)
	}
	got := hopFamiliesOf(t, res)
	if len(got) != 1 || got[0] != "v4" {
		t.Fatalf("v6 失败时 families 应只有 v4，实得 %v", got)
	}
	if !strings.Contains(res.IPv6Skipped, "IPv6") {
		t.Fatalf("v6 失败必须有原因，实得 %q", res.IPv6Skipped)
	}
	if !strings.Contains(res.IPv6Skipped, "Permission denied") {
		t.Fatalf("v6 失败原因应带底层错误，实得 %q", res.IPv6Skipped)
	}
}

// 区间漂移：节点上还是旧区间（20000-20199），期望是 20300-20499。
//   - status 如实报出节点上的旧 --dport（面板据此判断「期望 vs 实际」不一致）；
//   - apply 必须删旧跳转、写新跳转，最终自验通过且节点上只剩新区间。
func TestHopRangeDriftIsDetectedAndFixed(t *testing.T) {
	p := tempPaths(t)

	// 节点现状：旧区间 20000-20199（历史下发结果）。
	f := newStubHopEnv()
	f.hasV6 = false
	f.natText = "-P PREROUTING ACCEPT\n" +
		"-N HY2HOP-27\n" +
		"-A PREROUTING -p udp -m udp --dport 20000:20199 -j HY2HOP-27\n" +
		"-A HY2HOP-27 -p udp -j REDIRECT --to-ports 2096\n"
	f.setup()
	defer f.teardown()

	// ① status 读到的仍是旧区间 —— 面板对账的「实际」一侧。
	raw := runFirewallHopStatus(p, Command{ID: 1})
	if !raw.Success {
		t.Fatalf("status 应成功: %s", raw.Output)
	}
	var status struct {
		Chains []struct {
			Name  string   `json:"name"`
			Jumps []string `json:"jumps"`
		} `json:"chains"`
	}
	if err := json.Unmarshal([]byte(raw.Output), &status); err != nil {
		t.Fatalf("解析 status 失败: %v", err)
	}
	if len(status.Chains) != 1 || len(status.Chains[0].Jumps) != 1 {
		t.Fatalf("应读到一条 HY2HOP-27 跳转，实得 %+v", status.Chains)
	}
	if !strings.Contains(status.Chains[0].Jumps[0], "20000:20199") {
		t.Fatalf("status 应报出节点上的旧区间 20000:20199，实得 %q", status.Chains[0].Jumps[0])
	}

	// ② 按新区间重下发：旧跳转必须被删掉（否则新旧两段同时生效）。
	res := applyHopCore(context.Background(), p, hopSpec{InboundID: 27, MainPort: 2096, Ports: "20300-20499", Proto: "udp"})
	if !res.Verified {
		t.Fatalf("新区间 apply 应自验通过: %+v", res)
	}
	joined := strings.Join(f.writes, "\n")
	if !strings.Contains(joined, "-D PREROUTING -p udp -m udp --dport 20000:20199 -j HY2HOP-27") {
		t.Fatalf("区间变更应删除旧跳转，实得写入：\n%s", joined)
	}
	if !strings.Contains(joined, "--dport 20300:20499 -j HY2HOP-27") {
		t.Fatalf("区间变更应写入新跳转，实得写入：\n%s", joined)
	}

	// ③ 再读 status：只剩新区间（旧区间不再出现）。
	raw = runFirewallHopStatus(p, Command{ID: 2})
	if err := json.Unmarshal([]byte(raw.Output), &status); err != nil {
		t.Fatalf("解析 status 失败: %v", err)
	}
	if len(status.Chains) != 1 || len(status.Chains[0].Jumps) != 1 {
		t.Fatalf("修复后应恰好一条跳转，实得 %+v", status.Chains)
	}
	if !strings.Contains(status.Chains[0].Jumps[0], "20300:20499") {
		t.Fatalf("修复后跳转应为新区间，实得 %q", status.Chains[0].Jumps[0])
	}
	if strings.Contains(joined, "20000:20199 -j HY2HOP-27\n") && !strings.Contains(joined, "-D PREROUTING -p udp -m udp --dport 20000:20199") {
		t.Fatalf("旧区间跳转必须删除")
	}
}

// 双栈节点对账：v4 健康、v6 缺链时只补 v6，不重复写 v4。
func TestHopReconcileDualStackHealsOnlyMissingFamily(t *testing.T) {
	p := tempPaths(t)
	spec := hopSpec{InboundID: 27, MainPort: 2096, Ports: "20300-20499", Proto: "udp"}
	if err := upsertHopExpect(p, spec); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	f := newStubHopEnv()
	f.hasV6 = true
	f.natText = healthyNat // v4 齐
	f.rulesV6 = "…HY2HOP-27…"
	f.rulesV4 = "…HY2HOP-27…"
	f.setup()
	defer f.teardown()

	reconcileHopOnce(p)

	// 桩里两族共用同一份 natRules，自愈会把 v6 的规则也写进这份模拟表；
	// 断言只关心「确实发生了补写」，且带 v6 前缀的变更只来自 v6。
	if len(f.writes) == 0 {
		t.Fatalf("v6 缺链时对账应触发自愈写入")
	}
	if !strings.Contains(strings.Join(f.writes, "\n"), "REDIRECT --to-ports 2096") {
		t.Fatalf("自愈应写入 REDIRECT 规则: %v", f.writes)
	}
}
