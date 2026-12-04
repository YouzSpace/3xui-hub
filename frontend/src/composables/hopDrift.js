/**
 * HY2 端口跳跃的「期望区间 vs 节点实际区间」比对（issue #175）。
 *
 * 面板改了入站跳跃区间后，节点上的 nat 规则未必跟着变：客户端按新订阅打新端口，
 * 防火墙还重定向旧端口，跳跃静默失效。这里只做纯计算，供弹窗与对账提示复用 ——
 * 请求仍在 composables/useInboundHop.js。
 */

/**
 * 从一条 PREROUTING 跳转文本里取 --dport（agent 回执的 jumps 元素形如
 * `-A PREROUTING -p udp -m udp --dport 20300:20499 -j HY2HOP-27`）。
 * @param {string} text
 * @returns {string} 归一成 "a-b" 写法；取不到返回空串
 */
export function portOfJump(text) {
  const fields = String(text || '').trim().split(/\s+/)
  for (let i = 0; i + 1 < fields.length; i += 1) {
    if (fields[i] === '--dport' || fields[i] === '--destination-port') {
      return String(fields[i + 1]).replace(/:/g, '-')
    }
  }
  return ''
}

/**
 * 归一端口区间写法：冒号/连字符等价、单端口 "x" 视为 "x-x"。
 * @param {string} raw
 * @returns {string} 归一后的 "a-b"；非法返回空串
 */
export function normalizePortSpan(raw) {
  const text = String(raw || '').trim().replace(/:/g, '-')
  const parts = text.split('-')
  if (parts.length === 1) {
    const p = parts[0]
    return /^\d+$/.test(p) ? `${p}-${p}` : ''
  }
  if (parts.length !== 2) return ''
  const [lo, hi] = parts.map((s) => s.trim())
  if (!/^\d+$/.test(lo) || !/^\d+$/.test(hi)) return ''
  return `${Number(lo)}-${Number(hi)}`
}

/**
 * 取某条链的有效区间：优先 v4，v4 没有跳转时回落到 v6。
 * @param {Array<{family?: string, jumps?: string[]}>} chains
 * @param {string} chainName
 * @returns {string} 归一后的区间；链不存在或没有跳转返回空串
 */
export function hopActualPortsOf(chains, chainName) {
  if (!Array.isArray(chains)) return ''
  const byFamily = { v4: '', v6: '' }
  for (const chain of chains) {
    if (!chain || chain.name !== chainName) continue
    const jumps = Array.isArray(chain.jumps) ? chain.jumps : []
    for (const jump of jumps) {
      const ports = portOfJump(jump)
      if (!ports) continue
      if (chain.family === 'v6') {
        if (!byFamily.v6) byFamily.v6 = ports
      } else if (!byFamily.v4) {
        byFamily.v4 = ports
      }
      break
    }
  }
  return byFamily.v4 || byFamily.v6 || ''
}

/**
 * 计算期望/实际/是否漂移。
 *
 * @param {object|null} status firewall_hop_status 的回执（result）
 * @param {object|null} inbound 当前入站（取 hy_hop_ports 作期望）
 * @returns {{
 *   expected: string, actual: string, drift: boolean,
 *   families: string[], ipv6Skipped: string, checked: boolean,
 * }}
 */
export function hopDriftOf(status, inbound) {
  const expected = normalizePortSpan(inbound?.hy_hop_ports || '')
  const chainName = inbound ? `HY2HOP-${inbound.id}` : ''
  const chains = Array.isArray(status?.chains) ? status.chains : []
  const actual = chainName ? hopActualPortsOf(chains, chainName) : ''
  const families = Array.isArray(status?.families) ? status.families : []
  return {
    expected,
    actual,
    // 读到了状态就一定能判定：链不存在 / 没有跳转 = 实际为空 = 漂移。
    drift: Boolean(status) && Boolean(chainName) && actual !== expected,
    families,
    ipv6Skipped: String(status?.ipv6_skipped || ''),
    checked: Boolean(status) && Boolean(chainName),
  }
}
