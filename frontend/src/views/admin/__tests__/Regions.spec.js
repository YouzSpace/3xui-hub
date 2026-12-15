import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 地区与调度页（Regions.vue）。
 *
 * 守的是三件容易只在前端炸掉的事：
 *  1. 总览数字确实渲染出来（/regions/overview 的 node_total / capacity_total / capacity_used）；
 *  2. 地区行字段口径（节点数、已绑 / 容量、capacity 为 null 显示「不限」）；
 *  3. 删有节点的地区时，后端拒绝的 msg 必须原样弹给管理员，不能被吞成「删除失败」。
 * 另外覆盖「展开地区 → 点迁移 → 弹窗打开」这条交互链路。
 */

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))

vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ useToast: () => toast }))

import Regions from '@/views/admin/Regions.vue'

const REGIONS = [
  { id: 1, name: '香港', sort: 0, node_count: 2, user_count: 900, capacity_total: 4000, capacity_used: 900 },
  // capacity_total = null → 页面显示「不限」，使用率显示「—」
  { id: 2, name: '日本', sort: 1, node_count: 1, user_count: 60, capacity_total: null, capacity_used: 60 },
]

const NODES = [
  { id: 11, name: 'hk-1', host: 'hk1.example.com', driver_type: 'xray', status: 'online', capacity: 2000, bound_users: 600, region_id: 1 },
  { id: 12, name: 'hk-2', host: 'hk2.example.com', driver_type: 'xray', status: 'offline', capacity: 2000, bound_users: 300, region_id: 1 },
  { id: 13, name: 'jp-1', host: 'jp1.example.com', driver_type: 'xray', status: 'online', capacity: null, bound_users: 60, region_id: 2 },
  { id: 14, name: 'free-1', host: 'f1.example.com', driver_type: 'xray', status: 'online', capacity: null, bound_users: 5, region_id: null },
]

// 卡片口径：已绑用户走 bound_users（去重人数），使用率 = capacity_used(席位)/capacity_total。
// 故意让两者数值不同（960 席位 vs 900 人数），回归到「拿绑定行数当人数」会直接变红。
const OVERVIEW = { node_total: 4, capacity_total: 4000, capacity_used: 960, bound_users: 900, unlimited_nodes: 2 }

// 建议容量：接口按 Go 字段名直出（Suggest / Confidence / Reason），前端两种命名都认
const RECS = {
  11: { NodeID: 11, Suggest: 342000, PerUserKB: 0, Basis: 'percent', Confidence: 'high', Samples: 42, Reason: '按占用百分比斜率推算，每用户约 0.0002%' },
  12: { NodeID: 12, Suggest: 8000, PerUserKB: 5, Basis: 'default', Confidence: 'low', Samples: 3, Reason: '样本不足，按默认 5KB/用户估算' },
}

beforeEach(() => {
  vi.clearAllMocks()
  // 每次返回副本：页面会就地改行（如严格开关的乐观回写），共享常量不能被一个用例改脏
  adminApi.listRegions = vi.fn(() => Promise.resolve(REGIONS.map((r) => ({ ...r }))))
  adminApi.listNodes = vi.fn(() => Promise.resolve(NODES.map((n) => ({ ...n }))))
  adminApi.regionOverview = vi.fn(() => Promise.resolve(OVERVIEW))
  // 入站归属（#入站级分组）：节点展开时带 inbounds（有效归属地区名）
  adminApi.listRegionNodes = vi.fn((id) =>
    Promise.resolve(
      NODES.filter((n) => n.region_id === id).map((n) => ({
        ...n,
        inbounds: id === 1 && n.id === 11
          ? [
              { id: 101, tag: 'vless-443', protocol: 'vless', port: 443, enabled: true, region_id: 1, region_name: '香港' },
              { id: 102, tag: 'hy2-8443', protocol: 'hysteria', port: 8443, enabled: true, region_id: null, region_name: null },
            ]
          : [],
      })),
    ),
  )
  // 地区页「端口」列（#入站级分组）：默认无端口；具体用例按需覆盖
  adminApi.listRegionPorts = vi.fn(() => Promise.resolve({ inbounds: [] }))
  adminApi.deleteRegion = vi.fn(() => Promise.resolve({}))
  adminApi.balanceRegion = vi.fn(() => Promise.resolve({ moved: 0 }))
  // 分组分发模式 / 严格模式：默认成功（各用例按需覆盖断言）
  adminApi.setRegionStrict = vi.fn(() => Promise.resolve({}))
  // 地区功能-22：默认无告警；推荐只给 hk-1（high）/ hk-2（low），其余拿不到
  adminApi.regionsAlerts = vi.fn(() => Promise.resolve({ alerts: [], counts: { warn: 0, critical: 0 } }))
  adminApi.capacityRecommend = vi.fn((id) => Promise.resolve(RECS[id] || null))
  // jsdom 没实现 confirm：默认返回 undefined（= 取消），这里显式确认
  vi.stubGlobal('confirm', vi.fn(() => true))
})

