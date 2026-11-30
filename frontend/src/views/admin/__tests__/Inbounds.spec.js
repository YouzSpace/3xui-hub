import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 节点一级页面：三视图 / 五维筛选 / 排序 / 搜索 / 批量。
 *
 * 同时守住 PR #159 的客户端下发矩阵：表格视图仍按「下发目标组合」分桶，
 * 每条入站只出现一次，公共组 / Xray+Clash / 仅 sing-box 三桶齐全。
 */

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn(), warning: vi.fn() },
}))

vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ useToast: () => toast }))

import Inbounds from '@/views/admin/Inbounds.vue'

// 两台 xray 服务器；node 1 在线、node 2 离线（用来验证「异常」筛选）
const NODES = [
  { id: 1, name: '香港-01', status: 'online', driver_type: 'xray', xray_version: '26.9.8' },
  { id: 2, name: '日本-02', status: 'offline', driver_type: 'xray', xray_version: '26.7.28' },
  { id: 3, name: '3xui-面板', status: 'online', driver_type: '3x-ui' },
]

// 入站 id 在两个节点上重复（=3）：跨服务器勾选/删除必须按「节点:入站」区分
const NODE1 = [
  { id: 1, tag: 'vless-443', remark: '香港主入口', protocol: 'vless', port: 443, network: 'tcp',
    security: 'reality', enabled: true, region_id: 1, region_name: '香港', client_targets: [] },
  { id: 2, tag: 'vmess-80', remark: '', protocol: 'vmess', port: 80, network: 'ws',
    security: 'none', enabled: false, region_id: 1, region_name: '香港', client_targets: ['xray', 'clash'] },
  { id: 3, tag: 'trojan-8443', remark: '', protocol: 'trojan', port: 8443, network: 'ws',
    security: 'tls', enabled: true, region_id: 2, region_name: '日本', client_targets: ['singbox'] },
  { id: 4, tag: 'socks-1080', remark: '', protocol: 'socks', port: 1080, network: 'tcp',
    security: 'none', enabled: true, region_id: null, region_name: null, client_targets: [] },
]
const NODE2 = [
  { id: 3, tag: 'hy2-56123', remark: '日本备份', protocol: 'hysteria', port: 56123, network: 'hysteria',
    security: 'tls', enabled: true, region_id: 2, region_name: '日本', client_targets: [] },
]

const OUTBOUNDS_NODE1 = [
  // node 1 上的 3 号入站被当作中转落地
  { id: 10, tag: 'relay-jp', protocol: 'vless', relay_target_node_id: 1, relay_target_inbound_id: 3 },
]
const OUTBOUNDS_NODE2 = []

beforeEach(() => {
  localStorage.clear()
  vi.clearAllMocks()
  document.body.innerHTML = ''
  adminApi.listNodes = vi.fn(() => Promise.resolve(NODES))
  adminApi.listXrayInbounds = vi.fn((nodeId) => {
    if (nodeId === 1) return Promise.resolve({ inbounds: NODE1.map((x) => ({ ...x })), hop_supported: true })
    if (nodeId === 2) return Promise.resolve({ inbounds: NODE2.map((x) => ({ ...x })), hop_supported: false })
    return Promise.resolve({ inbounds: [] })
  })
  adminApi.listXrayOutbounds = vi.fn((nodeId) =>
    Promise.resolve({ outbounds: nodeId === 1 ? OUTBOUNDS_NODE1 : OUTBOUNDS_NODE2 }),
  )
  adminApi.listXrayCertificates = vi.fn(() => Promise.resolve({ certificates: [] }))
  adminApi.listRegions = vi.fn(() => Promise.resolve({ regions: [] }))
  adminApi.updateXrayInbound = vi.fn(() => Promise.resolve({}))
  adminApi.deleteXrayInbound = vi.fn(() => Promise.resolve({}))
  adminApi.batchDeleteXrayInbounds = vi.fn(() => Promise.resolve({ deleted: [3], failed: [] }))
})

