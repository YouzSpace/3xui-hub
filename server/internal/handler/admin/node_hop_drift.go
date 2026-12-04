package admin

// HY2 端口跳跃的「期望区间 vs 节点实际」对账（issue #175 缺陷 2）。
//
// 现场问题：面板改了入站跳跃区间（20000-20199 → 20300-20499）后，已下发的 nat
// 规则不会同步；客户端按新订阅打新端口，防火墙还在重定向旧端口，跳跃静默失效。
//
// 对账口径（三条入口共用同一套判断，避免各写一份后漂移）：
//   - 入站保存后（applyHysteriaHopAfterSave）：apply → status 读回 → 不一致再 apply 一次；
//   - 手动「应用」按钮（hopApply）：同样 apply → status 读回 → 不一致再 apply 一次；
//   - 节点上线 / 周期补跑（ReconcileNodeHysteriaHops）：status 读回 → 不一致再 apply。
//
// 「读不到节点状态」永远不等于「不一致」：离线节点上盲目重下发只会堆 pending 指令。

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"controlhub-server/internal/nodeapi"

	"github.com/gin-gonic/gin"
)

// runHopApplySync 入队一条 firewall_hop_apply 并同步等回执（apply 的唯一下发点）。
func (d *NodeDomain) runHopApplySync(c *gin.Context, node *NodeRecord, ib *XrayInboundRecord, ports string) nodeCommandOutcome {
	return d.runNodeCommandWait(hopCtx(c), node, nodeapi.ActionFirewallHopApply, hopApplyPayloadOf(ib, ports), d.cfg.HopWait)
}

// copyHopFamilies 把 agent 回执的 families / ipv6_skipped 原样带到面板回执。
func copyHopFamilies(hop, result *jsObj) {
	if hop == nil || result == nil {
		return
	}
	if fams, ok := jsonGetOK(result, "families"); ok && fams != nil {
		hop.put("families", fams)
	}
	if why := strings.TrimSpace(jsonGetString(result, "ipv6_skipped")); why != "" {
		hop.put("ipv6_skipped", why)
	}
}

// reconcileHopDrift 读回节点真实 nat 链，比对「期望区间 vs 实际 --dport」。
//
//   - 一致 → hop.drift=false；
//   - 不一致（节点还是旧区间 / 链缺失 / 读到别的区间）→ 自动重下发一次 apply，
//     成功后 hop.drift_fixed=true，并把新回执的 families 一起带回；
//   - 节点读不到状态（离线 / 指令失败）→ hop.drift_check="unknown"，不重下发
//     （读不到不等于不一致，盲目重下发会在离线节点上白白排队）。
//
// 任何一步失败都只写进回执的 hop 段，绝不影响「入站已保存」这一事实。
func (d *NodeDomain) reconcileHopDrift(c *gin.Context, node *NodeRecord, ib *XrayInboundRecord, hop *jsObj, ports string) {
	if hop == nil {
		return
	}
	actual, ok := d.hopActualPorts(c, node, ib)
	if !ok {
		hop.put("drift_check", "unknown")
		return
	}
	if hopPortsMatch(actual, ports) {
		hop.put("drift", false)
		return
	}

	hop.put("drift", true)
	hop.put("actual_ports", actual)
	d.logger.Printf("admin 端口跳跃：入站 %d 期望区间 %s 与节点实际 %q 不一致，自动重下发", ib.ID, ports, actual)

	again := d.runHopApplySync(c, node, ib, ports)
	switch {
	case again.FailErr != nil:
		hop.put("drift_fixed", false)
		hop.put("reason", "区间漂移重下发失败："+again.FailErr.Error())
		return
	case again.Pending:
		hop.put("drift_fixed", false)
		hop.put("reason", "区间漂移重下发未在 "+strconv.Itoa(d.cfg.HopWait)+" 秒内回执（可能离线）")
		return
	case again.ErrMsg != "":
		hop.put("drift_fixed", false)
		hop.put("reason", "区间漂移重下发失败："+again.ErrMsg)
		return
	}
	hop.put("drift_fixed", true)
	copyHopFamilies(hop, again.Result)
}

// HopReconcileOutcome 是单条入站的对账结论（给调用方做日志/统计用）。
type HopReconcileOutcome struct {
	InboundID  uint64
	Expected   string
	Actual     string
	Drift      bool
	DriftFixed bool
	Reason     string
}