const mounted = []
afterEach(() => {
  mounted.forEach((w) => w.unmount())
  mounted.length = 0
  vi.unstubAllGlobals()
})

const mountPage = async () => {
  const wrapper = mount(Regions, { attachTo: document.body })
  mounted.push(wrapper)
  await flushPromises()
  return wrapper
}

const regionRow = (wrapper, name) => wrapper.findAll('tbody tr.rg-row').find((tr) => tr.text().includes(name))

describe('Regions.vue — 总览与地区列表', () => {
  // 剩余席位现算：在线且有容量上限的机器，逐台 capacity - bound_users，不足按 0。
  // NODES 里只有 hk-1 满足（online / 2000 / 绑 600）= 1400；hk-2 离线、jp-1 / free-1 不限容量。
  it('顶部总览渲染节点数 / 剩余席位 / 已绑（去重人数）/ 使用率', async () => {
    const wrapper = await mountPage()

    const values = wrapper.findAll('.rg-stat-value').map((n) => n.text())
    // 已绑取 bound_users=900（去重人数）；使用率 = 席位 960 / 席位合计 4000 = 24%
    expect(values).toEqual(['4', '1400', '900', '24%'])
    // 口径说明统一在卡片下方一行：不再有「÷ 地区数」，改为按在线机器算剩余席位
    const caption = wrapper.find('.rg-stats-caption').text()
    expect(caption).toContain('剩余席位按在线机器计算')
    expect(caption).toContain('2 台不限容量机器')
    expect(caption).not.toContain('÷')
  })

  it('总览接口不可用时按地区汇总兜底，不抛错也不弹错误', async () => {
    adminApi.regionOverview = vi.fn(() => Promise.reject({ message: '404 page not found' }))
    const wrapper = await mountPage()

    // 剩余席位按已加载在线节点现算（始终 1400）；席位 960 / 4000 = 24%；
    // bound_users 缺失时用各地区 user_count 之和（香港 900 + 日本 60 = 960）。
    // 不限容量机器也按已加载节点现算：jp-1 + free-1 = 2 台。
    const values = wrapper.findAll('.rg-stat-value').map((n) => n.text())
    expect(values).toEqual(['4', '1400', '960', '24%'])
    expect(wrapper.find('.rg-stats-caption').text()).toContain('2 台不限容量机器')
    expect(toast.error).not.toHaveBeenCalled()
  })

  it('地区行：节点数、已绑 / 容量、capacity 为空显示「不限」', async () => {
    const wrapper = await mountPage()

    const hk = regionRow(wrapper, '香港')
    expect(hk.text()).toContain('香港')
    expect(hk.text()).toContain('2')
    expect(hk.text()).toContain('900 / 4000')
    expect(hk.text()).toContain('23%') // 900 / 4000 四舍五入

    const jp = regionRow(wrapper, '日本')
    expect(jp.text()).toContain('60 / 不限')
    // 容量不限时没有使用率进度条，显示占位符
    expect(jp.find('.ch-progress').exists()).toBe(false)
  })

  it('未归属节点单独一块显示，并带「设置归属 / 容量」入口', async () => {
    const wrapper = await mountPage()

    expect(wrapper.text()).toContain('未归属节点（全量下发）')
    const freeRow = wrapper.findAll('tbody tr').find((tr) => tr.text().includes('free-1'))
    expect(freeRow).toBeTruthy()
    expect(freeRow.text()).toContain('设置归属 / 容量')
  })
})

describe('Regions.vue — 迁移入口', () => {
  it('展开地区后点「迁移」打开迁移弹窗，并列出其他节点作为目标', async () => {
    const wrapper = await mountPage()

    // 点地区行展开该地区的节点表
    await regionRow(wrapper, '香港').trigger('click')
    await flushPromises()
    expect(adminApi.listRegionNodes).toHaveBeenCalledWith(1)

    const nodeRow = wrapper.findAll('tbody tr').find((tr) => tr.text().includes('hk-1'))
    const migrateBtn = nodeRow.findAll('button').find((b) => b.text() === '迁移')
    expect(migrateBtn).toBeTruthy()
    await migrateBtn.trigger('click')
    await flushPromises()

    expect(wrapper.vm.migOpen).toBe(true)
    // Modal 走 Teleport 到 body，标题不在 wrapper 里
    expect(document.body.textContent).toContain('迁移 · hk-1')
    // 目标节点排除自己，其余 3 台都能选
    expect(wrapper.vm.targetOptions.map((o) => o.value)).toEqual([12, 13, 14])
  })
})

