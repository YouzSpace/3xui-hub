import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 套餐页 × 组级下发（隔离组 / plan_grants）。
 *
 * 组级下发模型下，套餐**只维护「隔离组（严格组）」勾选**：
 *  - 严格勾选是附加项：勾选内容永远下发；公共线路由「本地节点」开关独立决定
 *    （勾本地 + 勾组 = 合并下发；不勾本地 = 只卖勾选的组，2026-12-14 口径）；
 *  - 勾整组 = 整组全给，也可展开勾单台；
 *  - 老的「可用地区」(region_ids) 已从本页移除，保存时不再提交（后端保持原值）。
 *
 * 守三件事：
 *  1. 列表列口径：没勾 = 「无（仅默认组）」；勾了就显示组名，超过 3 个补「+N」；单台另算「+N 台」。
 *  2. 弹窗只列 strict=1 的地区；默认组不出现在这里。
 *  3. 保存口径：都不勾传 null（不是空对象）；勾整组/单台分别落 regions / nodes。
 */

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))

vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ useToast: () => toast }))
// 列表分页走 usePagedList（页码来自路由 query），这里不需要真路由
vi.mock('vue-router', () => ({
  useRoute: () => ({ query: {} }),
  useRouter: () => ({ push: vi.fn(), replace: vi.fn() }),
}))

import Plans from '@/views/admin/Plans.vue'

const GB = 1024 * 1024 * 1024

// regions：1/2/3/4 是默认组，11/12 是严格组（隔离组）。
const REGIONS = [
  { id: 1, name: '香港', strict: 0 },
  { id: 2, name: '日本', strict: 0 },
  { id: 3, name: '美国', strict: 0 },
  { id: 4, name: '新加坡', strict: 0 },
  { id: 11, name: '美国精品', strict: 1 },
  { id: 12, name: '日本精品', strict: 1 },
]

const plan = (over) => ({
  price: 19.9,
  reset_price: 5,
  type: 'period',
  months: 1,
  monthly_traffic: 100 * GB,
  period_traffic: 100 * GB,
  total_traffic: null,
  is_active: true,
  include_local: true,
  third_party_sub_ids: [],
  ...over,
})

const PLANS = [
  // 最常见：只拿裸机 + 默认组（plan_grants 为空）
  plan({ id: 7, name: '月度100G', plan_grants: null }),
  plan({ id: 8, name: '两个隔离组', plan_grants: { regions: [11, 12], nodes: [] } }),
  plan({ id: 9, name: '带单台', plan_grants: { regions: [11], nodes: [37, 45] } }),
]

const paged = (items) =>
  Object.assign([...items], {
    pagination: { current_page: 1, last_page: 1, total: items.length, per_page: 50 },
  })

beforeEach(() => {
  vi.clearAllMocks()
  adminApi.listPlans = vi.fn(() => Promise.resolve(paged(PLANS)))
  adminApi.listThirdParty = vi.fn(() => Promise.resolve({ items: [] }))
  // 后端口径：{ regions: [...] }
  adminApi.listRegions = vi.fn(() => Promise.resolve({ regions: REGIONS }))
  adminApi.listRegionNodes = vi.fn(() => Promise.resolve({ nodes: [] }))
  adminApi.listRegionPorts = vi.fn(() => Promise.resolve({ inbounds: [] }))
  adminApi.createPlan = vi.fn(() => Promise.resolve({ id: 100 }))
  adminApi.updatePlan = vi.fn(() => Promise.resolve({}))
  adminApi.deletePlan = vi.fn(() => Promise.resolve({}))
  vi.stubGlobal('confirm', vi.fn(() => true))
})

const mounted = []
afterEach(() => {
  mounted.forEach((w) => w.unmount())
  mounted.length = 0
  document.body.innerHTML = ''
  vi.unstubAllGlobals()
})

