import { describe, it, expect } from 'vitest'
import {
  CLIENTLESS_PROTOCOLS,
  bucketKeyOf,
  clientShort,
  clientTotals,
  displayName,
  groupByTargets,
  sortByTargets,
  sortInbounds,
  targetsOf,
} from '@/composables/inboundGroups'

/**
 * 入站分桶 / 排序（PR #159 的客户端下发矩阵展示口径）。
 *
 * 这些规则决定节点页与 Xray 高级配置里的表格怎么分组 —— 两处共用这一份，
 * 口径改了这里必须红。
 */

const ib = (over = {}) => ({
  id: 1,
  tag: 'vless-443',
  remark: '',
  protocol: 'vless',
  port: 443,
  client_targets: [],
  ...over,
})

describe('targetsOf / bucketKeyOf', () => {
  it('空 = 公共组；目标集合归一化后按固定顺序拼键', () => {
    expect(targetsOf(ib())).toEqual([])
    expect(bucketKeyOf(ib())).toBe('public')
    expect(bucketKeyOf(ib({ client_targets: ['clash', 'xray'] }))).toBe('xray+clash')
    // 全选等价于公共组
    expect(bucketKeyOf(ib({ client_targets: ['xray', 'clash', 'singbox', 'surge'] }))).toBe('public')
  })
})

describe('groupByTargets', () => {
  it('每条入站只出现一次；公共组在最前，不订阅的协议在最后', () => {
    const list = [
      ib({ id: 1, tag: 'pub' }),
      ib({ id: 2, tag: 'sc', client_targets: ['singbox', 'clash'] }),
      ib({ id: 3, tag: 'socks', protocol: 'socks' }),
      ib({ id: 4, tag: 'xc', client_targets: ['clash', 'xray'] }),
    ]
    const groups = groupByTargets(list)

    expect(groups.map((g) => g.key)).toEqual(['public', 'xray+clash', 'clash+singbox', 'non-sub'])
    expect(groups[0].label).toBe('公共组（四个客户端都发）')
    expect(groups[0].short).toBe('公共组')
    expect(groups[1].short).toBe('Xray / Clash')
    expect(groups[2].short).toBe('Clash / sing-box')
    expect(groups[3].short).toBe('不订阅')
    expect(groups.reduce((n, g) => n + g.items.length, 0)).toBe(list.length)
  })

  it('不订阅的协议（socks/http/tunnel/wireguard）单独成组', () => {
    for (const p of CLIENTLESS_PROTOCOLS) {
      const groups = groupByTargets([ib({ protocol: p })])
      expect(groups.map((g) => g.key)).toEqual(['non-sub'])
    }
  })

  it('空列表 → 空分组', () => {
    expect(groupByTargets([])).toEqual([])
  })
})

describe('clientTotals', () => {
  it('公共组计入每个客户端；只给指定客户端的只算给那一家；不订阅的不计入', () => {
    const totals = clientTotals([
      ib({ id: 1 }), // 公共组
      ib({ id: 2, client_targets: ['xray', 'clash'] }),
      ib({ id: 3, client_targets: ['singbox', 'surge'] }),
      ib({ id: 4, protocol: 'socks' }),
    ])
    expect(totals.map((t) => [t.short, t.count])).toEqual([
      ['Xray', 2],
      ['Clash', 2],
      ['sing-box', 2],
      ['Surge', 2],
    ])
  })
})

describe('sortByTargets（表格平铺视图的默认次序）', () => {
  it('公共组在前，其余按客户端键（字典序，与 PR #159 口径一致），同组按 id', () => {
    const list = [
      ib({ id: 9, client_targets: ['singbox'] }),
      ib({ id: 5 }),
      ib({ id: 2, client_targets: ['xray'] }),
      ib({ id: 1 }),
    ]
    const out = sortByTargets(list).map((x) => x.id)
    // 'singbox' < 'xray'：单客户端组按键名字典序
    expect(out).toEqual([1, 5, 9, 2])
  })

  it('idOf 可为跨节点聚合提供复合键', () => {
    const list = [
      { id: 3, __nodeId: 2, client_targets: [] },
      { id: 3, __nodeId: 1, client_targets: [] },
    ]
    const out = sortByTargets(list, (x) => `${x.__nodeId}:${x.id}`)
    expect(out.map((x) => x.__nodeId)).toEqual([1, 2])
  })
})

describe('sortInbounds / displayName', () => {
  it('默认不动次序；名称升序用显示名（备注优先）；端口升序按数字', () => {
    const list = [ib({ id: 1, port: 8443, remark: '乙' }), ib({ id: 2, port: 80, remark: '甲' })]
    expect(sortInbounds(list, 'default').map((x) => x.id)).toEqual([1, 2])
    expect(sortInbounds(list, 'name_asc').map((x) => x.id)).toEqual([2, 1])
    expect(sortInbounds(list, 'port_asc').map((x) => x.id)).toEqual([2, 1])
  })

  it('displayName 备注优先，没备注用 tag', () => {
    expect(displayName(ib({ remark: '备注', tag: 'tag' }))).toBe('备注')
    expect(displayName(ib({ remark: '', tag: 'tag' }))).toBe('tag')
  })

  it('clientShort 未知值原样返回', () => {
    expect(clientShort('xray')).toBe('Xray')
    expect(clientShort('surge')).toBe('Surge')
  })
})