describe('Regions.vue — 地区内节点改归属 / 移出', () => {
  // 内表精确找节点行（外层还有一条 colspan 容器行，text 也含节点名）
  const nodeRowOf = (wrapper, name) =>
    wrapper.findAll('table.rg-table--inner tbody tr').find((tr) => tr.findAll('td')[0]?.text() === name)

  it('展开地区后每个节点行都有「设置归属 / 容量」入口（不再只能在未归属块里改）', async () => {
    const wrapper = await mountPage()
    await regionRow(wrapper, '香港').trigger('click')
    await flushPromises()

    expect(nodeRowOf(wrapper, 'hk-1').findAll('button').some((b) => b.text() === '设置归属 / 容量')).toBe(true)
    expect(nodeRowOf(wrapper, 'hk-2').findAll('button').some((b) => b.text() === '设置归属 / 容量')).toBe(true)
  })

  it('在地区内点「设置归属 / 容量」把节点移出地区（region_id=null）并刷新列表', async () => {
    adminApi.setNodeRegion = vi.fn(() => Promise.resolve({}))
    adminApi.setNodeCapacity = vi.fn(() => Promise.resolve({}))
    const wrapper = await mountPage()
    await regionRow(wrapper, '香港').trigger('click')
    await flushPromises()
    expect(adminApi.listRegions).toHaveBeenCalledTimes(1)

    await nodeRowOf(wrapper, 'hk-1').findAll('button').find((b) => b.text() === '设置归属 / 容量').trigger('click')
    await flushPromises()
    expect(wrapper.vm.assignOpen).toBe(true)
    // 下拉带「不设置」（= 移出）与当前归属「香港」
    expect(wrapper.vm.regionOptions[0].label).toContain('不设置')
    expect(wrapper.vm.regionOptions.map((o) => o.label)).toContain('香港')

    // 归属选「不设置」= 移出地区（region_id=null → 裸机全量下发）
    wrapper.vm.assignRegionId = null
    await wrapper.vm.saveAssign()
    await flushPromises()

    expect(adminApi.setNodeRegion).toHaveBeenCalledWith(11, null)
    expect(toast.success).toHaveBeenCalledWith('已保存')
    expect(adminApi.listRegions).toHaveBeenCalledTimes(2)
  })

  it('在地区内也能改容量（以前进了地区就改不了）', async () => {
    adminApi.setNodeRegion = vi.fn(() => Promise.resolve({}))
    adminApi.setNodeCapacity = vi.fn(() => Promise.resolve({}))
    const wrapper = await mountPage()
    // 单元级调用 openAssign（不经点击）：节点行铺满内表，但这里只关心容量提交
    wrapper.vm.openAssign(NODES.find((n) => n.id === 11))
    await flushPromises()
    wrapper.vm.assignCapacity = '5000'
    await wrapper.vm.saveAssign()
    await flushPromises()

    expect(adminApi.setNodeCapacity).toHaveBeenCalledWith(11, 5000)
  })
})

/**
 * 组级下发模型（feat/group-level-dispatch）：
 *  - 节点弹窗**只有**「所属地区 + 容量」两项，不再有分发模式选择（下发方式由组决定，
 *    见 issue #163：改地区顺手把节点切成 group、零绑定渲染 0 客户端致整节点用户全断）；
 *  - 保存时直接把选中的 region_id（null = 移出地区 = 裸机全量）提交给 setNodeRegion；
 *  - 列表不再有「分发」列；
 *  - 打开弹窗不被「当前展开的地区」兜底污染归属（线上 bug：未归属节点被误划进展开的地区）。
 */
