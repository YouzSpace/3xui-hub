package main

// hop 持久化强化与期望状态对账的单测（纯逻辑，不碰系统命令）。
// 覆盖：expect 文件增删改、persistEnabled 输出分类（systemctl 桩）、
// rulesV4Contains 落盘验证、reconcileHopOnce 的判定与自愈触发（iptables 桩）。

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// ── 期望状态文件 ────────────────────────────────────────────

func tempPaths(t *testing.T) Paths {
	t.Helper()
	dir := t.TempDir()
	return Paths{Dir: dir, State: filepath.Join(dir, "state.json")}
}

func TestUpsertAndRemoveHopExpect(t *testing.T) {
	p := tempPaths(t)

	// 空 → 读出来没有 spec
	if exp := loadHopExpect(p); len(exp.Specs) != 0 {
		t.Fatalf("空目录应有 0 条期望，实得 %d", len(exp.Specs))
	}

	specA := hopSpec{InboundID: 27, MainPort: 2096, Ports: "20300-20499", Proto: "udp"}
	specB := hopSpec{InboundID: 33, MainPort: 56123, Ports: "20000-20199", Proto: "udp"}

	if err := upsertHopExpect(p, specA); err != nil {
		t.Fatalf("upsert A: %v", err)
	}
	if err := upsertHopExpect(p, specB); err != nil {
		t.Fatalf("upsert B: %v", err)
	}
	exp := loadHopExpect(p)
	if len(exp.Specs) != 2 {
		t.Fatalf("应有 2 条期望，实得 %d: %+v", len(exp.Specs), exp.Specs)
	}

	// 同 inbound_id 覆盖：主端口改了应替换而非追加
	specA2 := specA
	specA2.MainPort = 2097
	if err := upsertHopExpect(p, specA2); err != nil {
		t.Fatalf("upsert A2: %v", err)
	}
	exp = loadHopExpect(p)
	if len(exp.Specs) != 2 {
		t.Fatalf("覆盖后仍应 2 条，实得 %d", len(exp.Specs))
	}
	for _, s := range exp.Specs {
		if s.InboundID == 27 && s.MainPort != 2097 {
			t.Fatalf("入站 27 主端口应被覆盖为 2097，实得 %d", s.MainPort)
		}
	}

	// remove 掉不存在的 id → 无错且无变化
	if err := removeHopExpect(p, 999); err != nil {
		t.Fatalf("remove 不存在的 id 不应报错: %v", err)
	}
	if exp = loadHopExpect(p); len(exp.Specs) != 2 {
		t.Fatalf("remove 不存在的 id 后仍应 2 条，实得 %d", len(exp.Specs))
	}

	// remove 真实存在的 id
	if err := removeHopExpect(p, 27); err != nil {
		t.Fatalf("remove 27: %v", err)
	}
	exp = loadHopExpect(p)
	if len(exp.Specs) != 1 || exp.Specs[0].InboundID != 33 {
		t.Fatalf("remove 后应只剩入站 33，实得 %+v", exp.Specs)
	}
}

// ── persistEnabled：systemctl is-enabled 输出分类 ───────────

func TestPersistEnabledClassifiesSystemctlOutput(t *testing.T) {
	prevRun, prevBin := runCmd, binExists
	restore := func() { runCmd, binExists = prevRun, prevBin }

	cases := []struct {
		out  string
		err  error
		want bool
	}{
		{"enabled", nil, true},
		{"enabled-runtime", nil, true},
		{"disabled", nil, false}, // S1 事故形态
		{"static", nil, false},
		{"masked", nil, false},
		{"", context.DeadlineExceeded, false}, // 命令失败一律视为未启用
	}
	for _, c := range cases {
		runCmd = func(ctx context.Context, name string, env []string, args ...string) (string, error) {
			return c.out, c.err
		}
		binExists = func(name string) bool { return true } // 绕开 Windows 无 systemctl
		got := persistEnabled(context.Background())
		if got != c.want {
			t.Errorf("is-enabled=%q err=%v → persistEnabled=%v，期望 %v", c.out, c.err, got, c.want)
		}
	}
	restore()
}

// ── rulesV4Contains：落盘验证 ───────────────────────────────