const mountPage = async () => {
  const wrapper = mount(Plans, {
    attachTo: document.body,
    global: { stubs: { RouterLink: { template: '<a><slot /></a>' } } },
  })
  mounted.push(wrapper)
  await flushPromises()
  return wrapper
}

/** 表格里按套餐名找那一行 */
const rowOf = (wrapper, name) => wrapper.findAll('tbody tr').find((tr) => tr.text().includes(name))
/** 「隔离组」是第 4 列（名称 / 价格 / 类型 / 隔离组） */
const grantsCell = (wrapper, name) => rowOf(wrapper, name).findAll('td')[3]

const openCreate = async (wrapper) => {
  const btn = wrapper.findAll('.pl-head button').find((b) => b.text().includes('新建套餐'))
  await btn.trigger('click')
  await flushPromises()
}

const clickFooterButton = async (label) => {
  const btn = [...document.querySelectorAll('.ch-modal-footer button')].find((b) =>
    b.textContent.trim().includes(label),
  )
  expect(btn, `弹窗底部没找到「${label}」按钮`).toBeTruthy()
  btn.click()
  await flushPromises()
}

describe('Plans.vue — 隔离组列', () => {
  it('没勾就显示「无（仅默认组）」，勾了显示组名', async () => {
    const wrapper = await mountPage()
    expect(grantsCell(wrapper, '月度100G').text()).toBe('无（仅默认组）')
    expect(grantsCell(wrapper, '两个隔离组').text()).toBe('美国精品、日本精品')
  })

  it('勾了组又勾了单台 → 组名后补「+N 台」', async () => {
    const wrapper = await mountPage()
    expect(grantsCell(wrapper, '带单台').text()).toBe('美国精品 +2 台')
  })

  it('地区接口挂了不影响套餐列表：不崩，有勾选的只报个数', async () => {
    adminApi.listRegions = vi.fn(() => Promise.reject(new Error('boom')))
    const wrapper = await mountPage()
    // 组名查不到 → 报个数，绝不谎报「无（仅默认组）」
    expect(grantsCell(wrapper, '两个隔离组').text()).toContain('已选 2 个组')
    expect(grantsCell(wrapper, '月度100G').text()).toBe('无（仅默认组）')
    expect(toast.error).not.toHaveBeenCalled()
  })
})

describe('Plans.vue — 删除套餐', () => {
  it('确认后调用 deletePlan 并重新加载列表', async () => {
    const wrapper = await mountPage()
    const row = rowOf(wrapper, '月度100G')
    const btn = row.findAll('button').find((b) => b.attributes('title') === '删除')
    expect(btn, '套餐行应有删除按钮').toBeTruthy()

    await btn.trigger('click')
    await flushPromises()

    expect(adminApi.deletePlan).toHaveBeenCalledWith(7)
    expect(adminApi.listPlans.mock.calls.length).toBeGreaterThanOrEqual(2)
    expect(toast.success).toHaveBeenCalled()
  })
})