describe('Regions.vue — 组级下发（节点不再选模式）', () => {
  it('弹窗里没有分发模式选择器', async () => {
    const wrapper = await mountPage()
    wrapper.vm.openAssign(NODES.find((n) => n.id === 14))
    await flushPromises()
    expect(wrapper.find('[data-test="dispatch-select"]').exists()).toBe(false)
    expect(wrapper.vm.assignMode).toBeUndefined()
  })

  it('保存时只提交归属与容量，不再提交分发模式', async () => {
    adminApi.setNodeRegion = vi.fn(() => Promise.resolve({}))
    adminApi.setNodeCapacity = vi.fn(() => Promise.resolve({}))
    const wrapper = await mountPage()

    wrapper.vm.openAssign(NODES.find((n) => n.id === 14))
    await flushPromises()
    wrapper.vm.assignRegionId = 2
    await wrapper.vm.saveAssign()
    await flushPromises()

    expect(adminApi.setNodeRegion).toHaveBeenCalledWith(14, 2)
    expect(adminApi.setNodeDispatchMode).toBeUndefined()
  })

  it('归属留空 = 移出地区（裸机全量下发），提交 null', async () => {
    adminApi.setNodeRegion = vi.fn(() => Promise.resolve({}))
    adminApi.setNodeCapacity = vi.fn(() => Promise.resolve({}))
    const wrapper = await mountPage()

    // hk-1 本来在地区 1，清空归属即移出 → 裸机全量
    wrapper.vm.openAssign(NODES.find((n) => n.id === 11))
    await flushPromises()
    expect(wrapper.vm.assignRegionId).toBe(1)
    wrapper.vm.assignRegionId = null
    await wrapper.vm.saveAssign()
    await flushPromises()

    expect(adminApi.setNodeRegion).toHaveBeenCalledWith(11, null)
  })

  it('列表不再有「分发」列', async () => {
    const wrapper = await mountPage()
    await regionRow(wrapper, '香港').trigger('click')
    await flushPromises()
    const headers = wrapper.findAll('table.rg-table--inner thead th').map((th) => th.text())
    expect(headers).not.toContain('分发')
  })

  it('展开某地区后点「未归属节点」的设置按钮，不被兜底成那个地区（bug 回归）', async () => {
    const wrapper = await mountPage()
    await regionRow(wrapper, '香港').trigger('click')
    await flushPromises()
    expect(wrapper.vm.expandedId).toBe(1)

    // 走真实按钮：未归属块 free-1 行的「设置归属 / 容量」
    const freeRow = wrapper.findAll('tbody tr').find((tr) => tr.text().includes('free-1'))
    await freeRow.findAll('button').find((b) => b.text() === '设置归属 / 容量').trigger('click')
    await flushPromises()

    // 旧实现 n.region_id ?? expandedId → 会把 1 填进来，一保存就把机器划进香港
    expect(wrapper.vm.assignRegionId).toBe(null)
  })
})

/**
 * 严格模式（regions.strict）：地区行开关，切换时调 setRegionStrict(id, bool)。
 */
describe('Regions.vue — 地区严格模式', () => {
  it('地区行有严格开关，打开时调 setRegionStrict(id, true) 并刷新', async () => {
    adminApi.setRegionStrict = vi.fn(() => Promise.resolve({}))
    const wrapper = await mountPage()

    const sw = wrapper.find('[data-test="strict-1"]')
    expect(sw.exists()).toBe(true)
    expect(sw.element.checked).toBe(false)

    await sw.setValue(true)
    await flushPromises()

    expect(adminApi.setRegionStrict).toHaveBeenCalledWith(1, true)
    expect(adminApi.listRegions).toHaveBeenCalledTimes(2)
  })

  it('严格开关关闭时提交 false', async () => {
    adminApi.setRegionStrict = vi.fn(() => Promise.resolve({}))
    const regions = REGIONS.map((r) => ({ ...r, strict: r.id === 1 ? 1 : 0 }))
    adminApi.listRegions = vi.fn(() => Promise.resolve(regions))
    const wrapper = await mountPage()

    const sw = wrapper.find('[data-test="strict-1"]')
    expect(sw.element.checked).toBe(true)
    await sw.setValue(false)
    await flushPromises()
    expect(adminApi.setRegionStrict).toHaveBeenCalledWith(1, false)
  })

  it('没有地区开严格时不显示说明；开了才显示', async () => {
    const wrapper = await mountPage()
    expect(wrapper.find('[data-test="strict-hint"]').exists()).toBe(false)

    adminApi.setRegionStrict = vi.fn(() => Promise.resolve({}))
    // 后端刷新后返回 strict=1
    adminApi.listRegions = vi.fn(() => Promise.resolve(REGIONS.map((r) => ({ ...r, strict: r.id === 1 ? 1 : 0 }))))
    await wrapper.find('[data-test="strict-1"]').setValue(true)
    await flushPromises()

    const hint = wrapper.find('[data-test="strict-hint"]')
    expect(hint.exists()).toBe(true)
    expect(hint.text()).toContain('只输出该组的机器')
  })
})

describe('Regions.vue — 删除地区', () => {
  it('后端拒绝删除时把后端 msg 原样弹给管理员', async () => {
    adminApi.deleteRegion = vi.fn(() => Promise.reject({ message: '该地区还有 2 台节点，请先移出' }))
    const wrapper = await mountPage()

    const deleteBtn = regionRow(wrapper, '香港').find('button[title="删除地区"]')
    expect(deleteBtn.exists()).toBe(true)
    await deleteBtn.trigger('click')
    await flushPromises()

    expect(adminApi.deleteRegion).toHaveBeenCalledWith(1)
    expect(toast.error).toHaveBeenCalledWith('该地区还有 2 台节点，请先移出')
    // 失败后不刷新列表（地区仍在页面上）
    expect(regionRow(wrapper, '香港')).toBeTruthy()
  })

  it('删除成功后才重新拉列表', async () => {
    const wrapper = await mountPage()
    expect(adminApi.listRegions).toHaveBeenCalledTimes(1)

    const deleteBtn = regionRow(wrapper, '香港').find('button[title="删除地区"]')
    await deleteBtn.trigger('click')
    await flushPromises()

    expect(adminApi.deleteRegion).toHaveBeenCalledWith(1)
    expect(toast.success).toHaveBeenCalledWith('已删除')
    expect(adminApi.listRegions).toHaveBeenCalledTimes(2)
  })
})

