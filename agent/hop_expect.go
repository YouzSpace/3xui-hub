package main

// hop_expect.go 端口跳跃的期望状态与启动/重连对账（自愈兜底）。
//
// 背景（S1 2026-11-30 事故）：agent 一直只写规则 + save，从不 enable
// netfilter-persistent；服务被 disable 后规则照常落盘、重启后无人读取，
// 跳跃静默失效。修复分两层：
//  1. apply/remove 收尾 ensurePersisted（save+enable+落盘验证，失败显式报错）
//  2. 本文件：apply 成功时把期望 spec 落盘，agent 启动与 WS 重连各对账一次，
//     发现运行态/持久化不满足就重放 apply 补齐。
//
// 对账是事件驱动（两次各跑一次），没有周期轮询。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// hopExpectFile 期望状态文件（NODE_DIR/hop_expect.json，600）。
type hopExpectFile struct {
	Specs []hopSpec `json:"specs"`
}

// hopExpectPath 期望状态文件路径。
func hopExpectPath(p Paths) string { return filepath.Join(p.Dir, "hop_expect.json") }

// loadHopExpect 读取期望状态；文件不存在/损坏返回空（对账跳过）。
func loadHopExpect(p Paths) hopExpectFile {
	var out hopExpectFile
	b, err := os.ReadFile(hopExpectPath(p))
	if err != nil {
		return out
	}
	_ = json.Unmarshal(b, &out)

	return out
}

// saveHopExpect 原子写期望状态。
func saveHopExpect(p Paths, exp hopExpectFile) error {
	b, err := json.MarshalIndent(exp, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(hopExpectPath(p), b, 0o600)
}

// upsertHopExpect 按 inbound_id 更新或追加期望 spec（apply 成功后调用）。
func upsertHopExpect(p Paths, spec hopSpec) error {
	exp := loadHopExpect(p)
	for i := range exp.Specs {
		if exp.Specs[i].InboundID == spec.InboundID {
			exp.Specs[i] = spec
			return saveHopExpect(p, exp)
		}
	}
	exp.Specs = append(exp.Specs, spec)

	return saveHopExpect(p, exp)
}

// removeHopExpect 删除某入站的期望（remove 成功后调用；本来就没有也是成功）。
func removeHopExpect(p Paths, inboundID int) error {
	exp := loadHopExpect(p)
	kept := exp.Specs[:0]
	for _, s := range exp.Specs {
		if s.InboundID != inboundID {
			kept = append(kept, s)
		}
	}
	if len(kept) == len(exp.Specs) {
		return nil
	}
	exp.Specs = kept

	return saveHopExpect(p, exp)
}

// reconcileHopOnce 对账：逐条检查期望 spec 的运行态 + 持久化状态，
// 不满足就重放 applyHopCore（与面板 apply 完全同一执行体）。
// 只在 agent 启动后与 WS 重连成功时各调用一次，无周期轮询。
func reconcileHopOnce(p Paths) {
	ctx := context.Background()
	exp := loadHopExpect(p)
	if len(exp.Specs) == 0 {
		return
	}

	// 无 iptables 环境（Windows 开发机 / 极简容器）跳过，不打扰。
	// 对账同样覆盖双栈（issue #175）：v6 可用时两族各验一遍，只补缺的那一族。
	// 只返回可用族；v4 不可用时仍可能只有 v6 可用（IPv6-only 节点）。
	families := detectHopFamilyBackends(ctx)
	if len(families) == 0 {
		return
	}
	enabled := persistEnabled(ctx)

	for _, spec := range exp.Specs {
		spec, r, err := spec.normalized()
		if err != nil {
			// 期望文件里的 spec 不可能非法（apply 时已校验过）；
			// 真出现说明文件被手改过，丢弃该条并报警。
			logf("hop 对账：入站 %d 的期望状态非法（%v），已跳过", spec.InboundID, err)
			continue
		}
		chain := hopChainName(spec.InboundID)

		// 记录各类检查各自的状态：运行态、落盘、开机恢复，日志里能看出到底缺哪样。
		reasons := []string{}
		for _, fb := range families {
			label := ""
			if fb.Family == familyV6 {
				label = "IPv6 "
			}
			ok, why := false, ""
			if rules, err := readNatRules(ctx, fb.Backend); err == nil {
				ok, why = verifyHopState(spec, r, rulesOf(rules, chain), rulesOf(rules, "PREROUTING"))
			} else {
				why = "读取 nat 表失败: " + err.Error()
			}
			if !ok {
				reasons = append(reasons, label+"运行态: "+why)
			}
			if !rulesFileContains(fb.Family, chain) {
				reasons = append(reasons, "落盘: "+rulesFileRel(fb.Family)+" 无 "+chain)
			}
		}
		if !enabled {
			reasons = append(reasons, "开机恢复: netfilter-persistent 未启用")
		}
		if len(reasons) == 0 {
			continue // 运行态 + 落盘 + 开机恢复全满足
		}

		logf("hop 对账：入站 %d 不满足（%s），重放 apply", spec.InboundID, strings.Join(reasons, "；"))
		res := applyHopCore(ctx, p, spec)
		if res.Verified && res.Persisted {
			logf("hop 对账：入站 %d 已自愈（%s）", spec.InboundID, chain)
		} else {
			logf("hop 对账：入站 %d 自愈失败：%s", spec.InboundID, res.Reason)
		}
	}
}

// reconcileGate 防抖：启动对账进程生命周期内只跑一次；重连对账只在「断线过」时跑。
type reconcileGate struct {
	mu       sync.Mutex
	started  bool
	wasDown  bool
	running  bool
}

// runStartupReconcile 启动对账（幂等，只跑一次）。异步执行，不阻塞主流程。
func runStartupReconcile(p Paths) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.started {
		return
	}
	g.started = true
	go func(p Paths) {
		defer func() {
			if r := recover(); r != nil {
				logf("启动 hop 对账发生 panic（已恢复）：%v", r)
			}
		}()
		reconcileHopOnce(p)
	}(p)
}

// runReconnectReconcile WS 重连成功后的对账：只有断线过（wasDown）才跑，
// 且与其它对账互斥。异步执行，不阻塞 WS 读循环。
func runReconnectReconcile(p Paths) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.wasDown || g.running {
		return
	}
	g.wasDown = false
	g.running = true
	go func(p Paths) {
		defer func() {
			g.mu.Lock()
			g.running = false
			g.mu.Unlock()
		}()
		defer func() {
			if r := recover(); r != nil {
				logf("重连 hop 对账发生 panic（已恢复）：%v", r)
			}
		}()
		reconcileHopOnce(p)
	}(p)
}

// markReconDown WS 断开时打标：下次重连才需要对账。
func markReconDown() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.wasDown = true
}

var g reconcileGate