afterEach(() => {
  vi.unstubAllGlobals()
})

const mounted = []
const mountPage = async () => {
  const wrapper = mount(Inbounds, { attachTo: document.body })
  mounted.push(wrapper)
  await flushPromises()
  return wrapper
}

/**
 * 挂载后切到「全部服务器」——把多台服务器的入站都加载出来。
 * 首屏默认只加载第一台（懒加载），跨服务器相关的断言需要先全量。
 */
const mountAll = async () => {
  const wrapper = await mountPage()
  await chooseServerOption('全部服务器')
  return wrapper
}
afterEach(() => {
  mounted.forEach((w) => w.unmount())
  mounted.length = 0
})

/** 打开某个筛选下拉，返回浮层里的选项文案。 */
const openSelect = async (label) => {
  const trigger = [...document.body.querySelectorAll('.ch-select-trigger')].find((t) =>
    (t.textContent || '').includes(label),
  )
  expect(trigger, `应有下拉「${label}」`).toBeTruthy()
  trigger.click()
  await flushPromises()
  return [...document.body.querySelectorAll('.ch-select-option')].map((o) => o.textContent.trim())
}

/**
 * 打开「服务器」下拉：首屏默认选中第一台节点，trigger 文案是节点名而不是「全部服务器」，
 * 所以按位置取（工具栏里服务器筛选是第一个 Select）。
 */
const openServerSelect = async () => {
  const trigger = document.body.querySelector('.an-head-actions .ch-select-trigger')
  expect(trigger, '应有服务器筛选下拉').toBeTruthy()
  trigger.click()
  await flushPromises()
  return [...document.body.querySelectorAll('.ch-select-option')].map((o) => o.textContent.trim())
}

const chooseServerOption = async (optionLabel) => {
  await openServerSelect()
  const opt = [...document.body.querySelectorAll('.ch-select-option')].find(
    (o) => o.textContent.trim().includes(optionLabel),
  )
  expect(opt, `服务器下拉里应有「${optionLabel}」`).toBeTruthy()
  opt.click()
  await flushPromises()
}

const chooseOption = async (selectLabel, optionLabel) => {
  await openSelect(selectLabel)
  const opt = [...document.body.querySelectorAll('.ch-select-option')].find(
    (o) => o.textContent.trim().includes(optionLabel),
  )
  expect(opt, `下拉「${selectLabel}」里应有「${optionLabel}」`).toBeTruthy()
  opt.click()
  await flushPromises()
}

const viewButtons = (wrapper) => wrapper.findAll('.an-vbtn')