/**
 * 地区功能-22：容量告警条 + 容量推荐列。
 *
 * 告警条的口径来自 GET /regions/alerts 的 counts：critical>0 出红条、warn>0 出黄条。
 * 这两条判断互相独立 —— critical=0 时哪怕 warn 很大也绝不能出红条（变异测试就打这里）。
 * 推荐列来自逐节点接口 GET /nodes/:id/capacity-recommend，接口没就绪时整列显示「—」。
 */
describe('Regions.vue — 容量告警条', () => {
  it('counts.critical > 0 渲染红色告警条，条上是 critical 的数量', async () => {
    adminApi.regionsAlerts = vi.fn(() => Promise.resolve({ alerts: [], counts: { warn: 0, critical: 2 } }))
    const wrapper = await mountPage()

    const red = wrapper.find('[data-test="alert-critical"]')
    expect(red.exists()).toBe(true)
    expect(red.classes()).toContain('rg-alert--critical')
    expect(red.text()).toContain('2 个节点/地区容量超过 95%')
    // critical 为唯一等级时不重复出黄条
    expect(wrapper.find('[data-test="alert-warn"]').exists()).toBe(false)
  })

  it('只有 warn 时只出黄条，绝不出红条（critical>0 与 warn>0 不能混用）', async () => {
    adminApi.regionsAlerts = vi.fn(() => Promise.resolve({ alerts: [], counts: { warn: 3, critical: 0 } }))
    const wrapper = await mountPage()

    expect(wrapper.find('[data-test="alert-critical"]').exists()).toBe(false)
    const yellow = wrapper.find('[data-test="alert-warn"]')
    expect(yellow.exists()).toBe(true)
    expect(yellow.classes()).toContain('rg-alert--warn')
    expect(yellow.text()).toContain('3 个节点/地区容量超过 85%')
  })

  it('告警接口没就绪（404）时两条都不渲染，也不弹错误', async () => {
    adminApi.regionsAlerts = vi.fn(() => Promise.reject({ message: '404 page not found' }))
    const wrapper = await mountPage()

    expect(wrapper.find('[data-test="alert-critical"]').exists()).toBe(false)
    expect(wrapper.find('[data-test="alert-warn"]').exists()).toBe(false)
    expect(toast.error).not.toHaveBeenCalled()
    // 页面主体照常
    expect(regionRow(wrapper, '香港')).toBeTruthy()
  })
})

/**
 * 老用户批量入组：预览 → 确认 → 循环到 remaining=0。
 *
 * 守的是三件事：
 *  1. 打开弹窗先发一次 dry=true 预览，绝不直接写库；
 *  2. 确认后按批继续调用（dry=false），直到 remaining=0 停下；
 *  3. 预览为 0 时按钮不可点（不让人点出一个「补了 0 个人」的误操作）。
 */