func TestRulesV4Contains(t *testing.T) {
	prev := rulesV4Read
	restore := func() { rulesV4Read = prev }

	withFile := []byte("…" + "HY2HOP-27" + "…")
	rulesV4Read = func() ([]byte, error) { return withFile, nil }
	if !rulesV4Contains("HY2HOP-27") {
		t.Fatalf("文件含链名时应为 true")
	}
	if rulesV4Contains("HY2HOP-28") {
		t.Fatalf("文件不含链名时应为 false")
	}

	rulesV4Read = func() ([]byte, error) { return nil, os.ErrNotExist }
	if rulesV4Contains("HY2HOP-27") {
		t.Fatalf("文件缺失时应为 false")
	}
	restore()
}

// ── reconcileHopOnce：判定与自愈触发 ────────────────────────

const healthyNat = "-P PREROUTING ACCEPT\n" +
	"-N HY2HOP-27\n" +
	"-A PREROUTING -p udp -m udp --dport 20300:20499 -j HY2HOP-27\n" +
	"-A HY2HOP-27 -p udp -j REDIRECT --to-ports 2096\n"

// stubHopEnv 全面桩化对账依赖：iptables 探测/读写、systemctl、rules.v4 读取。
type stubHopEnv struct {
	enableSvc   bool     // systemctl is-enabled 返回 enabled？
	noSystemctl bool     // 节点没有 systemctl（容器部署）
	enableFail  bool     // systemctl enable 失败
	natText     string   // iptables -t nat -S 输出
	rulesV4     string   // rules.v4 内容（空 = 读取失败）
	enableCalls int      // systemctl enable 调用次数
	writes      []string // 写入型 iptables 调用记录
	prevRun     cmdRunner
	prevDetect  func(context.Context) hopBackend
	prevDetect6 func(context.Context) hopBackend
	prevRead    func() ([]byte, error)
	prevFile    func(hopFamily) ([]byte, error)
	prevBin     func(string) bool
	// ip6tables 开关：默认关闭（这些老用例都是 IPv4-only 节点，行为应与 #175 之前一致）。
	hasV6     bool
	natTextV6 string // ip6tables -t nat -S 输出（v6 运行态，与 v4 独立）
	rulesV6   string // rules.v6 内容（空 = 读取失败）

	natRules     []iptablesRule // v4 运行态（iptables 写入的增量模拟）
	natRulesV6   []iptablesRule // v6 运行态（ip6tables 写入的增量模拟）
	persistSaves int            // netfilter-persistent save 调用次数
}

// applyIptablesWrite 在桩的 nat 规则表上模拟一次写入（-N / -F / -X / -A / -D）。
// 只覆盖 hop.go 会发出的形态，够对账与 remove 测试用。
func (f *stubHopEnv) applyIptablesWrite(family hopFamily, args []string) {
	rules := &f.natRules
	if family == familyV6 {
		rules = &f.natRulesV6
	}
	rest := args
	if len(rest) >= 2 && rest[0] == "-t" && rest[1] == "nat" {
		rest = rest[2:]
	}
	if len(rest) < 2 {
		return
	}
	op, chain := rest[0], rest[1]
	switch op {
	case "-N":
		*rules = append(*rules, iptablesRule{Action: "-N", Chain: chain, Raw: "-N " + chain})
	case "-F":
		kept := (*rules)[:0]
		for _, r := range *rules {
			if !(r.Action == "-A" && r.Chain == chain) {
				kept = append(kept, r)
			}
		}
		*rules = kept
	case "-X":
		kept := (*rules)[:0]
		for _, r := range *rules {
			if r.Chain != chain {
				kept = append(kept, r)
			}
		}
		*rules = kept
	case "-A":
		rule := iptablesRule{Action: "-A", Chain: chain}
		if len(rest) > 2 {
			rule.Args = append([]string{}, rest[2:]...)
		}
		*rules = append(*rules, rule)
	case "-D":
		rule := iptablesRule{Action: "-A", Chain: chain}
		if len(rest) > 2 {
			rule.Args = append([]string{}, rest[2:]...)
		}
		for i, r := range *rules {
			if r.Action == rule.Action && r.Chain == rule.Chain && strings.Join(r.Args, " ") == strings.Join(rule.Args, " ") {
				*rules = append((*rules)[:i], (*rules)[i+1:]...)
				break
			}
		}
	}
}

