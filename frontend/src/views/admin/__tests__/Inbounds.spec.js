import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 节点一级页面（对齐 FLYX）：三视图 / 五维筛选 / 排序 / 搜索 / 批量。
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

const chooseOption = async (selectLabel, optionLabel) => {
  await openSelect(selectLabel)
  const opt = [...document.body.querySelectorAll('.ch-select-option')].find(
    (o) => o.textContent.trim().includes(optionLabel),
  )
  expect(opt, `下拉「${selectLabel}」里应有「${optionLabel}」`).toBeTruthy()
  opt.click()
  await flushPromises()
}

const viewButtons = (wrapper) => wrapper.findAll('.ib-vbtn')

describe('Inbounds.vue — 三视图', () => {
  it('默认卡片视图，三个切换按钮都在，切换写 localStorage', async () => {
    const wrapper = await mountPage()

    expect(wrapper.find('.ib-cards').exists()).toBe(true)
    expect(viewButtons(wrapper).map((b) => b.text())).toEqual(['卡片', '表格', '列表'])

    await viewButtons(wrapper)[1].trigger('click')
    await flushPromises()
    expect(wrapper.find('.an-table').exists()).toBe(true) // 表格视图 = 复用 InboundTable
    expect(localStorage.getItem('inbounds-view-mode')).toBe('table')

    await viewButtons(wrapper)[2].trigger('click')
    await flushPromises()
    expect(wrapper.find('.ib-list').exists()).toBe(true)
    expect(localStorage.getItem('inbounds-view-mode')).toBe('list')
  })

  it('localStorage 里的视图选择在重新挂载后恢复', async () => {
    localStorage.setItem('inbounds-view-mode', 'list')
    const wrapper = await mountPage()
    expect(wrapper.find('.ib-list').exists()).toBe(true)
  })

  it('卡片视图按服务器分组，列出了两台 xray 服务器（3x-ui 不参与）', async () => {
    const wrapper = await mountPage()
    const heads = wrapper.findAll('.an-group-name').map((h) => h.text())
    expect(heads).toEqual(['香港-01', '日本-02'])
    expect(wrapper.text()).not.toContain('3xui-面板')
  })
})