describe('Inbounds.vue — 懒加载（默认只拉第一台）', () => {
  it('首屏只请求第一台服务器的入站，不是全量', async () => {
    await mountPage()
    expect(adminApi.listNodes).toHaveBeenCalledTimes(1)
    // 两台 xray 节点，但首屏只该拉第一台
    expect(adminApi.listXrayInbounds).toHaveBeenCalledTimes(1)
    expect(adminApi.listXrayInbounds).toHaveBeenCalledWith(1)
  })

  it('首屏默认选中第一台，卡片只显示这一台的入站', async () => {
    const wrapper = await mountPage()
    const heads = wrapper.findAll('.an-group-name').map((h) => h.text())
    expect(heads).toEqual(['香港-01'])
    expect(wrapper.text()).not.toContain('3xui-面板')
    expect(wrapper.text()).not.toContain('hy2-56123') // 第二台的入站在没切过去之前不加载
  })

  it('切到「全部服务器」才拉其它节点，且已缓存的节点不重复请求', async () => {
    const wrapper = await mountPage()
    expect(adminApi.listXrayInbounds).toHaveBeenCalledTimes(1)

    await chooseServerOption('全部服务器')
    expect(adminApi.listXrayInbounds).toHaveBeenCalledTimes(2)
    expect(adminApi.listXrayInbounds).toHaveBeenCalledWith(2)

    const heads = wrapper.findAll('.an-group-name').map((h) => h.text())
    expect(heads).toEqual(['香港-01', '日本-02'])
  })

  it('切回已加载过的服务器不再请求（命中缓存）', async () => {
    await mountPage()
    await chooseServerOption('全部服务器')
    const callsAfterAll = adminApi.listXrayInbounds.mock.calls.length

    await chooseServerOption('香港-01')
    expect(adminApi.listXrayInbounds.mock.calls.length).toBe(callsAfterAll)
  })

  it('快速切服务器：慢返回的旧服务器结果不覆盖新服务器（请求竞态）', async () => {
    // 1 号机慢 100ms，2 号机立即返回 —— 挂载后不等 1 号就切走
    adminApi.listXrayInbounds = vi.fn((nodeId) => {
      if (nodeId === 1) {
        return new Promise((resolve) => {
          setTimeout(
            () => resolve({ inbounds: NODE1.map((x) => ({ ...x })), hop_supported: true }),
            100,
          )
        })
      }
      if (nodeId === 2) {
        return Promise.resolve({ inbounds: NODE2.map((x) => ({ ...x })), hop_supported: false })
      }
      return Promise.resolve({ inbounds: [] })
    })

    const wrapper = await mountPage() // 首台的请求还挂着
    await chooseServerOption('日本-02') // 不等 1 号返回就切到 2 号
    expect(wrapper.findAll('.an-group-name').map((h) => h.text())).toEqual(['日本-02'])

    // 200ms 后 1 号的慢请求才返回：结果应被丢弃，页面仍是 2 号
    await new Promise((r) => setTimeout(r, 200))
    await flushPromises()
    expect(wrapper.findAll('.an-group-name').map((h) => h.text())).toEqual(['日本-02'])
    expect(wrapper.text()).toContain('hy2-56123')
    expect(wrapper.text()).not.toContain('vless-443')
    expect(wrapper.text()).not.toContain('没有匹配的入站')

    // 切回 1 号：慢请求已经把结果写进缓存，不再新增请求
    const callsBefore = adminApi.listXrayInbounds.mock.calls.length
    await chooseServerOption('香港-01')
    expect(adminApi.listXrayInbounds.mock.calls.length).toBe(callsBefore)
    expect(wrapper.findAll('.an-group-name').map((h) => h.text())).toEqual(['香港-01'])
  })
})

describe('Inbounds.vue — 两视图', () => {
  it('默认卡片视图，两个切换按钮都在，切换写 localStorage', async () => {
    const wrapper = await mountPage()

    expect(wrapper.find('.ib-cards').exists()).toBe(true)
    expect(viewButtons(wrapper).map((b) => b.text())).toEqual(['卡片', '表格'])

    await viewButtons(wrapper)[1].trigger('click')
    await flushPromises()
    expect(wrapper.find('.an-table').exists()).toBe(true) // 表格视图 = 复用 InboundTable
    expect(localStorage.getItem('inbounds-view-mode')).toBe('table')

  })

  it('localStorage 里的视图选择在重新挂载后恢复', async () => {
    localStorage.setItem('inbounds-view-mode', 'table')
    const wrapper = await mountPage()
    expect(wrapper.find('.an-table').exists()).toBe(true)
  })

  it('卡片视图按服务器分组，全量后列出两台 xray 服务器（3x-ui 不参与）', async () => {
    const wrapper = await mountAll()
    const heads = wrapper.findAll('.an-group-name').map((h) => h.text())
    expect(heads).toEqual(['香港-01', '日本-02'])
    expect(wrapper.text()).not.toContain('3xui-面板')
  })
})