// joinIptablesS 把桩里的规则表渲染成 iptables -S 风格的文本。
func joinIptablesS(rules []iptablesRule) string {
	var b strings.Builder
	for _, r := range rules {
		b.WriteString(r.Action)
		b.WriteString(" ")
		b.WriteString(r.Chain)
		if len(r.Args) > 0 {
			b.WriteString(" ")
			b.WriteString(strings.Join(r.Args, " "))
		}
		b.WriteString("\n")
	}

	return b.String()
}

func newStubHopEnv() *stubHopEnv {
	return &stubHopEnv{enableSvc: true, natText: healthyNat, rulesV4: "…HY2HOP-27…"}
}

func (f *stubHopEnv) setup() {
	f.prevRun = runCmd
	f.prevDetect = iptablesDetect
	f.prevDetect6 = ip6tablesDetect
	f.prevRead = rulesV4Read
	f.prevFile = rulesFileRead
	f.prevBin = binExists

	iptablesDetect = func(ctx context.Context) hopBackend {
		return hopBackend{Name: "iptables-nft", Bin: "iptables"}
	}
	ip6tablesDetect = func(ctx context.Context) hopBackend {
		if !f.hasV6 {
			return hopBackend{}
		}
		return hopBackend{Name: "iptables-nft", Bin: "ip6tables"}
	}
	rulesFileRead = func(family hopFamily) ([]byte, error) {
		if family == familyV6 {
			if f.rulesV6 == "" {
				return nil, os.ErrNotExist
			}
			return []byte(f.rulesV6), nil
		}
		if f.rulesV4 == "" {
			return nil, os.ErrNotExist
		}
		return []byte(f.rulesV4), nil
	}
	binExists = func(name string) bool { return !(f.noSystemctl && name == "systemctl") }
	rulesV4Read = func() ([]byte, error) {
		if f.rulesV4 == "" {
			return nil, os.ErrNotExist
		}
		return []byte(f.rulesV4), nil
	}
	f.natRules = parseIptablesS(f.natText)
	f.natRulesV6 = parseIptablesS(f.natTextV6)
	runCmd = func(ctx context.Context, name string, env []string, args ...string) (string, error) {
		switch name {
		case "iptables", "ip6tables":
			family := familyV4
			rules := &f.natRules
			if name == "ip6tables" {
				family = familyV6
				rules = &f.natRulesV6
			}
			// 跳过 -w（iptRun 会加），方便按 "-t nat -S" 前缀识别读调用。
			if len(args) > 0 && args[0] == "-w" {
				args = args[1:]
			}
			if len(args) == 3 && args[0] == "-t" && args[1] == "nat" && args[2] == "-S" {
				return joinIptablesS(*rules), nil
			}
			joined := strings.Join(args, " ")
			if family == familyV6 {
				joined = "[ip6tables] " + joined
			}
			f.writes = append(f.writes, joined)
			f.applyIptablesWrite(family, args)
			return "", nil
		case "systemctl":
			if len(args) >= 1 && args[0] == "is-enabled" {
				if f.enableSvc {
					return "enabled", nil
				}
				return "disabled", context.DeadlineExceeded
			}
			if len(args) >= 1 && args[0] == "enable" {
				f.enableCalls++
				if f.enableFail {
					return "Failed to enable unit: unit not found", errors.New("exit status 1")
				}
				f.enableSvc = true
			}
			return "", nil
		case "netfilter-persistent":
			f.persistSaves++
			// save 同时写 rules.v4 与 rules.v6（两族运行态各自落盘）。
			if f.rulesV4 != "" {
				f.rulesV4 = joinIptablesS(f.natRules)
			}
			if f.rulesV6 != "" {
				f.rulesV6 = joinIptablesS(f.natRulesV6)
			}
			return "", nil // save 成功
		}
		return f.prevRun(ctx, name, env, args...)
	}
}

func (f *stubHopEnv) teardown() {
	runCmd = f.prevRun
	iptablesDetect = f.prevDetect
	ip6tablesDetect = f.prevDetect6
	rulesV4Read = f.prevRead
	rulesFileRead = f.prevFile
	binExists = f.prevBin
}

