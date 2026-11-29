/**
 * 入站列表的展示口径（卡片 / 紧凑列表 / 表格三种视图共用）。
 *
 * 只放「怎么显示」，不做请求：协议名、安全层、跳跃标记、下发目标、运行状态。
 * 三种视图各写一份容易出现「卡片说启用、表格说异常」这类自相矛盾，收在一处。
 */
import {
  CLIENTLESS_PROTOCOLS,
  clientShort,
  targetsOf,
} from '@/composables/inboundGroups'
import { isPublicGroup } from '@/composables/clientMatrix'

export const PROTOCOL_LABEL = {
  vless: 'VLESS',
  vmess: 'VMess',
  trojan: 'Trojan',
  shadowsocks: 'SS',
  hysteria: 'HY2',
  socks: 'SOCKS',
  http: 'HTTP',
  tunnel: 'Tunnel',
  wireguard: 'WG',
}

/** 卡片/表格里的协议标签；未知协议原样显示。 */
export const protocolLabel = (p) => PROTOCOL_LABEL[p] || p || '—'

export const protocolVariant = (p) => ({ vless: 'vless', trojan: 'trojan' }[p] || 'info')

export const securityVariant = (s) => ({ reality: 'info', tls: 'success' }[s] || 'info')

export const securityLabel = (s) =>
  s === 'reality' ? 'Reality' : s === 'tls' ? 'TLS' : '无'

/** HY2 端口跳跃标记（表格里显示成「跳跃 20000-20199」）。 */
export const hopBadge = (ib) => (ib.hy_hop_ports ? `跳跃 ${ib.hy_hop_ports}` : '')

/** 订阅客户端数：不产出订阅链接的协议显示「—」。 */
export const clientCountLabel = (ib) =>
  CLIENTLESS_PROTOCOLS.includes(ib.protocol) ? '—' : ib.client_count

/** 下发目标的短文案；公共组固定叫「公共组」。 */
export function targetLabel(ib) {
  if (CLIENTLESS_PROTOCOLS.includes(ib.protocol)) return '不订阅'
  if (isPublicGroup(ib.client_targets)) return '公共组'
  return targetsOf(ib).map(clientShort).join(' / ')
}

/**
 * 运行状态：后端只给 enabled + 节点在线状态，没有逐入站探活。
 *   running —— 启用且所在节点在线
 *   issue   —— 启用但节点离线（内核没跑，配置再对也连不上）
 *   disabled—— 已停用
 */
export function statusOf(ib) {
  if (!ib.enabled) return { key: 'disabled', label: '已停用', variant: 'warning' }
  if (ib.__nodeOnline) return { key: 'running', label: '运行中', variant: 'success' }
  return { key: 'issue', label: '异常（节点离线）', variant: 'danger' }
}

/** 地区文案：入站单独归属优先，否则跟随节点；都没有就「未设置地区」。 */
export function regionLabel(ib) {
  return ib.__regionName || ib.region_name || '未设置地区'
}