describe('Inbounds.vue — 四维筛选 + 搜索 + 排序', () => {
  it('四个筛选维度都在（服务器 / 地区 / 协议 / 状态）', async () => {
    await mountPage()
    const texts = [...document.body.querySelectorAll('.ch-select-trigger')].map((t) =>
      (t.textContent || '').trim(),
    )
    // 服务器筛选首屏显示的是选中节点名，不是「全部服务器」
    expect(texts.some((t) => t.includes('香港-01'))).toBe(true)
    expect(texts.some((t) => t.includes('全部地区'))).toBe(true)
    expect(texts.some((t) => t.includes('全部协议'))).toBe(true)
    expect(texts.some((t) => t.includes('全部状态'))).toBe(true)
    expect(texts.some((t) => t.includes('默认排序'))).toBe(true)
  })

  it('按服务器筛选：只留下该服务器的入站', async () => {
    const wrapper = await mountAll()
    await chooseServerOption('日本-02')
    expect(wrapper.findAll('.an-group-name').map((h) => h.text())).toEqual(['日本-02'])
  })

  it('按地区筛选：日本只剩 2 条（北京入站与香港入站都被筛掉）', async () => {
    const wrapper = await mountAll()
    await chooseOption('全部地区', '日本')
    expect(wrapper.text()).toContain('trojan-8443')
    expect(wrapper.text()).toContain('hy2-56123')
    expect(wrapper.text()).not.toContain('vless-443')
  })

  it('按协议筛选：hysteria 只剩 HY2 那条', async () => {
    const wrapper = await mountAll()
    await chooseOption('全部协议', 'HY2')
    expect(wrapper.text()).toContain('hy2-56123')
    expect(wrapper.text()).not.toContain('vless-443')
  })

  it('按运行状态筛选：异常 = 启用但节点离线', async () => {
    const wrapper = await mountAll()
    await chooseOption('全部状态', '异常')
    // node 2 离线，它上面的 hy2 入站是启用的 → 算异常
    expect(wrapper.text()).toContain('hy2-56123')
    expect(wrapper.text()).not.toContain('vless-443')
  })

  it('搜索：按备注 / 端口都能命中', async () => {
    const wrapper = await mountAll()
    const input = wrapper.find('.an-search input')

    await input.setValue('香港主入口')
    expect(wrapper.text()).toContain('vless-443')
    expect(wrapper.text()).not.toContain('trojan-8443')

    await input.setValue('56123')
    expect(wrapper.text()).toContain('hy2-56123')
    expect(wrapper.text()).not.toContain('vless-443')
  })

  it('排序按名称升序 + 清除筛选能恢复（回默认第一台）', async () => {
    const wrapper = await mountAll()
    await chooseOption('默认排序', '名称升序')
    // 卡片按服务器分组：排序作用在组内（分组优先于全局次序）。
    const group = wrapper.findAll('.ib-group')[0]
    const names = group.findAll('.ib-card-name').map((n) => n.text())
    expect(names).toEqual([...names].sort((a, b) => a.localeCompare(b, 'zh-CN')))
    expect(names.length).toBe(4)

    await wrapper.find('.an-search input').setValue('没有这条')
    expect(wrapper.text()).toContain('没有匹配的入站')

    const clear = wrapper.findAll('button').find((b) => b.text().includes('清除筛选'))
    expect(clear).toBeTruthy()
    await clear.trigger('click')
    await flushPromises()
    // 清除筛选回到默认第一台（香港-01 的 4 条），不是全量 5 条
    expect(wrapper.findAll('.ib-card').length).toBe(4)
  })
})