describe('Regions.vue — 老用户批量入组', () => {
  // 弹窗走 Teleport 到 body：按钮与文案都要在 document.body 里找。
  const footerButton = (text) =>
    [...document.body.querySelectorAll('.ch-modal-footer button')].find((b) => b.textContent.includes(text))

  it('打开弹窗先预览（dry=true），显示候选人数', async () => {
    adminApi.backfillRegions = vi.fn(() =>
      Promise.resolve({ dry: true, candidates: 12, assigned: 18, users_done: 12, remaining: 12, by_node: [], skipped: [] }),
    )
    const wrapper = await mountPage()

    const openBtn = wrapper.findAll('button').find((b) => b.text().includes('老用户批量入组'))
    expect(openBtn).toBeTruthy()
    await openBtn.trigger('click')
    await flushPromises()

    expect(adminApi.backfillRegions).toHaveBeenCalledWith({ dry: true, limit: 500 })
    expect(document.body.querySelector('[data-test="backfill-dialog"]')).toBeTruthy()
    expect(document.body.textContent).toContain('12')
  })

  it('确认后按批真写，remaining=0 时停下并刷新列表', async () => {
    // 第一批 remaining=5，第二批 remaining=0
    const queue = [
      { dry: true, candidates: 7, assigned: 9, users_done: 7, remaining: 7, by_node: [], skipped: [] },
      { dry: false, candidates: 7, assigned: 4, users_done: 3, users_skipped: 0, remaining: 5, by_node: [{ node_id: 11, count: 4 }], skipped: [] },
      { dry: false, candidates: 5, assigned: 5, users_done: 4, users_skipped: 1, remaining: 0, by_node: [{ node_id: 12, count: 4 }, { node_id: 13, count: 1 }], skipped: [] },
    ]
    adminApi.backfillRegions = vi.fn(() => Promise.resolve(queue.shift()))
    const wrapper = await mountPage()

    await wrapper.findAll('button').find((b) => b.text().includes('老用户批量入组')).trigger('click')
    await flushPromises()

    const runBtn = footerButton('确认入组')
    expect(runBtn).toBeTruthy()
    await runBtn.click()
    await flushPromises()

    const calls = adminApi.backfillRegions.mock.calls.map((c) => c[0].dry)
    // 1 次预览 + 2 次真写；真写结束后还会再预览一次刷新存量
    expect(calls[0]).toBe(true)
    expect(calls.filter((d) => d === false)).toHaveLength(2)
    // 汇总卡片：共补 7 人（3 + 4）
    expect(document.body.querySelector('[data-test="backfill-result"]').textContent).toContain('7')
    // 执行后会重新拉页面数据
    expect(adminApi.listRegions).toHaveBeenCalledTimes(2)
  })

  it('预览为 0 时按钮不可点（不会点出「补了 0 个人」）', async () => {
    adminApi.backfillRegions = vi.fn(() =>
      Promise.resolve({ dry: true, candidates: 0, assigned: 0, users_done: 0, remaining: 0, by_node: [], skipped: [] }),
    )
    const wrapper = await mountPage()
    await wrapper.findAll('button').find((b) => b.text().includes('老用户批量入组')).trigger('click')
    await flushPromises()

    const runBtn = footerButton('没有待入组用户')
    expect(runBtn).toBeTruthy()
    expect(runBtn.disabled).toBe(true)
  })

  it('有候选人但一批就全处理完（remaining=0）时按钮必须可点——不能因 remaining=0 误判「没人」', async () => {
    // 复现线上 bug：140 个候选、单批上限 500，一批就全补完 → remaining=0。
    // 旧逻辑按 remaining 判禁用，按钮被写成「没有待入组用户」且灰掉，管理员点了没反应。
    adminApi.backfillRegions = vi.fn(() =>
      Promise.resolve({ dry: true, candidates: 140, assigned: 280, users_done: 140, remaining: 0, by_node: [{ node_id: 33, count: 70 }], skipped: [] }),
    )
    const wrapper = await mountPage()
    await wrapper.findAll('button').find((b) => b.text().includes('老用户批量入组')).trigger('click')
    await flushPromises()

    const runBtn = footerButton('确认入组')
    expect(runBtn, '有 140 个待入组用户时按钮应是「确认入组」').toBeTruthy()
    expect(runBtn.disabled).toBe(false)
  })

  it('预览接口失败时弹后端原话，不静默', async () => {
    adminApi.backfillRegions = vi.fn(() => Promise.reject({ message: '批量入组引擎未就绪' }))
    const wrapper = await mountPage()
    await wrapper.findAll('button').find((b) => b.text().includes('老用户批量入组')).trigger('click')
    await flushPromises()

    expect(toast.error).toHaveBeenCalledWith('批量入组引擎未就绪')
  })

  it('本批一条都没写成（assigned=0）时只调一次就停，不空转重试', async () => {
    // 首次预览 remaining=3；真写全被跳过（regions 没容量），remaining 仍 3 —— 旧逻辑会
    // 一直重试到 200 轮。正确行为：写完这一批就停，交给用户去处理容量。
    const queue = [
      { dry: true, candidates: 3, assigned: 3, users_done: 3, remaining: 3, by_node: [], skipped: [] },
      { dry: false, candidates: 3, assigned: 0, users_done: 0, users_skipped: 3, remaining: 3, by_node: [], skipped: [{ region_id: 1, region_name: '香港', reason: '该地区暂无可分配节点', count: 3 }] },
      { dry: true, candidates: 3, assigned: 3, users_done: 3, remaining: 3, by_node: [], skipped: [] },
    ]
    adminApi.backfillRegions = vi.fn(() => Promise.resolve(queue.shift()))
    const wrapper = await mountPage()
    await wrapper.findAll('button').find((b) => b.text().includes('老用户批量入组')).trigger('click')
    await flushPromises()

    await footerButton('确认入组').click()
    await flushPromises()

    const writes = adminApi.backfillRegions.mock.calls.filter((c) => c[0].dry === false)
    expect(writes).toHaveLength(1)
    expect(document.body.querySelector('[data-test="backfill-result"]').textContent).toContain('3')
  })
})