// ReconcileNodeHysteriaHops 对账一台节点上所有 HY2 入站的跳跃区间（节点上线 / 周期补跑入口）。
//
// 这是 issue #175 缺陷 2 的「重连/上线」分支：节点重启丢了规则、或面板改了区间但当时
// 节点离线（apply 指令已作废），节点回来后都要重新比对「期望区间 vs 节点实际 --dport」，
// 不一致就重下发一次。与 applyHysteriaHopAfterSave 共用 hopActualPorts / hopApplyPayloadOf，
// 保证两条路径的判断与下发一字不差。
//
// 语义刻意保守：
//   - 只对 hysteria 且配了跳跃区间的入站做事；
//   - agent 太旧 / 节点读不到状态 → 记 reason，不重下发（未知 ≠ 漂移）；
//   - 单条失败不影响其它入站，返回完整逐条结论。
//
// ⚠️ 当前仓库里没有挂到 WS 重连钩子：server/internal/ws 与 collector 在本任务的
// 文件边界之外（只允许改 node_hop.go / 前端等）。方法本身可直接被 ws.handleHello
// 或周期任务调用，接线由主控收口时决定。
func (d *NodeDomain) ReconcileNodeHysteriaHops(ctx context.Context, node *NodeRecord) ([]HopReconcileOutcome, error) {
	inbounds, err := d.store.XrayInboundsByNode(ctx, node.ID)
	if err != nil {
		return nil, fmt.Errorf("查询入站失败: %w", err)
	}
	if !agentSupportsHop(node) {
		return nil, nil
	}

	out := make([]HopReconcileOutcome, 0, len(inbounds))
	for i := range inbounds {
		ib := &inbounds[i]
		if ib.Protocol != "hysteria" || !ib.Enabled {
			continue
		}
		ports := hopPortsOf(ib)
		if ports == "" {
			continue
		}
		o := HopReconcileOutcome{InboundID: ib.ID, Expected: ports}
		actual, ok := d.hopActualPorts(nil, node, ib)
		if !ok {
			o.Reason = "读取节点状态失败（离线或指令失败），本轮不判断"
			out = append(out, o)
			continue
		}
		o.Actual = actual
		o.Drift = !hopPortsMatch(actual, ports)
		if !o.Drift {
			out = append(out, o)
			continue
		}
		res := d.runNodeCommandWait(ctx, node, nodeapi.ActionFirewallHopApply, hopApplyPayloadOf(ib, ports), d.cfg.HopWait)
		switch {
		case res.FailErr != nil:
			o.Reason = "重下发失败：" + res.FailErr.Error()
		case res.Pending:
			o.Reason = "重下发未在 " + strconv.Itoa(d.cfg.HopWait) + " 秒内回执"
		case res.ErrMsg != "":
			o.Reason = "重下发失败：" + res.ErrMsg
		default:
			o.DriftFixed = true
		}
		if o.DriftFixed {
			d.logger.Printf("admin 端口跳跃：入站 %d 期望 %s 实际 %q，已自动重下发", ib.ID, ports, actual)
		} else {
			d.logger.Printf("admin 端口跳跃：入站 %d 期望 %s 实际 %q 漂移未修复：%s", ib.ID, ports, actual, o.Reason)
		}
		out = append(out, o)
	}

	return out, nil
}

// checkHopDrift 是手动「应用」路径的对账包装：返回给前端单独一个 drift 段。
// 读不到节点状态时返回 nil（前端不显示漂移结论，避免「节点离线」被误报成「区间不一致」）。
func (d *NodeDomain) checkHopDrift(c *gin.Context, node *NodeRecord, ib *XrayInboundRecord, ports string) *jsObj {
	actual, ok := d.hopActualPorts(c, node, ib)
	if !ok {
		return nil
	}
	matched := hopPortsMatch(actual, ports)
	drift := jo("expected_ports", ports, "actual_ports", actual, "drift", !matched)
	if !matched {
		again := d.runHopApplySync(c, node, ib, ports)
		fixed := again.FailErr == nil && !again.Pending && again.ErrMsg == ""
		drift.put("drift_fixed", fixed)
		if !fixed {
			if again.ErrMsg != "" {
				drift.put("reason", again.ErrMsg)
			} else if again.FailErr != nil {
				drift.put("reason", again.FailErr.Error())
			} else {
				drift.put("reason", "重下发未在 "+strconv.Itoa(d.cfg.HopWait)+" 秒内回执（可能离线）")
			}
		}
		if again.Result != nil {
			if fams, ok := jsonGetOK(again.Result, "families"); ok && fams != nil {
				drift.put("families", fams)
			}
			if why := strings.TrimSpace(jsonGetString(again.Result, "ipv6_skipped")); why != "" {
				drift.put("ipv6_skipped", why)
			}
		}
	}
	return drift
}