describe('Inbounds.vue — client_targets 分桶（PR #159 不退化）', () => {
  it('表格视图按「下发目标组合」分桶：公共组 / Xray+Clash / sing-box / 不订阅', async () => {
    const wrapper = await mountAll()
    await viewButtons(wrapper)[1].trigger('click')
    await flushPromises()

    const heads = wrapper.findAll('.an-group-name').map((h) => h.text())
    expect(heads).toContain('公共组（三个客户端都发）')
    expect(heads).toContain('Xray / Clash')
    expect(heads).toContain('sing-box')
    expect(heads).toContain('不产出订阅链接')

    // 每条入站只出现一次（跨节点共 5 条）
    const tags = wrapper.findAll('tbody td.mono').map((td) => td.text().split('·')[0].trim())
    const rows = wrapper.findAll('tbody tr').filter((tr) => tr.findAll('td.mono').length > 0)
    expect(rows.length).toBe(5)
    expect(tags.length).toBeGreaterThanOrEqual(5)
  })

  it('表格顶部总览给出每个客户端实际能拿到几条', async () => {
    const wrapper = await mountAll()
    await viewButtons(wrapper)[1].trigger('click')
    await flushPromises()

    const summary = wrapper.findAll('.an-summary-chip').map((c) => c.text().replace(/\s+/g, ' '))
    // 可下发共 3 条（socks 不进订阅）：公共组 2（vless + hy2）三家都算，
    // vmess 只给 Xray+Clash，trojan 只给 sing-box → 三家各 3 条。
    expect(summary).toContain('Xray 3')
    expect(summary).toContain('Clash 3')
    expect(summary).toContain('sing-box 3')
  })

  it('卡片视图的门面标记与下发目标一致（公共组 / 指定客户端）', async () => {
    const wrapper = await mountAll()
    const text = wrapper.text()
    expect(text).toContain('公共组')
    expect(text).toContain('Xray / Clash')
    expect(text).toContain('sing-box')
    expect(text).toContain('不订阅')
  })
})

describe('Inbounds.vue — 批量操作', () => {
  it('跨服务器勾选用「节点:入站」键，同 id 不同节点互不影响', async () => {
    const wrapper = await mountAll()
    const cards = wrapper.findAll('.ib-card')
    // 卡片 1：香港 vless；卡片 3：香港 trojan(id=3)；卡片 5：日本 hy2(id=3)
    await cards[0].find('.ib-card-check').setValue(true)
    await cards[2].find('.ib-card-check').setValue(true)
    await cards[4].find('.ib-card-check').setValue(true)
    await flushPromises()

    expect(wrapper.text()).toContain('3 个已选')
  })

  it('批量停用：逐条调 updateXrayInbound(enabled:false)，带各自的节点 id', async () => {
    const wrapper = await mountAll()
    const cards = wrapper.findAll('.ib-card')
    await cards[0].find('.ib-card-check').setValue(true)
    await cards[4].find('.ib-card-check').setValue(true)
    await flushPromises()

    const stop = wrapper.findAll('.ib-bulk-actions button').find((b) => b.text() === '停用')
    await stop.trigger('click')
    await flushPromises()

    expect(adminApi.updateXrayInbound).toHaveBeenCalledWith(1, 1, { enabled: false })
    expect(adminApi.updateXrayInbound).toHaveBeenCalledWith(2, 3, { enabled: false })
  })

  it('批量删除：按节点分组调用 batch-delete', async () => {
    vi.stubGlobal('confirm', vi.fn(() => true))
    const wrapper = await mountAll()
    const cards = wrapper.findAll('.ib-card')
    await cards[0].find('.ib-card-check').setValue(true)
    await cards[4].find('.ib-card-check').setValue(true)
    await flushPromises()

    const del = wrapper.findAll('.ib-bulk-actions button').find((b) => b.text().includes('删除选中'))
    await del.trigger('click')
    await flushPromises()

    expect(adminApi.batchDeleteXrayInbounds).toHaveBeenCalledWith(1, [1])
    expect(adminApi.batchDeleteXrayInbounds).toHaveBeenCalledWith(2, [3])
  })

  it('单条启停开关走 updateXrayInbound', async () => {
    const wrapper = await mountPage()
    const card = wrapper.findAll('.ib-card')[0]
    const toggle = card.find('.an-toggle input')
    await toggle.trigger('change')
    await flushPromises()

    expect(adminApi.updateXrayInbound).toHaveBeenCalledWith(1, 1, { enabled: false })
  })
})