describe('Regions.vue — 建议容量 / 采用', () => {
  // 展开后的节点行：外层 tbody 里还有一条 colspan 容器行（它包含整张内表，text 也含节点名），
  // 所以按「第一格文字 === 节点名」在内表里精确找，避免匹配到容器行。
  const nodeRowOf = (wrapper, name) =>
    wrapper.findAll('table.rg-table--inner tbody tr').find((tr) => tr.findAll('td')[0]?.text() === name)

  it('节点表多出「建议容量」「采用」两列', async () => {
    const wrapper = await mountPage()
    const heads = wrapper.findAll('thead th').map((th) => th.text())
    expect(heads).toContain('建议容量')
    expect(heads).toContain('采用')
  })

  it('展开地区后按节点渲染建议容量 + 置信度图标，hover 带 Reason', async () => {
    const wrapper = await mountPage()
    await regionRow(wrapper, '香港').trigger('click')
    await flushPromises()

    expect(adminApi.capacityRecommend).toHaveBeenCalledWith(11)
    const rec = nodeRowOf(wrapper, 'hk-1').find('td.rg-rec')
    expect(rec.text()).toContain('342000')
    expect(rec.text()).toContain('✅') // high
    expect(rec.attributes('title')).toContain('占用百分比')

    const rec2 = nodeRowOf(wrapper, 'hk-2').find('td.rg-rec')
    expect(rec2.text()).toContain('8000')
    expect(rec2.text()).toContain('💡') // low
  })

  it('接口拿不到推荐的节点显示「—」，不出现「采用」按钮', async () => {
    adminApi.capacityRecommend = vi.fn(() => Promise.reject({ message: '404' }))
    const wrapper = await mountPage()
    await regionRow(wrapper, '香港').trigger('click')
    await flushPromises()

    const hk1 = nodeRowOf(wrapper, 'hk-1')
    expect(hk1.find('td.rg-rec').text()).toBe('—')
    expect(hk1.findAll('button').some((b) => b.text() === '采用')).toBe(false)
  })

  it('点「采用」把建议值写进 PUT /nodes/:id/capacity，并刷新列表', async () => {
    adminApi.setNodeCapacity = vi.fn(() => Promise.resolve({}))
    const wrapper = await mountPage()
    await regionRow(wrapper, '香港').trigger('click')
    await flushPromises()
    expect(adminApi.listRegions).toHaveBeenCalledTimes(1)

    const hk1 = nodeRowOf(wrapper, 'hk-1')
    const adoptBtn = hk1.findAll('button').find((b) => b.text() === '采用')
    expect(adoptBtn).toBeTruthy()
    await adoptBtn.trigger('click')
    await flushPromises()

    expect(adminApi.setNodeCapacity).toHaveBeenCalledWith(11, 342000)
    expect(toast.success).toHaveBeenCalled()
    // 采用后重新拉一遍页面数据
    expect(adminApi.listRegions).toHaveBeenCalledTimes(2)
  })
})

describe('Regions.vue — 入站归属（#入站级分组）', () => {
  it('展开地区后，节点下面列出各入站的归属；无归属显示「跟随节点」', async () => {
    const wrapper = await mountPage()
    await regionRow(wrapper, '香港').trigger('click')
    await flushPromises()

    const row = wrapper.findAll('tr.rg-inbounds-row')
    expect(row.length).toBeGreaterThan(0)
    const text = row[0].text()
    expect(text).toContain('入站归属')
    expect(text).toContain('vless-443')
    expect(text).toContain('香港')
    // 入站 region_id 为 null → 跟随节点地区
    expect(text).toContain('hy2-8443')
    expect(text).toContain('跟随节点')
  })
})

describe('Regions.vue — 端口归属（只有端口、没有机器的严格组）', () => {
  it('地区行显示端口数，展开后列出「直接归到本组的端口」（机器不在本组也算）', async () => {
    // 线上场景：家宽严格组 0 台机器，只有 1 个端口归过来（机器本身在别的组）
    adminApi.listRegions = vi.fn(() =>
      Promise.resolve([
        { id: 11, name: '家宽', sort: 0, node_count: 0, user_count: 0, capacity_total: 0, capacity_used: 0, strict: 1 },
      ]),
    )
    adminApi.listNodes = vi.fn(() => Promise.resolve([]))
    adminApi.listRegionNodes = vi.fn(() => Promise.resolve({ region_id: 11, region_name: '家宽', nodes: [] }))
    adminApi.listRegionPorts = vi.fn(() =>
      Promise.resolve({
        region_id: 11,
        region_name: '家宽',
        inbounds: [
          { id: 781, node_id: 991302, node_name: 'home-zz', tag: '家宽-直连', protocol: 'vless', port: 443, enabled: true },
        ],
      }),
    )

    const wrapper = await mountPage()
    const row = regionRow(wrapper, '家宽')
    expect(row).toBeTruthy()
    expect(adminApi.listRegionPorts).toHaveBeenCalledWith(11)

    // 端口列显示 1，但节点数仍是 0（端口不计入「节点数」）
    const cells = row.findAll('td').map((td) => td.text())
    expect(cells[2]).toBe('0') // 节点数
    expect(cells[3]).toBe('1') // 端口

    await row.trigger('click')
    await flushPromises()

    const portRows = wrapper.findAll('[data-test="region-port-row"]')
    expect(portRows.length, '只有端口没有机器时，展开区也要按行列出该端口').toBe(1)
    const ptText = portRows[0].text()
    expect(ptText).toContain('home-zz') // 机器
    expect(ptText).toContain(':443') // 端口
    expect(ptText).toContain('vless') // 协议
    expect(ptText).toContain('启用') // 状态
    expect(ptText).toContain('家宽-直连') // 备注（tag）
  })
})