describe('Inbounds.vue — 五维筛选 + 搜索 + 排序', () => {
  it('五个筛选维度都在（服务器 / 地区 / 协议 / 是否中转 / 状态）', async () => {
    await mountPage()
    const texts = [...document.body.querySelectorAll('.ch-select-trigger')].map((t) =>
      (t.textContent || '').trim(),
    )
    expect(texts.some((t) => t.includes('全部服务器'))).toBe(true)
    expect(texts.some((t) => t.includes('全部地区'))).toBe(true)
    expect(texts.some((t) => t.includes('全部协议'))).toBe(true)
    expect(texts.some((t) => t.includes('全部（中转 / 直连）'))).toBe(true)
    expect(texts.some((t) => t.includes('全部状态'))).toBe(true)
    expect(texts.some((t) => t.includes('默认排序'))).toBe(true)
  })

  it('按服务器筛选：只留下该服务器的入站', async () => {
    const wrapper = await mountPage()
    await chooseOption('全部服务器', '日本-02')
    expect(wrapper.findAll('.an-group-name').map((h) => h.text())).toEqual(['日本-02'])
  })

  it('按地区筛选：日本只剩 2 条（北京入站与香港入站都被筛掉）', async () => {
    const wrapper = await mountPage()
    await chooseOption('全部地区', '日本')
    expect(wrapper.text()).toContain('trojan-8443')
    expect(wrapper.text()).toContain('hy2-56123')
    expect(wrapper.text()).not.toContain('vless-443')
  })

  it('按协议筛选：hysteria 只剩 HY2 那条', async () => {
    const wrapper = await mountPage()
    await chooseOption('全部协议', 'HY2')
    expect(wrapper.text()).toContain('hy2-56123')
    expect(wrapper.text()).not.toContain('vless-443')
  })

  it('按是否中转筛选：仅已中转只留被当作落地的那条，仅直连反之', async () => {
    const wrapper = await mountPage()

    await chooseOption('全部（中转 / 直连）', '仅已中转')
    expect(wrapper.text()).toContain('trojan-8443')
    expect(wrapper.text()).not.toContain('vless-443')

    await chooseOption('仅已中转', '仅直连')
    expect(wrapper.text()).toContain('vless-443')
    expect(wrapper.text()).not.toContain('trojan-8443')
  })

  it('按运行状态筛选：异常 = 启用但节点离线', async () => {
    const wrapper = await mountPage()
    await chooseOption('全部状态', '异常')
    // node 2 离线，它上面的 hy2 入站是启用的 → 算异常
    expect(wrapper.text()).toContain('hy2-56123')
    expect(wrapper.text()).not.toContain('vless-443')
  })

  it('搜索：按备注 / 端口都能命中', async () => {
    const wrapper = await mountPage()
    const input = wrapper.find('.ib-search input')

    await input.setValue('香港主入口')
    expect(wrapper.text()).toContain('vless-443')
    expect(wrapper.text()).not.toContain('trojan-8443')

    await input.setValue('56123')
    expect(wrapper.text()).toContain('hy2-56123')
    expect(wrapper.text()).not.toContain('vless-443')
  })

  it('排序按端口升序：卡片顺序按端口', async () => {
    const wrapper = await mountPage()
    await chooseOption('默认排序', '端口升序')

    // 卡片名 = 备注优先（订阅节点名优先展示），没有备注才用 tag
    const names = wrapper.findAll('.ib-card-name').map((n) => n.text())
    expect(names).toEqual(['vmess-80', '香港主入口', 'socks-1080', 'trojan-8443', '日本备份'])
  })

  it('排序按名称升序 + 清除筛选能恢复', async () => {
    const wrapper = await mountPage()
    await chooseOption('默认排序', '名称升序')
    // 卡片按服务器分组：排序作用在组内（与 FLYX 一致，分组优先于全局次序）。
    // 第一组是香港-01 的四条，检查组内按显示名升序。
    const group = wrapper.findAll('.ib-group')[0]
    const names = group.findAll('.ib-card-name').map((n) => n.text())
    expect(names).toEqual([...names].sort((a, b) => a.localeCompare(b, 'zh-CN')))
    expect(names.length).toBe(4)

    await wrapper.find('.ib-search input').setValue('没有这条')
    expect(wrapper.text()).toContain('没有匹配的入站')

    const clear = wrapper.findAll('button').find((b) => b.text().includes('清除筛选'))
    expect(clear).toBeTruthy()
    await clear.trigger('click')
    await flushPromises()
    expect(wrapper.findAll('.ib-card').length).toBe(5)
  })
})

describe('Inbounds.vue — client_targets 分桶（PR #159 不退化）', () => {
  it('表格视图按「下发目标组合」分桶：公共组 / Xray+Clash / sing-box / 不订阅', async () => {
    const wrapper = await mountPage()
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
    const wrapper = await mountPage()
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
    const wrapper = await mountPage()
    const text = wrapper.text()
    expect(text).toContain('公共组')
    expect(text).toContain('Xray / Clash')
    expect(text).toContain('sing-box')
    expect(text).toContain('不订阅')
  })
})

describe('Inbounds.vue — 批量操作', () => {
  it('跨服务器勾选用「节点:入站」键，同 id 不同节点互不影响', async () => {
    const wrapper = await mountPage()
    const cards = wrapper.findAll('.ib-card')
    // 卡片 1：香港 vless；卡片 3：香港 trojan(id=3)；卡片 5：日本 hy2(id=3)
    await cards[0].find('.ib-card-check').setValue(true)
    await cards[2].find('.ib-card-check').setValue(true)
    await cards[4].find('.ib-card-check').setValue(true)
    await flushPromises()

    expect(wrapper.text()).toContain('3 个已选')
  })

  it('批量停用：逐条调 updateXrayInbound(enabled:false)，带各自的节点 id', async () => {
    const wrapper = await mountPage()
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
    const wrapper = await mountPage()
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
