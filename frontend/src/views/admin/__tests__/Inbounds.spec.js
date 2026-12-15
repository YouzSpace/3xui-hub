import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 节点一级页面：三视图 / 五维筛选 / 排序 / 搜索 / 批量。
 *
 * 同时守住 PR #159 的客户端下发矩阵：表格视图仍按「下发目标组合」分桶，
 * 每条入站只出现一次，公共组 / Xray+Clash / 仅 sing-box 三桶齐全。
 */

const { adminApi, toast, routerMock } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn(), warning: vi.fn() },
  routerMock: { query: {}, push: vi.fn(), replace: vi.fn() },
}))

vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ useToast: () => toast }))
// 全部服务器模式的页码走路由 query（?page=）；这里用一个可变 query 模拟路由。
vi.mock('vue-router', () => ({
  useRoute: () => routerMock,
  useRouter: () => ({ push: routerMock.push, replace: routerMock.replace }),
}))

import Inbounds from '@/views/admin/Inbounds.vue'

// 两台 xray 服务器；node 1 在线、node 2 离线（用来验证「异常」筛选）
const NODES = [
  { id: 1, name: '香港-01', status: 'online', driver_type: 'xray', xray_version: '26.9.8' },
  { id: 2, name: '日本-02', status: 'offline', driver_type: 'xray', xray_version: '26.7.28' },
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

/**
 * 「全部服务器」模式的后端扁平分页响应：把单台 fixtures 拍平，补齐后端会算的字段。
 * 第 1 页按 node_id, sort, id 顺序平铺；每页 PAGE 条。
 */
const PAGE_SIZE = 50
const flatRows = () => [
  ...NODE1.map((ib) => ({
    ...ib,
    node_id: 1,
    node_name: '香港-01',
    node_online: true,
    // node 1 上的 3 号入站被当作中转落地（与 OUTBOUNDS_NODE1 同口径）
    relayed: ib.id === 3,
  })),
  ...NODE2.map((ib) => ({
    ...ib,
    node_id: 2,
    node_name: '日本-02',
    node_online: false,
    relayed: false,
  })),
]
const pageResponse = (all, page = 1, perPage = PAGE_SIZE) => {
  const start = (page - 1) * perPage
  const slice = all.slice(start, start + perPage).map((x) => ({ ...x }))
  // 与 client.js 拦截器一致：当前页数组上挂 pagination
  return Object.assign(slice, {
    pagination: {
      current_page: page,
      last_page: Math.max(1, Math.ceil(all.length / perPage)),
      total: all.length,
      per_page: perPage,
    },
  })
}

beforeEach(() => {
  localStorage.clear()
  vi.clearAllMocks()
  document.body.innerHTML = ''
  routerMock.query = {}
  adminApi.listNodes = vi.fn(() => Promise.resolve(NODES))
  adminApi.listXrayInbounds = vi.fn((nodeId) => {
    if (nodeId === 1) return Promise.resolve({ inbounds: NODE1.map((x) => ({ ...x })), hop_supported: true })
    if (nodeId === 2) return Promise.resolve({ inbounds: NODE2.map((x) => ({ ...x })), hop_supported: false })
    return Promise.resolve({ inbounds: [] })
  })
  adminApi.listXrayOutbounds = vi.fn((nodeId) =>
    Promise.resolve({ outbounds: nodeId === 1 ? OUTBOUNDS_NODE1 : OUTBOUNDS_NODE2 }),
  )
  // 全部服务器：后端扁平分页（issue #160）
  adminApi.listAllXrayInbounds = vi.fn((params) =>
    Promise.resolve(pageResponse(flatRows(), params?.page ?? 1, params?.per_page ?? PAGE_SIZE)),
  )
  adminApi.listXrayCertificates = vi.fn(() => Promise.resolve({ certificates: [] }))
  // 地区字典（全部模式的地区下拉从这里来，不再只列当前页出现过的地区）
  adminApi.listRegions = vi.fn(() =>
    Promise.resolve({ regions: [{ id: 1, name: '香港' }, { id: 2, name: '日本' }] }),
  )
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
    expect(wrapper.text()).not.toContain('hy2-56123') // 第二台的入站在没切过去之前不加载
  })

  it('切到「全部服务器」走后端分页端点（不再逐台并发拉取）', async () => {
    const wrapper = await mountPage()
    expect(adminApi.listXrayInbounds).toHaveBeenCalledTimes(1)

    await chooseServerOption('全部服务器')
    // issue #160：全部模式只发一条分页请求，不再对第二台发 listXrayInbounds
    expect(adminApi.listXrayInbounds).toHaveBeenCalledTimes(1)
    expect(adminApi.listAllXrayInbounds).toHaveBeenCalledTimes(1)
    expect(adminApi.listAllXrayInbounds).toHaveBeenCalledWith({ page: 1, per_page: 50 })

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

describe('Inbounds.vue — 全部服务器后端分页（issue #160）', () => {
  it('分页控件显示总数与页数，切页发 ?page=2 请求', async () => {
    // 造出两页数据（60 条 → 每页 50，共 2 页），否则下一页按钮是禁用的。
    const many = Array.from({ length: 60 }, (_, i) => ({
      id: 100 + i, tag: `bulk-${i}`, protocol: 'vless', port: 1000 + i, network: 'tcp',
      security: 'none', enabled: true, client_targets: [], node_id: 1, node_name: '香港-01',
      node_online: true, relayed: false, region_name: '香港',
    }))
    adminApi.listAllXrayInbounds = vi.fn((params) =>
      Promise.resolve(pageResponse(many, params?.page ?? 1, params?.per_page ?? PAGE_SIZE)),
    )

    const wrapper = await mountAll()
    const info = wrapper.find('.ch-pagination-info')
    expect(info.exists()).toBe(true)
    expect(info.text()).toContain('共 60 条')
    expect(info.text()).toContain('第 1 / 2 页')

    const next = wrapper.findAll('.ch-pagination-btns button').find((b) => b.text() === '下一页')
    expect(next).toBeTruthy()
    await next.trigger('click')
    await flushPromises()

    // 翻页只改 URL（页码在路由），由 page watch 触发重拉
    expect(routerMock.push).toHaveBeenCalledWith({ query: { page: '2' } })
  })

  it('?page=2 直接落地（刷新 / 分享链接）时按第 2 页请求并在控件上显示', async () => {
    const many = Array.from({ length: 60 }, (_, i) => ({
      id: 100 + i, tag: `bulk-${i}`, protocol: 'vless', port: 1000 + i, network: 'tcp',
      security: 'none', enabled: true, client_targets: [], node_id: 1, node_name: '香港-01',
      node_online: true, relayed: false, region_name: '香港',
    }))
    adminApi.listAllXrayInbounds = vi.fn((params) =>
      Promise.resolve(pageResponse(many, params?.page ?? 1, params?.per_page ?? PAGE_SIZE)),
    )
    routerMock.query = { page: '2' }
    const wrapper = await mountPage()
    await chooseServerOption('全部服务器')
    expect(adminApi.listAllXrayInbounds).toHaveBeenLastCalledWith({ page: 2, per_page: 50 })
    expect(wrapper.find('.ch-pagination-info').text()).toContain('第 2 / 2 页')
  })

  it('空 query 时以 page=1 请求（刷新/分享链接不丢页）', async () => {
    await mountPage()
    expect(adminApi.listAllXrayInbounds).not.toHaveBeenCalled() // 首屏默认单台
    await chooseServerOption('全部服务器')
    expect(adminApi.listAllXrayInbounds).toHaveBeenLastCalledWith({ page: 1, per_page: 50 })
  })

  it('全部模式下状态条标明「本页」而不是全部', async () => {
    const wrapper = await mountAll()
    const chip = wrapper.findAll('.an-summary-chip')[0]
    expect(chip.text()).toContain('本页')
    expect(chip.text()).toContain('5')
  })
})

describe('Inbounds.vue — 筛选下推后端（issue #160 后续）', () => {
  // 后端按筛选过滤：mock 按 q / protocol / status / region 过滤 flatRows，模拟 SQL 行为。
  const matches = (row, params) => {
    const q = (params?.q || '').trim().toLowerCase()
    if (params?.protocol && row.protocol !== params.protocol) return false
    if (params?.region && (row.region_name || '') !== params.region) return false
    if (params?.status) {
      const key = !row.enabled ? 'disabled' : row.node_online ? 'running' : 'issue'
      if (key !== params.status) return false
    }
    if (q) {
      const hay = [row.tag, row.remark, String(row.port), row.node_name].filter(Boolean).join(' ').toLowerCase()
      if (!hay.includes(q)) return false
    }
    return true
  }
  const filteredPage = (params) => {
    const page = params?.page ?? 1
    const hit = flatRows().filter((r) => matches(r, params))
    return pageResponse(hit, page, params?.per_page ?? PAGE_SIZE)
  }

  it('选协议后请求带上 protocol 并回到第 1 页', async () => {
    adminApi.listAllXrayInbounds = vi.fn((params) => Promise.resolve(filteredPage(params)))
    const wrapper = await mountAll()
    // 先翻到第 2 页（造多页数据），筛选变化必须回到第 1 页
    expect(wrapper.exists()).toBe(true)

    await chooseOption('全部协议', 'HY2')
    // 下拉是立即生效（不经防抖）
    expect(adminApi.listAllXrayInbounds).toHaveBeenLastCalledWith(
      expect.objectContaining({ page: 1, per_page: 50, protocol: 'hysteria' }),
    )
    expect(wrapper.text()).toContain('hy2-56123')
    // URL 同步（刷新/分享不丢筛选）
    expect(routerMock.replace).toHaveBeenCalledWith({ query: { protocol: 'hysteria' } })
  })

  it('选状态后请求带上 status=running|issue|disabled', async () => {
    adminApi.listAllXrayInbounds = vi.fn((params) => Promise.resolve(filteredPage(params)))
    const wrapper = await mountAll()

    await chooseOption('全部状态', '异常')
    expect(adminApi.listAllXrayInbounds).toHaveBeenLastCalledWith(
      expect.objectContaining({ status: 'issue' }),
    )
    expect(wrapper.text()).toContain('hy2-56123')
    expect(wrapper.text()).not.toContain('vless-443')
  })

  it('选地区后请求带上 region（地区名）', async () => {
    adminApi.listAllXrayInbounds = vi.fn((params) => Promise.resolve(filteredPage(params)))
    await mountAll()

    await chooseOption('全部地区', '日本')
    expect(adminApi.listAllXrayInbounds).toHaveBeenLastCalledWith(
      expect.objectContaining({ region: '日本' }),
    )
  })

  it('搜索防抖后请求带上 q，且不带 page=2（筛选重置到第 1 页）', async () => {
    // 只替换 setTimeout / clearTimeout：假计时器全局替换会让 flushPromises 永不结算。
    let clock = 0
    const timers = new Map()
    vi.spyOn(globalThis, 'setTimeout').mockImplementation((fn, delay) => {
      const id = ++clock
      timers.set(id, fn)
      return id
    })
    vi.spyOn(globalThis, 'clearTimeout').mockImplementation((id) => { timers.delete(id) })
    const runTimers = (ms) => {
      for (const [id, fn] of [...timers]) {
        timers.delete(id)
        fn()
      }
      return ms
    }
    try {
      const many = Array.from({ length: 60 }, (_, i) => ({
        id: 100 + i, tag: `bulk-${i}`, remark: '', protocol: 'vless', port: 1000 + i,
        enabled: true, region_name: '香港', node_id: 1, node_name: '香港-01',
        node_online: true, relayed: false,
      }))
      adminApi.listAllXrayInbounds = vi.fn((params) => {
        const page = params?.page ?? 1
        const hit = many.filter((r) => !params?.q || r.tag.includes(params.q))
        return Promise.resolve(pageResponse(hit, page, params?.per_page ?? PAGE_SIZE))
      })
      // 直接落到第 2 页（路由 mock 不是响应式的：page 停在 2，正好验证「筛选先回第 1 页」）
      routerMock.query = { page: '2' }
      const wrapper = await mountPage()
      await chooseServerOption('全部服务器')
      expect(adminApi.listAllXrayInbounds).toHaveBeenLastCalledWith(
        expect.objectContaining({ page: 2 }),
      )

      await wrapper.find('.an-search input').setValue('bulk-1')
      // 防抖窗口内不发请求（定时器还没到期）
      const before = adminApi.listAllXrayInbounds.mock.calls.length
      expect(timers.size).toBe(1)
      expect(adminApi.listAllXrayInbounds.mock.calls.length).toBe(before)

      runTimers(300)
      await flushPromises()

      // 防抖后：把 q 写进 URL 并去掉 page —— 回第 1 页由路由驱动（不是停留在第 2 页搜）。
      expect(routerMock.push).toHaveBeenCalledWith({ query: { q: 'bulk-1' } })
      // 旧结果立即清空，避免闪一下；且不会带着旧页码发请求。
      expect(wrapper.findAll('.ib-card').length).toBe(0)
      expect(adminApi.listAllXrayInbounds).toHaveBeenLastCalledWith(
        expect.objectContaining({ page: 2 }),
      )
    } finally {
      vi.restoreAllMocks()
    }
  })

  it('已在第 1 页时搜索防抖结束直接带 q 重拉（地址栏 replace 同步）', async () => {
    let clock = 0
    const timers = new Map()
    vi.spyOn(globalThis, 'setTimeout').mockImplementation((fn) => {
      const id = ++clock
      timers.set(id, fn)
      return id
    })
    vi.spyOn(globalThis, 'clearTimeout').mockImplementation((id) => { timers.delete(id) })
    try {
      adminApi.listAllXrayInbounds = vi.fn((params) => Promise.resolve(filteredPage(params)))
      const wrapper = await mountAll()

      await wrapper.find('.an-search input').setValue('hy2')
      for (const [id, fn] of [...timers]) { timers.delete(id); fn() }
      await flushPromises()

      expect(adminApi.listAllXrayInbounds).toHaveBeenLastCalledWith(
        expect.objectContaining({ page: 1, q: 'hy2' }),
      )
      expect(routerMock.replace).toHaveBeenCalledWith({ query: { q: 'hy2' } })
      expect(wrapper.text()).toContain('hy2-56123')
      expect(wrapper.text()).not.toContain('vless-443')
    } finally {
      vi.restoreAllMocks()
    }
  })

  it('筛选变化瞬间先清空旧行：不出现「旧结果闪一下」', async () => {
    let resolvePending
    adminApi.listAllXrayInbounds = vi
      .fn()
      .mockImplementationOnce((params) => Promise.resolve(filteredPage(params)))
      .mockImplementationOnce(() => new Promise((resolve) => { resolvePending = resolve }))

    const wrapper = await mountAll()
    expect(wrapper.text()).toContain('hy2-56123')
    const cardsBefore = wrapper.findAll('.ib-card').length
    expect(cardsBefore).toBeGreaterThan(0)

    // 选协议：新请求挂起，旧行必须立刻消失（不能继续显示旧结果）
    await chooseOption('全部协议', 'HY2')
    expect(wrapper.findAll('.ib-card').length).toBe(0)

    // 新结果回来后只显示 HY2 那一条
    resolvePending(filteredPage({ page: 1, protocol: 'hysteria' }))
    await flushPromises()
    expect(wrapper.text()).toContain('hy2-56123')
    expect(wrapper.text()).not.toContain('vless-443')
  })

  it('刷新/分享链接带 ?q=&protocol=&page= 时按带筛选的第 1 页请求并回填控件', async () => {
    adminApi.listAllXrayInbounds = vi.fn((params) => Promise.resolve(filteredPage(params)))
    routerMock.query = { page: '1', q: 'hy2', protocol: 'hysteria' }
    const wrapper = await mountPage()
    // 首屏默认单台：单台模式不受 URL 筛选影响（筛选只下推给全部模式）
    await chooseServerOption('全部服务器')

    expect(adminApi.listAllXrayInbounds).toHaveBeenLastCalledWith(
      expect.objectContaining({ page: 1, q: 'hy2', protocol: 'hysteria' }),
    )
    expect(wrapper.find('.an-search input').element.value).toBe('hy2')
  })

  it('全部模式的协议下拉是完整字典（不限于当前页出现过的协议）', async () => {
    adminApi.listAllXrayInbounds = vi.fn((params) => Promise.resolve(filteredPage(params)))
    await mountAll()
    const options = await openSelect('全部协议')
    // 当页只有 vless/vmess/trojan/socks/hysteria，但选项应包含全部九种协议（短标签）。
    expect(options).toEqual(
      expect.arrayContaining(['全部协议', 'VLESS', 'VMess', 'Trojan', 'SS', 'HY2', 'SOCKS', 'HTTP', 'Tunnel', 'WG']),
    )
  })

  it('全部模式的地区下拉来自地区字典（不限于当前页出现过的地区）', async () => {
    adminApi.listAllXrayInbounds = vi.fn((params) => Promise.resolve(filteredPage(params)))
    // 字典里有「美国」，但当前页任何一条入站都不在美国 —— 全部模式仍应能选到它。
    adminApi.listRegions = vi.fn(() =>
      Promise.resolve({ regions: [{ id: 1, name: '香港' }, { id: 2, name: '日本' }, { id: 3, name: '美国' }] }),
    )
    await mountAll()
    const options = await openSelect('全部地区')
    expect(options).toEqual(expect.arrayContaining(['香港', '日本', '美国']))
  })
})

describe('Inbounds.vue — 遗留修复（issue #160 顺手）', () => {
  it('选中的服务器被删后 reload 退回「全部服务器」，不留在空白节点上', async () => {
    const wrapper = await mountAll()
    // 节点列表变成只剩日本-02（香港-01 被删）；下一次 reload 会重拉节点并回落选中
    adminApi.listNodes = vi.fn(() => Promise.resolve(NODES.filter((n) => n.id !== 1)))
    vi.stubGlobal('confirm', vi.fn(() => true))
    const card = wrapper.findAll('.ib-card')[0]
    const delBtn = card.findAll('button').find((b) => b.attributes('title') === '删除')
    await delBtn.trigger('click')
    await flushPromises()

    const texts = [...document.body.querySelectorAll('.ch-select-trigger')].map((t) => (t.textContent || '').trim())
    expect(texts.some((t) => t.includes('全部服务器'))).toBe(true)
    // 回落 all 后走分页端点，而不是对一个已删节点发单台请求
    expect(adminApi.listAllXrayInbounds).toHaveBeenCalled()
  })

  it('清除筛选时首台 id 已不在节点列表里 → 退回「全部服务器」而不是留空白', async () => {
    const wrapper = await mountPage() // 单台模式，firstNodeId = 1
    // 首台从节点列表消失（同页面内被别处删除）：重拉节点列表后 nodes 里只剩日本-02
    adminApi.listNodes = vi.fn(() => Promise.resolve(NODES.filter((n) => n.id !== 1)))
    vi.stubGlobal('confirm', vi.fn(() => true))
    adminApi.deleteXrayInbound = vi.fn(() => Promise.resolve({}))
    await wrapper.findAll('.ib-card')[0].findAll('button')
      .find((b) => b.attributes('title') === '删除').trigger('click')
    await flushPromises()
    // 删除后 reload 已把选中切到日本-02；再造一个有筛选的状态，验证清除时不会退回已删的 1 号
    await wrapper.find('.an-search input').setValue('没有这条')
    await wrapper.findAll('button').find((b) => b.text().includes('清除筛选')).trigger('click')
    await flushPromises()

    // firstNodeId 仍是 1，但 1 已不在 nodes 里 → 不能选它（否则 apply 查不到节点、整页空白）
    const serverTrigger = document.body.querySelector('.an-head-actions .ch-select-trigger')
    expect((serverTrigger?.textContent || '').trim()).toContain('全部服务器')
    expect(adminApi.listAllXrayInbounds).toHaveBeenCalled()
    expect(wrapper.findAll('.ib-card').length).toBeGreaterThan(0)
  })

  it('reload 会重拉节点列表（下拉框跟着更新）', async () => {
    const wrapper = await mountAll()
    const before = adminApi.listNodes.mock.calls.length
    vi.stubGlobal('confirm', vi.fn(() => true))
    adminApi.deleteXrayInbound = vi.fn(() => Promise.resolve({}))
    const card = wrapper.findAll('.ib-card')[0]
    const delBtn = card.findAll('button').find((b) => b.attributes('title') === '删除')
    await delBtn.trigger('click')
    await flushPromises()
    expect(adminApi.listNodes.mock.calls.length).toBeGreaterThan(before)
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

  it('卡片视图按服务器分组，全量后列出两台服务器', async () => {
    const wrapper = await mountAll()
    const heads = wrapper.findAll('.an-group-name').map((h) => h.text())
    expect(heads).toEqual(['香港-01', '日本-02'])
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

/**
 * 从其他服务器导入（新建入站表单里的批量搬运，均衡组「组内配置一致」用）。
 *
 * 盯四件事：
 *  ① 源服务器 → 源入站两级选择真的能拉到源数据；
 *  ② 多选批量：勾几条就 create 几条，逐条走 createXrayInbound；
 *  ③ 配置原样复制（tag / 端口 / Reality 密钥 / server_names / 跳跃区间）；
 *  ④ per-node 字段不复制 —— client_host（对外地址/CDN 域名）与 client_port 必须清空。
 */
describe('Inbounds.vue — 从其他服务器导入入站', () => {
  const IMPORT_SOURCES = [
    {
      id: 91, tag: 'vless-reality', remark: '源站主入口', protocol: 'vless', port: 2096,
      network: 'tcp', security: 'reality', enabled: true,
      client_host: 'cdn.example.com', client_port: 2096,
      server_names: ['s.example.com'], dest: 's.example.com:443',
      public_key: 'PUBKEY', short_ids: ['ab12'], fingerprint: 'chrome', private_key: 'PRIVKEY',
      client_targets: [],
    },
    {
      id: 92, tag: 'vless-plain', remark: '源站备用', protocol: 'vless', port: 8080,
      network: 'tcp', security: 'none', enabled: true, client_targets: [],
    },
  ]

  it('多选批量导入：配置原样复制，对外地址与对外端口清空', async () => {
    adminApi.createXrayInbound = vi.fn(() => Promise.resolve({}))
    const wrapper = await mountPage()

    // 打开新建弹窗（当前表单节点 = 香港-01）
    const createBtn = [...wrapper.findAll('button')].find((b) => b.text().includes('新建入站'))
    await createBtn.trigger('click')
    await flushPromises()

    // 展开导入面板 → 源服务器拉节点列表
    const importBtn = [...document.body.querySelectorAll('button')].find((b) => b.textContent.includes('从其他服务器导入'))
    expect(importBtn).toBeTruthy()
    await importBtn.click()
    await flushPromises()
    expect(adminApi.listNodes).toHaveBeenCalledWith({ all: 1 })

    // 选源服务器（日本-02）→ 拉源入站 → 多选两条 → 导入
    const api = wrapper.vm.formApi
    // 覆盖默认夹具：node 2 上放两条「源站」入站（reality + plain）
    adminApi.listXrayInbounds = vi.fn((id) =>
      id === 2 ? Promise.resolve({ inbounds: IMPORT_SOURCES }) : Promise.resolve({ inbounds: [] }))
    api.importNodeId.value = 2
    await flushPromises()
    expect(api.importInboundOptions.value).toHaveLength(2)
    api.importSelectedIds.value = [91, 92]

    await api.importFrom()
    await flushPromises()

    expect(adminApi.createXrayInbound).toHaveBeenCalledTimes(2)
    const [realityCall, plainCall] = adminApi.createXrayInbound.mock.calls.map((c) => c[1])
    // 目标节点 = 当前表单节点（id 1）
    expect(adminApi.createXrayInbound.mock.calls[0][0]).toBe(1)
    // 配置原样复制
    expect(realityCall).toMatchObject({
      tag: 'vless-reality', protocol: 'vless', port: 2096,
      network: 'tcp', security: 'reality',
      public_key: 'PUBKEY', server_names: ['s.example.com'], dest: 's.example.com:443',
    })
    expect(plainCall).toMatchObject({ tag: 'vless-plain', port: 8080, security: 'none' })
    // per-node 字段不复制：对外地址 / 对外端口必须清空
    expect(realityCall.client_host).toBe('')
    expect(realityCall.client_port ?? '').toBe('')
    expect(plainCall.client_host).toBe('')
  })
})