describe('Regions.vue — 端口展示口径（机器 vs 单独端口）', () => {
  it('机器已在组里：端口跟着机器行展示，不再单独列「本组端口」', async () => {
    adminApi.listRegions = vi.fn(() =>
      Promise.resolve([
        { id: 11, name: '家宽', sort: 0, node_count: 1, user_count: 0, capacity_total: 0, capacity_used: 0, strict: 1 },
      ]),
    )
    adminApi.listNodes = vi.fn(() =>
      Promise.resolve([
        { id: 55, name: 'home-1', host: 'h1', driver_type: 'xray', status: 'online', capacity: null, bound_users: 0, region_id: 11 },
      ]),
    )
    adminApi.listRegionNodes = vi.fn(() =>
      Promise.resolve({
        region_id: 11,
        region_name: '家宽',
        nodes: [
          {
            id: 55, name: 'home-1', host: 'h1', driver_type: 'xray', status: 'online', capacity: null, bound_users: 0, region_id: 11,
            inbounds: [{ id: 801, tag: 'home-443', protocol: 'vless', port: 443, enabled: true, region_id: 11, region_name: '家宽' }],
          },
        ],
      }),
    )
    // 该端口的宿主机器就在本组 → 不应出现在「本组端口」里
    adminApi.listRegionPorts = vi.fn(() =>
      Promise.resolve({
        region_id: 11,
        region_name: '家宽',
        inbounds: [{ id: 801, node_id: 55, node_name: 'home-1', tag: 'home-443', protocol: 'vless', port: 443, enabled: true }],
      }),
    )

    const wrapper = await mountPage()
    const row = regionRow(wrapper, '家宽')
    expect(row.findAll('td')[3].text()).toBe('—') // 端口列：无单独端口

    await row.trigger('click')
    await flushPromises()
    expect(wrapper.findAll('[data-test="region-port-row"]').length).toBe(0)
    const inbRow = wrapper.findAll('tr.rg-inbounds-row')
    expect(inbRow.length).toBeGreaterThan(0)
    expect(inbRow[0].text()).toContain('home-443')
  })

  it('均衡组不展示严格组端口；该端口只在严格组的「本组端口」里列一行', async () => {
    adminApi.listRegions = vi.fn(() =>
      Promise.resolve([
        { id: 6, name: '美国精品', sort: 0, node_count: 1, user_count: 0, capacity_total: 0, capacity_used: 0, strict: 0 },
        { id: 11, name: '家宽', sort: 1, node_count: 0, user_count: 0, capacity_total: 0, capacity_used: 0, strict: 1 },
      ]),
    )
    adminApi.listNodes = vi.fn(() =>
      Promise.resolve([
        { id: 55, name: 'us-1', host: 'u1', driver_type: 'xray', status: 'online', capacity: null, bound_users: 0, region_id: 6 },
      ]),
    )
    adminApi.listRegionNodes = vi.fn((id) =>
      Promise.resolve({
        region_id: id,
        region_name: id === 6 ? '美国精品' : '家宽',
        nodes: id === 6
          ? [{
              id: 55, name: 'us-1', host: 'u1', driver_type: 'xray', status: 'online', capacity: null, bound_users: 0, region_id: 6,
              // 这台机器在均衡组，但有个端口单独归到严格组「家宽」
              inbounds: [{ id: 801, tag: 'us-443', protocol: 'vless', port: 443, enabled: true, region_id: 11, region_name: '家宽' }],
            }]
          : [],
      }),
    )
    adminApi.listRegionPorts = vi.fn((id) =>
      Promise.resolve(
        id === 11
          ? { region_id: 11, region_name: '家宽', inbounds: [{ id: 801, node_id: 55, node_name: 'us-1', tag: 'us-443', protocol: 'vless', port: 443, enabled: true }] }
          : { region_id: id, region_name: '美国精品', inbounds: [] },
      ),
    )

    const wrapper = await mountPage()
    // 均衡组：端口列 —
    expect(regionRow(wrapper, '美国精品').findAll('td')[3].text()).toBe('—')
    // 展开均衡组：机器行不列出归到「家宽」的端口
    await regionRow(wrapper, '美国精品').trigger('click')
    await flushPromises()
    expect(wrapper.findAll('tr.rg-inbounds-row').length).toBe(0)
    // 严格组「家宽」：端口宿主机器不在本组 → 单独列 1 行
    expect(regionRow(wrapper, '家宽').findAll('td')[3].text()).toBe('1')
  })
})
