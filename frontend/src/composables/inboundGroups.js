/**
 * 入站列表的「下发目标组合」分桶与排序（PR #159 的客户端下发矩阵）。
 *
 * 为什么单独一份：入站页（节点页）有三种视图、Xray 高级配置里还有一份表格，
 * 分桶口径必须逐字一致 —— 两处各写一套，迟早出现「同一批入站分成不同的组」。
 * 这里只放纯函数，展示层（卡片 / 列表 / 表格）各自决定怎么渲染。
 *
 * 分桶规则（不要改，改了口径会变）：
 *   - 每条入站只出现一次，键 = 归一化后的下发目标集合（空集合 = 公共组）；
 *   - 公共组排最前，其余按「在 AllClients 里的位次」拼出的字典序；
 *   - socks / http / tunnel / wireguard 不产出订阅链接，单独归到最后一组。
 */
import {
  CLIENT_OPTIONS,
  allowsClient,
  normalizeTargets,
  targetsLabel,
} from '@/composables/clientMatrix'

/** 不进订阅链接的协议：没有「下发给哪个客户端」这回事。 */
export const CLIENTLESS_PROTOCOLS = ['socks', 'http', 'tunnel', 'wireguard']

export const targetsOf = (ib) => normalizeTargets(ib.client_targets)
export const bucketKeyOf = (ib) => targetsOf(ib).join('+') || 'public'

/** 客户端短名（Xray / Clash / sing-box / Surge）；未知值原样返回。 */
export const clientShort = (value) =>
  CLIENT_OPTIONS.find((o) => o.value === value)?.short || value

/**
 * 按下发目标组合分桶。返回 [{ key, label, short, items, count, isPublic }]。
 * 每条入站只出现一次；公共组在最前，不订阅的协议在最后。
 */
export function groupByTargets(inbounds) {
  const subscribable = []
  const nonSubscribable = []
  for (const ib of inbounds) {
    if (CLIENTLESS_PROTOCOLS.includes(ib.protocol)) nonSubscribable.push(ib)
    else subscribable.push(ib)
  }

  const buckets = new Map()
  for (const ib of subscribable) {
    const key = bucketKeyOf(ib)
    if (!buckets.has(key)) buckets.set(key, [])
    buckets.get(key).push(ib)
  }

  // 排序键：public 最前，其余按「在 AllClients 里的位次」拼出的字典序
  const orderOf = (key) => {
    if (key === 'public') return '0'
    const idx = key
      .split('+')
      .map((c) => String(CLIENT_OPTIONS.findIndex((o) => o.value === c)).padStart(2, '0'))
    return '1' + idx.join('')
  }

  const out = [...buckets.entries()]
    .sort((a, b) => (orderOf(a[0]) < orderOf(b[0]) ? -1 : 1))
    .map(([key, items]) => ({
      key,
      // 组名直接用「下发目标」，与行内「下发」列同一口径，不另造概念
      label: key === 'public' ? '公共组（四个客户端都发）' : targetsLabel(items[0].client_targets),
      short: key === 'public' ? '公共组' : targetsLabel(items[0].client_targets),
      items,
      count: items.length,
      isPublic: key === 'public',
    }))

  if (nonSubscribable.length > 0) {
    out.push({
      key: 'non-sub',
      label: '不产出订阅链接',
      short: '不订阅',
      items: nonSubscribable,
      count: nonSubscribable.length,
      isPublic: false,
    })
  }
  return out
}

/**
 * 每个客户端实际能拿到几条（公共组计入每个客户端）。
 * 这是「计数」不是「罗列」——回答「Xray 用户有几条」而不用把同一行重复三遍。
 */
export function clientTotals(inbounds) {
  return CLIENT_OPTIONS.map((opt) => ({
    key: opt.value,
    short: opt.short,
    count: inbounds.filter(
      (ib) => !CLIENTLESS_PROTOCOLS.includes(ib.protocol) && allowsClient(ib.client_targets, opt.value),
    ).length,
  }))
}

/**
 * 平铺排序：按下发客户端分组（公共组最前），同组按入站 id。
 *
 * @param {Array} inbounds
 * @param {(ib: any) => number|string} idOf 同组内的次序键；跨节点聚合时传 "节点id:入站id" 也行
 */
export function sortByTargets(inbounds, idOf = (ib) => ib.id) {
  const keyOf = (ib) => {
    const t = targetsOf(ib)
    if (t.length === 0) return '0-public'
    return `1-${t.join('-')}`
  }
  return [...inbounds].sort((a, b) => {
    const ka = keyOf(a)
    const kb = keyOf(b)
    if (ka !== kb) return ka < kb ? -1 : 1
    const ia = idOf(a)
    const ib2 = idOf(b)
    return String(ia) < String(ib2) ? -1 : String(ia) > String(ib2) ? 1 : 0
  })
}

/**
 * 显式排序（默认 / 名称 / 端口）。
 * default 不在这里处理（见 sortByTargets），由调用方按视图决定默认次序。
 */
export function sortInbounds(inbounds, sortMode) {
  if (sortMode === 'name_asc') {
    return [...inbounds].sort((a, b) => displayName(a).localeCompare(displayName(b), 'zh-CN'))
  }
  if (sortMode === 'port_asc') {
    return [...inbounds].sort((a, b) => (Number(a.port) || 0) - (Number(b.port) || 0))
  }
  return [...inbounds]
}

/** 列表里给人看的名字：备注优先（订阅节点名优先展示它），否则用 tag。 */
export const displayName = (ib) => String(ib.remark || ib.tag || '')