func TestReconcileSkipsWhenNothingExpected(t *testing.T) {
	p := tempPaths(t)
	f := newStubHopEnv()
	f.setup()
	defer f.teardown()

	reconcileHopOnce(p) // 没有 expect 文件 → 什么都不做
	if len(f.writes) != 0 {
		t.Fatalf("无期望状态不应有任何写入: %v", f.writes)
	}
}

func TestReconcileHealthyStateDoesNothing(t *testing.T) {
	p := tempPaths(t)
	spec := hopSpec{InboundID: 27, MainPort: 2096, Ports: "20300-20499", Proto: "udp"}
	if err := upsertHopExpect(p, spec); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	f := newStubHopEnv() // 全绿：运行态规则齐 + rules.v4 有链 + 服务 enabled
	f.setup()
	defer f.teardown()

	reconcileHopOnce(p)
	if len(f.writes) != 0 {
		t.Fatalf("健康状态不应触发自愈写入: %v", f.writes)
	}
	if f.enableCalls != 0 {
		t.Fatalf("健康状态不应触发 enable: %d", f.enableCalls)
	}
}

func TestReconcileMissingRuleTriggersSelfHeal(t *testing.T) {
	p := tempPaths(t)
	spec := hopSpec{InboundID: 27, MainPort: 2096, Ports: "20300-20499", Proto: "udp"}
	if err := upsertHopExpect(p, spec); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	f := newStubHopEnv()
	f.natText = "-P PREROUTING ACCEPT\n" // 运行态什么都没有
	f.setup()
	defer f.teardown()

	reconcileHopOnce(p)

	joined := strings.Join(f.writes, "\n")
	if !strings.Contains(joined, "-N HY2HOP-27") {
		t.Fatalf("缺链时对账应重放 apply（-N 建链缺失）")
	}
	if !strings.Contains(joined, "REDIRECT --to-ports 2096") {
		t.Fatalf("缺链时对账应重放 apply（链内 REDIRECT 缺失）")
	}
	if !strings.Contains(joined, "--dport 20300:20499") {
		t.Fatalf("缺链时对账应重放 apply（PREROUTING 跳转缺失）")
	}
}

func TestReconcileDisabledServiceTriggersSelfHeal(t *testing.T) {
	p := tempPaths(t)
	spec := hopSpec{InboundID: 27, MainPort: 2096, Ports: "20300-20499", Proto: "udp"}
	if err := upsertHopExpect(p, spec); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	f := newStubHopEnv()
	f.enableSvc = false // S1 事故形态：规则在、落盘在、服务没启用
	f.setup()
	defer f.teardown()

	reconcileHopOnce(p)

	if f.enableCalls == 0 {
		t.Fatalf("服务未启用时对账应触发 enable")
	}
	// 规则运行态是齐的，自愈走幂等 apply：可能不产生写入（plan 全 false），
	// 但必须完成 save+enable。enable 已断言；写不写入不重要。
}

func TestReconcileNoIptablesEnvironmentIsNoop(t *testing.T) {
	p := tempPaths(t)
	spec := hopSpec{InboundID: 27, MainPort: 2096, Ports: "20300-20499", Proto: "udp"}
	if err := upsertHopExpect(p, spec); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	prevDetect := iptablesDetect
	iptablesDetect = func(ctx context.Context) hopBackend { return hopBackend{} } // 无 iptables
	defer func() { iptablesDetect = prevDetect }()

	reconcileHopOnce(p) // 不 panic、无副作用
}

// ── remove 持久化：方向与 apply 相反 ────────────────────────

