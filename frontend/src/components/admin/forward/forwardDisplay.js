/**
 * 转发页的展示口径（只做格式化，不发请求、不持状态）。
 *
 * 流量口径与后端一致：in_flow = 客户端 → 落地（下行），out_flow = 落地 → 客户端（上行），
 * 单位字节。参考 FLYX 的「↑上行 ↓下行」写法，这里用同一顺序。
 */
import { formatBytes } from '@/utils/format'

export { formatBytes }

/** 规则流量："↑1.2 GB ↓340 MB"；全 0 显示 0 B（不是空）。 */
export function forwardFlowText(forward) {
  const up = Number(forward?.out_flow) || 0
  const down = Number(forward?.in_flow) || 0
  return `↑${formatBytes(up)} ↓${formatBytes(down)}`
}

/** 入口端口 chip 文案：节点名:端口（节点名缺失时退回 #id）。 */
export function portChipText(port, nodeNameOf) {
  const name = (nodeNameOf && nodeNameOf(port?.node_id)) || `#${port?.node_id ?? '?'}`
  return `${name}:${port?.port ?? '?'}`
}

/** 入口端口摘要："节点A:20001 +2"（超过 2 个时折叠）。 */
export function portsSummary(ports, nodeNameOf) {
  const list = Array.isArray(ports) ? ports : []
  if (!list.length) return '未设置'
  const head = list.slice(0, 2).map((p) => portChipText(p, nodeNameOf))
  const rest = list.length - head.length
  return rest > 0 ? `${head.join('、')} +${rest}` : head.join('、')
}

/** 策略文案。 */
export function strategyLabel(strategy) {
  return { fifo: '主备', round: '轮询' }[strategy] || strategy || '—'
}

/** PROXY protocol 三个开关的摘要（列表里只有详情才展开）。 */
export function proxySummary(forward) {
  const f = forward || {}
  const on = []
  if (Number(f.proxy_protocol) === 1) on.push('总')
  if (Number(f.proxy_protocol_receive) === 1) on.push('收')
  if (Number(f.proxy_protocol_send) === 1) on.push('发')
  return on.length ? on.join(' / ') : '关'
}