describe('Plans.vue — 弹窗里的隔离组勾选', () => {
  const STRICT_NODES = {
    11: [
      { id: 37, name: 'US2' },
      { id: 45, name: 'US01' },
    ],
  }

  beforeEach(() => {
    adminApi.listRegionNodes = vi.fn((id) => Promise.resolve({ nodes: STRICT_NODES[id] ?? [] }))
  })

  const regionBox = (id) => document.querySelector(`[data-test="grant-region-${id}"]`)
  const nodeBox = (id) => document.querySelector(`[data-test="grant-node-${id}"]`)
  const expandBtn = (id) => document.querySelector(`[data-test="grant-expand-${id}"]`)

  it('只列严格组，默认组不出现', async () => {
    const wrapper = await mountPage()
    await openCreate(wrapper)

    expect(regionBox(11)).toBeTruthy()
    expect(regionBox(12)).toBeTruthy()
    expect(regionBox(1)).toBeFalsy() // 香港是默认组，不参与套餐勾选
  })

  it('弹窗里不再有「可用地区」勾选（已收进组级模型）', async () => {
    const wrapper = await mountPage()
    await openCreate(wrapper)
    expect(document.body.textContent).not.toContain('可用地区')
    expect(document.body.textContent).not.toContain('不勾选 = 所有地区都能用')
  })

  it('勾整组 → plan_grants.regions 带该组，nodes 为空', async () => {
    const wrapper = await mountPage()
    await openCreate(wrapper)

    regionBox(11).click()
    await flushPromises()
    await clickFooterButton('保存')

    const payload = adminApi.createPlan.mock.calls[0][0]
    expect(payload.plan_grants).toEqual({ regions: [11], nodes: [], inbounds: [] })
  })

  it('不勾整组、只展开勾单台 → plan_grants.nodes 带该机器（regions 为空）', async () => {
    const wrapper = await mountPage()
    await openCreate(wrapper)

    // 「只给组里某几台」不该被迫先勾整组（那样等于全给）
    expandBtn(11).click()
    await flushPromises()
    nodeBox(45).click()
    await flushPromises()
    await clickFooterButton('保存')

    const payload = adminApi.createPlan.mock.calls[0][0]
    expect(payload.plan_grants).toEqual({ regions: [], nodes: [45], inbounds: [] })
  })

  it('组里「只有端口、机器不在本组」时也能勾到（入站页改归属分组的那种）', async () => {
    // 「家宽」组 0 台机器，只有一个端口归过来（机器本身属于别的组）——这正是线上遇到的场景
    adminApi.listRegionPorts = vi.fn(() =>
      Promise.resolve({
        inbounds: [
          { id: 78, node_id: 991302, node_name: 'ZZTEST-德国-02', tag: 'test', protocol: 'vless', port: 443, enabled: true },
        ],
      }),
    )
    const wrapper = await mountPage()
    await openCreate(wrapper)

    expandBtn(11).click()
    await flushPromises()
    const portBox = document.querySelector('[data-test="grant-port-78"]')
    expect(portBox, '展开后应列出该组里的端口（即使机器不在本组）').toBeTruthy()
    portBox.click()
    await flushPromises()
    await clickFooterButton('保存')

    const payload = adminApi.createPlan.mock.calls[0][0]
    expect(payload.plan_grants).toEqual({ regions: [], nodes: [], inbounds: [78] })
  })

  it('勾整组后：单台勾选变禁用，并提示「整组全给」', async () => {
    const wrapper = await mountPage()
    await openCreate(wrapper)

    regionBox(11).click()
    await flushPromises()
    // 勾整组会自动展开
    expect(nodeBox(37)).toBeTruthy()
    expect(nodeBox(37).disabled).toBe(true)
    expect(document.body.querySelector('[data-test="grant-allhint"]')).toBeTruthy()
  })

  it('勾整组会清掉该组已选的单台（避免取消整组后莫名残留）', async () => {
    const wrapper = await mountPage()
    await openCreate(wrapper)

    // 先只勾单台
    expandBtn(11).click()
    await flushPromises()
    nodeBox(45).click()
    await flushPromises()
    // 再勾整组
    regionBox(11).click()
    await flushPromises()
    await clickFooterButton('保存')

    const payload = adminApi.createPlan.mock.calls[0][0]
    expect(payload.plan_grants).toEqual({ regions: [11], nodes: [], inbounds: [] })
  })


  it('不勾本地/第三方但勾了隔离组 → 不再提示「订阅将为空」', async () => {
    const wrapper = await mountPage()
    await openCreate(wrapper)
    // 关掉「本地节点」（默认勾着）
    const localBox = [...document.body.querySelectorAll('input[type=checkbox]')].find(
      (el) => el.closest('label')?.textContent.includes('本地节点'),
    )
    if (localBox && localBox.checked) {
      localBox.click()
      await flushPromises()
    }
    // 只勾一个隔离组里的单台
    document.querySelector('[data-test="grant-expand-11"]').click()
    await flushPromises()
    document.querySelector('[data-test="grant-node-45"]').click()
    await flushPromises()

    expect(document.body.textContent).not.toContain('用户订阅将为空')
    expect(document.body.textContent).toContain('只下发下面勾选的隔离组内容')
    await clickFooterButton('保存')

    const payload = adminApi.createPlan.mock.calls[0][0]
    expect(payload.include_local).toBe(false)
    expect(payload.plan_grants).toEqual({ regions: [], nodes: [45], inbounds: [] })
  })

  it('本地/第三方/隔离组全都不勾 → 仍提示订阅将为空', async () => {
    const wrapper = await mountPage()
    await openCreate(wrapper)
    const localBox = [...document.body.querySelectorAll('input[type=checkbox]')].find(
      (el) => el.closest('label')?.textContent.includes('本地节点'),
    )
    if (localBox && localBox.checked) {
      localBox.click()
      await flushPromises()
    }
    expect(document.body.textContent).toContain('用户订阅将为空')
  })

  it('一个都不勾 → plan_grants:null（不是空对象）', async () => {
    const wrapper = await mountPage()
    await openCreate(wrapper)
    await clickFooterButton('保存')

    const payload = adminApi.createPlan.mock.calls[0][0]
    expect(payload.plan_grants).toBeNull()
  })

  it('保存时不再提交 region_ids（旧的「可用地区」已废弃，不动原值）', async () => {
    const wrapper = await mountPage()
    await openCreate(wrapper)
    await clickFooterButton('保存')

    const payload = adminApi.createPlan.mock.calls[0][0]
    expect(payload).not.toHaveProperty('region_ids')
  })

  it('自助重置开关：默认关闭，勾上后保存提交 reset_enabled=true；编辑时回填', async () => {
    const wrapper = await mountPage()
    await openCreate(wrapper)

    const box = document.querySelector('[data-test="plan-reset-enabled"]')
    expect(box, '弹窗里应有「允许用户自助重置流量」开关').toBeTruthy()
    expect(box.checked).toBe(false)

    box.click()
    await flushPromises()
    await clickFooterButton('保存')

    expect(adminApi.createPlan.mock.calls.at(-1)[0].reset_enabled).toBe(true)

    // 新建不勾 → 显式提交 false（后端「不传 = 保持原值」，全量表单必须带值）。
    // 必须换一个全新的页面实例：上一个实例的开关状态留在 form 里，且 openCreate 在
    // 关闭中的弹窗上不生效（按钮还在过渡态）。
    adminApi.createPlan.mockClear()
    // 先卸载上一个实例：弹窗挂在 document.body，两个实例的「保存」按钮会共存
    wrapper.unmount()
    mounted.splice(mounted.indexOf(wrapper), 1)
    const blank = await mountPage()
    await openCreate(blank)
    await clickFooterButton('保存')
    expect(adminApi.createPlan.mock.calls.at(-1)[0].reset_enabled).toBe(false)

    // 编辑一个已开启的套餐 → 开关回填为勾上
    blank.unmount()
    mounted.splice(mounted.indexOf(blank), 1)
    adminApi.listPlans.mockResolvedValue(paged([plan({ id: 11, name: '可重置', reset_enabled: true })]))
    const fresh = await mountPage()
    const row = rowOf(fresh, '可重置')
    await row.findAll('button')[0].trigger('click')
    await flushPromises()
    expect(document.querySelector('[data-test="plan-reset-enabled"]').checked).toBe(true)
    fresh.unmount()
    mounted.splice(mounted.indexOf(fresh), 1)
  })

  it('编辑已有套餐时回填 plan_grants', async () => {
    const wrapper = await mountPage()
    await rowOf(wrapper, '带单台').findAll('button')[0].trigger('click')
    await flushPromises()

    expect(regionBox(11).checked).toBe(true)
    // 单台勾选在展开后的列表里（懒加载）
    await flushPromises()
    expect(nodeBox(37).checked).toBe(true)
    expect(nodeBox(45).checked).toBe(true)
  })
})