// hopActualPorts 读节点上该入站 HY2HOP-<id> 链的 PREROUTING --dport（v4 优先，
// v4 没有时用 v6）。返回 (端口写法, 是否读到)。
//
// 读到「链不存在」= ("", true)：这是明确的「节点上没有任何跳跃规则」，
// 与「节点离线读不到」不同 —— 前者说明漂移成立，后者只是未知。
func (d *NodeDomain) hopActualPorts(c *gin.Context, node *NodeRecord, ib *XrayInboundRecord) (string, bool) {
	out := d.runNodeCommandWait(hopCtx(c), node, nodeapi.ActionFirewallHopStatus, jo(), hopDriftCheckWait(d.cfg.HopWait))
	if out.FailErr != nil || out.Pending || out.ErrMsg != "" || out.Result == nil {
		return "", false
	}
	ports, _ := hopStatusPortsOf(out.Result, hopChainNameOf(ib.ID))
	return ports, true
}

// hopStatusPortsOf 从 firewall_hop_status 回执里取指定链的有效 --dport。
//
// v4 与 v6 各有一条同名链：任一族的跳转带期望区间就算「这一族对」，
// 但两族都读到时以 v4 为准（v4 是既有行为），只有 v4 缺跳转才回落到 v6。
// 多族区间不一致时返回第一个读到的值 —— 调用方比对的是「是否一致」，
// 具体是哪一族由回执的 families/ipv6_skipped 另行表达。
func hopStatusPortsOf(status *jsObj, chain string) (string, bool) {
	chains, ok := jsonGet(status, "chains").(jsArr)
	if !ok {
		// 旧 agent 可能把 chains 编成 []any；统一走 jsonArrayValues。
		chains = jsonArrayValues(jsonGet(status, "chains"))
	}
	var v4, v6 string
	for _, item := range chains {
		obj, ok := item.(*jsObj)
		if !ok {
			continue
		}
		if jsonGetString(obj, "name") != chain {
			continue
		}
		ports := hopJumpsPort(obj)
		if ports == "" {
			continue
		}
		switch jsonGetString(obj, "family") {
		case "v6":
			if v6 == "" {
				v6 = ports
			}
		default:
			if v4 == "" {
				v4 = ports
			}
		}
	}
	if v4 != "" {
		return v4, true
	}
	if v6 != "" {
		return v6, true
	}
	// 链存在但没有任何跳转 / 链根本不存在：明确的「节点上没有生效区间」。
	return "", true
}

// hopJumpsPort 取一条链的 jumps 里第一个 --dport 的取值（归一成 a-b 写法）。
func hopJumpsPort(chainObj *jsObj) string {
	jumps, ok := jsonGet(chainObj, "jumps").(jsArr)
	if !ok {
		jumps = jsonArrayValues(jsonGet(chainObj, "jumps"))
	}
	for _, raw := range jumps {
		text := nodeScalarString(raw)
		if p := portExprFromJumpText(text); p != "" {
			return p
		}
	}
	return ""
}

// portExprFromJumpText 从一条 `-A PREROUTING -p udp -m udp --dport 20300:20499 -j HY2HOP-27`
// 文本里取 --dport 的值，并把冒号写法归一成连字符（与入站侧 "30000-40000" 同口径）。
func portExprFromJumpText(text string) string {
	fields := strings.Fields(text)
	for i := 0; i+1 < len(fields); i++ {
		if fields[i] == "--dport" || fields[i] == "--destination-port" {
			return strings.ReplaceAll(fields[i+1], ":", "-")
		}
	}
	return ""
}

// hopPortsMatch 比较两组区间是否等价（接受 "a-b" 与 "a" 单端口两种写法）。
func hopPortsMatch(actual, want string) bool {
	a, okA := normalizeHopPortSpan(actual)
	b, okB := normalizeHopPortSpan(want)
	return okA && okB && a == b
}

// normalizeHopPortSpan 把区间归一成 "lo-hi"（单端口 → "x-x"），非法返回 false。
func normalizeHopPortSpan(raw string) (string, bool) {
	raw = strings.ReplaceAll(strings.TrimSpace(raw), ":", "-")
	lo, hi, ok := parsePortSpan(raw)
	if !ok {
		return "", false
	}
	return strconv.FormatInt(lo, 10) + "-" + strconv.FormatInt(hi, 10), true
}

// hopChainNameOf 与 agent 侧 hopChainName 同口径（HY2HOP-<inbound_id>）。
func hopChainNameOf(inboundID uint64) string {
	return "HY2HOP-" + strconv.FormatUint(inboundID, 10)
}