// remove 成功后必须 Persisted=true，且 save 写回的 rules.v4 里不再有该链条目，
// 期望状态文件里该入站也被删除（否则重启/重连对账会把规则加回来）。
func TestRemoveHopCorePersistsDeletion(t *testing.T) {
	p := tempPaths(t)
	spec := hopSpec{InboundID: 27, MainPort: 2096, Ports: "20300-20499", Proto: "udp"}
	if err := upsertHopExpect(p, spec); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	f := newStubHopEnv() // nat 表里有 HY2HOP-27 与跳转，save 会把删后的运行态写回 rules.v4
	f.setup()
	defer f.teardown()

	res := removeHopCore(context.Background(), 27)
	if !res.Verified {
		t.Fatalf("remove 后应 verified: %+v", res)
	}
	if !res.Persisted {
		t.Fatalf("remove 后应 persisted=true，实得 false（reason=%q）", res.Reason)
	}
	if f.persistSaves == 0 {
		t.Fatalf("remove 应调用 netfilter-persistent save")
	}
	if strings.Contains(f.rulesV4, "HY2HOP-27") {
		t.Fatalf("save 后 rules.v4 不应再有 HY2HOP-27，实得:\n%s", f.rulesV4)
	}
	if got := loadHopExpect(p); len(got.Specs) != 1 {
		t.Fatalf("removeHopCore 本身不动 expect，实得 %+v", got.Specs)
	}

	// 走面板指令路径：Success 必须为 true，且期望文件里的入站条目被删除。
	payload := []byte(`{"inbound_id":27}`)
	ack := runFirewallHopRemove(p, Command{ID: 1, Payload: payload})
	if !ack.Success {
		t.Fatalf("firewall_hop_remove 应成功，实得 success=false output=%s", ack.Output)
	}
	if got := loadHopExpect(p); len(got.Specs) != 0 {
		t.Fatalf("remove 成功后 hop_expect.json 里该入站条目应被删除，实得 %+v", got.Specs)
	}
}

// 落盘文件里仍残留该链条目时必须判失败（删不掉就不能悄悄清 expect）。
func TestRemoveHopCoreFailsWhenRulesV4StillContainsChain(t *testing.T) {
	f := newStubHopEnv()
	// save 不更新 rules.v4（模拟 save 命令成功但删除未写入）。
	f.rulesV4 = healthyNat
	f.setup()
	defer f.teardown()
	// 让 save 后的写回变成空操作：把 rulesV4Read 指向固定内容。
	rulesV4Read = func() ([]byte, error) { return []byte(healthyNat), nil }

	res := removeHopCore(context.Background(), 27)
	if res.Persisted {
		t.Fatalf("rules.v4 仍含 HY2HOP-27 时不应判 persisted")
	}
	if res.Reason == "" {
		t.Fatalf("应给出落盘验证失败原因")
	}
}

// 落盘文件里含该入站期望 spec，但运行态与 save 内容都已无该链，
// 且同行其它链的规则或注释提到该名字时不误判（按行解析，不做子串匹配）。
func TestRulesV4ContainsEntry(t *testing.T) {
	prev := rulesV4Read
	defer func() { rulesV4Read = prev }()

	cases := []struct {
		text string
		want bool
	}{
		{"*nat\n-N HY2HOP-27\n-A HY2HOP-27 -p udp -j REDIRECT --to-ports 2096\nCOMMIT\n", true},
		{"*nat\n-A PREROUTING -p udp --dport 20300:20499 -j HY2HOP-27\nCOMMIT\n", true},
		{"*nat\n-A HY2HOP-280 -p udp -j REDIRECT --to-ports 2096\nCOMMIT\n", false},
		{"*nat\n# HY2HOP-27 removed\n-A INPUT -j ACCEPT -m comment --comment HY2HOP-27\nCOMMIT\n", false},
		{"", false},
	}
	for _, c := range cases {
		rulesV4Read = func() ([]byte, error) { return []byte(c.text), nil }
		if got := rulesV4ContainsEntry("HY2HOP-27"); got != c.want {
			t.Errorf("rulesV4ContainsEntry(%q)=%v，期望 %v", c.text, got, c.want)
		}
	}
}

// ── apply 持久化：无 systemctl 降级，有 systemctl 严格 ─────

const hopApplyPayload = `{"inbound_id":27,"main_port":2096,"ports":"20300-20499","proto":"udp"}`

