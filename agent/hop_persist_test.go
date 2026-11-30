package main

// hop 持久化强化与期望状态对账的单测（纯逻辑，不碰系统命令）。
// 覆盖：expect 文件增删改、persistEnabled 输出分类（systemctl 桩）、
// rulesV4Contains 落盘验证、reconcileHopOnce 的判定与自愈触发（iptables 桩）。

import (
	"context"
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
	enableSvc   bool          // systemctl is-enabled 返回 enabled？
	natText     string        // iptables -t nat -S 输出
	rulesV4     string        // rules.v4 内容（空 = 读取失败）
	enableCalls int           // systemctl enable 调用次数
	writes      []string      // 写入型 iptables 调用记录
	prevRun     cmdRunner
	prevDetect  func(context.Context) hopBackend
	prevRead    func() ([]byte, error)
	prevBin     func(string) bool
}

func newStubHopEnv() *stubHopEnv {
	return &stubHopEnv{enableSvc: true, natText: healthyNat, rulesV4: "…HY2HOP-27…"}
}

func (f *stubHopEnv) setup() {
	f.prevRun = runCmd
	f.prevDetect = iptablesDetect
	f.prevRead = rulesV4Read
	f.prevBin = binExists

	iptablesDetect = func(ctx context.Context) hopBackend {
		return hopBackend{Name: "iptables-nft", Bin: "iptables"}
	}
	binExists = func(name string) bool { return true }
	rulesV4Read = func() ([]byte, error) {
		if f.rulesV4 == "" {
			return nil, os.ErrNotExist
		}
		return []byte(f.rulesV4), nil
	}
	runCmd = func(ctx context.Context, name string, env []string, args ...string) (string, error) {
		switch name {
		case "iptables":
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "nat -S") {
				return f.natText, nil
			}
			f.writes = append(f.writes, joined)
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
				f.enableSvc = true
			}
			return "", nil
		case "netfilter-persistent":
			return "", nil // save 成功
		}
		return f.prevRun(ctx, name, env, args...)
	}
}

func (f *stubHopEnv) teardown() {
	runCmd = f.prevRun
	iptablesDetect = f.prevDetect
	rulesV4Read = f.prevRead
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