// 容器节点（无 systemctl）：规则照常写入并自验，回执成功但 persisted=false，
// 原因明确为 no_systemd —— 不能因为「没法开机恢复」把整次 apply 判失败（老版本行为）。
func TestApplyWithoutSystemctlDegradesToUnpersisted(t *testing.T) {
	p := tempPaths(t)
	f := newStubHopEnv()
	f.noSystemctl = true
	f.natText = "-P PREROUTING ACCEPT\n" // 从零开始，确保规则真的被写入
	f.setup()
	defer f.teardown()

	res := applyHopCore(context.Background(), p, hopSpec{InboundID: 27, MainPort: 2096, Ports: "20300-20499", Proto: "udp"})
	if !res.Verified {
		t.Fatalf("无 systemctl 时规则应写入并自验通过: %+v", res)
	}
	if res.Persisted {
		t.Fatalf("无 systemctl 时不应判 persisted=true")
	}
	if !strings.Contains(res.Reason, "no_systemd") {
		t.Fatalf("回执原因应含 no_systemd，实得 %q", res.Reason)
	}
	joined := strings.Join(f.writes, "\n")
	if !strings.Contains(joined, "-N HY2HOP-27") || !strings.Contains(joined, "REDIRECT --to-ports 2096") {
		t.Fatalf("规则应已写入: %v", f.writes)
	}
	if f.persistSaves == 0 {
		t.Fatalf("仍应尝试 save（有 netfilter-persistent 时）")
	}

	ack := runFirewallHopApply(p, Command{ID: 1, Payload: []byte(hopApplyPayload)})
	if !ack.Success {
		t.Fatalf("无 systemctl 时面板指令应回执成功，实得 output=%s", ack.Output)
	}
	if !strings.Contains(ack.Output, `"persisted":false`) {
		t.Fatalf("回执 JSON 应诚实标注 persisted=false，实得 %s", ack.Output)
	}
}

// 有 systemctl 但 enable 失败：必须仍判失败（S1 修复不能被削弱）。
func TestApplyFailsWhenEnableFails(t *testing.T) {
	p := tempPaths(t)
	f := newStubHopEnv()
	f.enableSvc = false
	f.enableFail = true
	f.natText = "-P PREROUTING ACCEPT\n"
	f.setup()
	defer f.teardown()

	res := applyHopCore(context.Background(), p, hopSpec{InboundID: 27, MainPort: 2096, Ports: "20300-20499", Proto: "udp"})
	if !res.Verified {
		t.Fatalf("规则本身应写入成功: %+v", res)
	}
	if res.Persisted {
		t.Fatalf("enable 失败时不应判 persisted=true")
	}
	if f.enableCalls == 0 {
		t.Fatalf("应尝试 enable")
	}

	ack := runFirewallHopApply(p, Command{ID: 1, Payload: []byte(hopApplyPayload)})
	if ack.Success {
		t.Fatalf("enable 失败时面板指令应回执失败，实得 output=%s", ack.Output)
	}
}

// 有 systemctl 且 enable 正常：persisted=true、回执成功。
func TestApplyPersistsWhenSystemctlHealthy(t *testing.T) {
	p := tempPaths(t)
	f := newStubHopEnv()
	f.enableSvc = false // 未启用 → 走 enable 成功的正常路径
	f.natText = "-P PREROUTING ACCEPT\n"
	f.setup()
	defer f.teardown()

	res := applyHopCore(context.Background(), p, hopSpec{InboundID: 27, MainPort: 2096, Ports: "20300-20499", Proto: "udp"})
	if !res.Verified || !res.Persisted {
		t.Fatalf("systemctl 正常时应 verified+persisted，实得 %+v", res)
	}
	if res.Reason != "" {
		t.Fatalf("正常路径不应带失败原因，实得 %q", res.Reason)
	}
	if f.enableCalls == 0 {
		t.Fatalf("未启用时应调用 enable")
	}

	ack := runFirewallHopApply(p, Command{ID: 1, Payload: []byte(hopApplyPayload)})
	if !ack.Success {
		t.Fatalf("正常路径应回执成功，实得 output=%s", ack.Output)
	}
	if !strings.Contains(ack.Output, `"persisted":true`) {
		t.Fatalf("回执 JSON 应标注 persisted=true，实得 %s", ack.Output)
	}
}

// ── 对账防抖门 ──────────────────────────────────────────────

func TestReconcileGateDebounce(t *testing.T) {
	p := tempPaths(t)
	// 空 expect → reconcileHopOnce 立即返回，门的状态变化可观察
	resetGate := func() { g = reconcileGate{} }

	resetGate()
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runStartupReconcile(p)
		}()
	}
	wg.Wait()
	// started 已置位：再标记断线→重连，running 防抖允许，但不重复 startup
	markReconDown()
	runReconnectReconcile(p)
}
