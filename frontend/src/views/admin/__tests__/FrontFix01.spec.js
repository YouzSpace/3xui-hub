import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 前端 8 处「显示错数据」回归（front-fix-01）。
 *
 * 每一处都用延迟响应 / 定时器复现竞态或状态残留，钉住：
 *   - 请求序号：过期响应不覆盖新结果
 *   - 定时器 / 防抖：卸载清理、防抖执行后置空
 *   - 只读 page computed 不赋值
 *   - auditLogs 透传 signal，旧响应不覆盖新结果
 *   - 用户列表静默轮询带 node_id，且 nodeFilter 变化时旧响应丢弃
 */

const { adminApi, toast, routerMock } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn(), warning: vi.fn() },
  routerMock: { query: {}, push: vi.fn(), replace: vi.fn() },
}))

vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ useToast: () => toast }))
vi.mock('vue-router', () => ({
  useRoute: () => routerMock,
  useRouter: () => ({ push: routerMock.push, replace: routerMock.replace }),
  RouterLink: { name: 'RouterLink', template: '<a><slot /></a>' },
}))

// 两个页面共用的节点选择器桩：挂载后按 route.query.node 选中节点，切节点通过 emit 驱动
vi.mock('@/components/admin/XrayNodePicker.vue', () => ({
  default: {
    name: 'XrayNodePicker',
    props: ['modelValue'],
    emits: ['update:modelValue'],
    mounted() {
      this.$emit('update:modelValue', Number(routerMock.query.node || 1))
    },
    template: '<div class="picker-stub"></div>',
  },
}))

import Users from '@/views/admin/Users.vue'
import Orders from '@/views/admin/Orders.vue'
import Inbounds from '@/views/admin/Inbounds.vue'
import XrayRouting from '@/views/admin/XrayRouting.vue'
import XrayWarp from '@/views/admin/XrayWarp.vue'
import Dashboard from '@/views/admin/Dashboard.vue'
import TrafficPanel from '@/components/admin/TrafficPanel.vue'
import AuditLogs from '@/views/admin/AuditLogs.vue'
import { installCanvasEnv } from '@/components/admin/__tests__/canvas-env'

const deferred = () => {
  let resolve
  let reject
  const promise = new Promise((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

const withPagination = (list, total = list.length) =>
  Object.assign(list, { pagination: { current_page: 1, last_page: 1, total, per_page: 50 } })

const mounted = []
const track = (wrapper) => {
  mounted.push(wrapper)
  return wrapper
}
afterEach(() => {
  mounted.forEach((w) => w.unmount())
  mounted.length = 0
  vi.useRealTimers()
  vi.restoreAllMocks()
})

beforeEach(() => {
  vi.clearAllMocks()
  document.body.innerHTML = ''
  routerMock.query = {}
  routerMock.push.mockReset()
  routerMock.replace.mockReset()
  adminApi.listUsers = vi.fn(() => Promise.resolve(withPagination([{ id: 1, email: 'a@example.com', enabled: true }])))
  adminApi.listPlans = vi.fn(() => Promise.resolve([]))
  adminApi.listUserNodeOptions = vi.fn(() => Promise.resolve([{ id: 1, name: 'hk-01' }, { id: 2, name: 'hk-02' }]))
  adminApi.listOrders = vi.fn(() => Promise.resolve(withPagination([{ order_no: 'A1', plan_name: 'p', amount: 1, status: 'paid', created_at: '2026-01-01T00:00:00Z' }])))
  adminApi.listNodes = vi.fn(() => Promise.resolve([
    { id: 1, name: 'HK01', status: 'online', driver_type: 'xray' },
    { id: 2, name: 'JP01', status: 'online', driver_type: 'xray' },
  ]))
  adminApi.listRegions = vi.fn(() => Promise.resolve({ regions: [] }))
  adminApi.listXrayInbounds = vi.fn(() => Promise.resolve({ inbounds: [], hop_supported: true }))
  adminApi.listXrayOutbounds = vi.fn(() => Promise.resolve({ outbounds: [] }))
  adminApi.listXrayCertificates = vi.fn(() => Promise.resolve({ certificates: [] }))
  adminApi.listAllXrayInbounds = vi.fn((params) => Promise.resolve(withPagination([], 0)))
  adminApi.listXrayRouting = vi.fn(() => Promise.resolve({ rules: [] }))
  adminApi.getXrayWarp = vi.fn(() => Promise.resolve({ registered: false }))
  adminApi.monitorSummary = vi.fn(() => Promise.resolve({ totals: {}, nodes: [] }))
  adminApi.monitorSeries = vi.fn(() => Promise.resolve([]))
  adminApi.getRevenueStats = vi.fn(() => Promise.resolve({ today: { amount: 0, orders: 0 }, total: { amount: 0, orders: 0 } }))
  adminApi.userTrafficRanking = vi.fn(() => Promise.resolve({ rows: [], total_weighted: 0 }))
  adminApi.nodeTrafficRanking = vi.fn(() => Promise.resolve({ rows: [] }))
  adminApi.userTrafficNodes = vi.fn(() => Promise.resolve({ rows: [] }))
  adminApi.auditLogs = vi.fn(() => Promise.resolve(withPagination([{ id: 1, type: 'system', action: 'a', status: 200, created_at: '2026-01-01T00:00:00Z' }])))
})

describe('Users.vue — 搜索后静默轮询恢复（searchTimer 置空）', () => {
  it('防抖搜索执行后 searchTimer 归零；静默刷新不再被永久跳过且带搜索词 + node_id', async () => {
    vi.useFakeTimers()
    const wrapper = track(mount(Users, { attachTo: document.body }))
    await flushPromises()
    // 首屏 load 之后静默轮询请求
    const callsAfterMount = adminApi.listUsers.mock.calls.length

    await wrapper.find('input').setValue('alice')
    // 防抖窗口内：不请求
    expect(adminApi.listUsers.mock.calls.length).toBe(callsAfterMount)
    vi.advanceTimersByTime(300)
    await flushPromises()
    expect(adminApi.listUsers).toHaveBeenLastCalledWith(expect.objectContaining({ search: 'alice' }), expect.anything())

    // 选节点筛选后静默刷新：请求必须带 node_id，且防抖已结束不会再被 guard 挡住
    wrapper.vm.nodeFilter = 2
    await flushPromises()
    adminApi.listUsers.mockClear()
    await vi.advanceTimersByTimeAsync(15000)
    await flushPromises()
    expect(adminApi.listUsers).toHaveBeenLastCalledWith(expect.objectContaining({ search: 'alice', node_id: 2 }))
  })

  it('静默刷新期间切了节点筛选：旧响应被丢弃，不覆盖新筛选结果', async () => {
    vi.useFakeTimers()
    const wrapper = track(mount(Users, { attachTo: document.body }))
    await flushPromises()

    const slow = deferred()
    adminApi.listUsers.mockImplementationOnce(() => slow.promise)
    // 触发一轮静默刷新（当前 nodeFilter 为空）
    await vi.advanceTimersByTimeAsync(15000)
    // 切到 node_id=2（同步改筛选，不等旧响应）
    wrapper.vm.nodeFilter = 2
    await flushPromises()
    slow.resolve(withPagination([{ id: 99, email: 'stale@example.com', enabled: true }]))
    await flushPromises()
    expect(wrapper.text()).not.toContain('stale@example.com')
  })
})

describe('Orders.vue — 切换订单类型回第 1 页（不写只读 computed）', () => {
  it('在第 2 页切类型：走 router.push 回第 1 页，不抛异常；在第 1 页则直接重拉', async () => {
    routerMock.query = { page: '2' }
    const wrapper = track(mount(Orders, { attachTo: document.body }))
    await flushPromises()
    routerMock.push.mockClear()
    adminApi.listOrders.mockClear()

    wrapper.vm.orderType = 'plan'
    await flushPromises()
    // 不能给只读 computed 赋值（否则 TypeError），而是改路由 query 去掉 page
    expect(routerMock.push).toHaveBeenCalledWith({ query: { page: undefined } })
    expect(adminApi.listOrders).not.toHaveBeenCalled()
  })

  it('已在第 1 页切类型：直接重拉，不带 page 跳转', async () => {
    const wrapper = track(mount(Orders, { attachTo: document.body }))
    await flushPromises()
    wrapper.vm.orderType = 'plan'
    await flushPromises()
    expect(routerMock.push).not.toHaveBeenCalled()
    expect(adminApi.listOrders).toHaveBeenLastCalledWith(expect.objectContaining({ order_type: 'plan' }), expect.anything())
  })
})

describe('Inbounds.vue — 卸载清搜索防抖定时器', () => {
  it('搜索输入后立刻卸载：防抖到点不再改写新页面 URL', async () => {
    vi.useFakeTimers()
    const wrapper = mount(Inbounds, { attachTo: document.body })
    await flushPromises()
    // 切「全部服务器」才会读 URL 筛选（单台模式由前端过滤）
    wrapper.vm.serverFilter = 'all'
    await flushPromises()
    routerMock.replace.mockClear()
    routerMock.push.mockClear()

    await wrapper.find('.an-search input').setValue('hy2')
    wrapper.unmount()
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
    expect(routerMock.replace).not.toHaveBeenCalled()
    expect(routerMock.push).not.toHaveBeenCalled()
  })
})

describe('XrayRouting.vue — 快速切节点慢响应不覆盖', () => {
  it('1 号节点慢返回后，2 号节点的规则仍是最终展示', async () => {
    routerMock.query = { node: 1 }
    const slow = deferred()
    adminApi.listXrayRouting = vi.fn((id) => {
      if (id === 1) return slow.promise
      return Promise.resolve({ rules: [{ id: 2, remark: 'node2-rule', outbound_tag: 'direct', enabled: true }] })
    })
    const wrapper = track(mount(XrayRouting, { attachTo: document.body }))
    await flushPromises()
    const picker = wrapper.findComponent({ name: 'XrayNodePicker' })
    picker.vm.$emit('update:modelValue', 2)
    await flushPromises()
    expect(wrapper.text()).toContain('node2-rule')

    slow.resolve({ rules: [{ id: 1, remark: 'node1-stale', outbound_tag: 'direct', enabled: true }] })
    await flushPromises()
    expect(wrapper.text()).toContain('node2-rule')
    expect(wrapper.text()).not.toContain('node1-stale')
  })
})

describe('XrayWarp.vue — 快速切节点慢响应不覆盖', () => {
  it('1 号节点慢返回后，2 号节点的状态仍是最终展示', async () => {
    routerMock.query = { node: 1 }
    const slow = deferred()
    adminApi.getXrayWarp = vi.fn((id) => {
      if (id === 1) return slow.promise
      return Promise.resolve({ registered: true, device_id: 'dev-2', applied: true })
    })
    const wrapper = track(mount(XrayWarp, { attachTo: document.body }))
    await flushPromises()
    wrapper.findComponent({ name: 'XrayNodePicker' }).vm.$emit('update:modelValue', 2)
    await flushPromises()
    expect(wrapper.text()).toContain('dev-2')

    slow.resolve({ registered: true, device_id: 'dev-1-stale', applied: true })
    await flushPromises()
    expect(wrapper.text()).toContain('dev-2')
    expect(wrapper.text()).not.toContain('dev-1-stale')
  })
})

describe('Dashboard.vue — 快速切时间窗旧响应不覆盖', () => {
  it('24h 慢返回后，7d 窗口的数据仍是最终展示', async () => {
    installCanvasEnv()
    const slow = deferred()
    adminApi.monitorSummary = vi.fn((w) => {
      if (w === '24h') return slow.promise
      return Promise.resolve({ totals: {}, nodes: [] })
    })
    adminApi.monitorSeries = vi.fn(() => Promise.resolve([]))
    const wrapper = track(mount(Dashboard, { global: { stubs: { RouterLink: true } } }))
    await flushPromises()
    wrapper.vm.windowKey = '7d'
    await flushPromises()

    slow.resolve({ totals: { up: 1, down: 1, total: 2 }, nodes: [{ id: 1, name: 'STALE24H', total: null }] })
    await flushPromises()
    expect(wrapper.text()).not.toContain('STALE24H')
  })
})

describe('TrafficPanel.vue — 快速切用户口径时间窗旧响应不覆盖', () => {
  it('24h 慢返回后，7d 窗口的用户榜仍是最终展示', async () => {
    installCanvasEnv()
    const slow = deferred()
    adminApi.userTrafficRanking = vi.fn((w) => {
      if (w === '24h') return slow.promise
      return Promise.resolve({ rows: [], total_weighted: 0 })
    })
    const wrapper = track(mount(TrafficPanel))
    await flushPromises()
    wrapper.vm.userWindow = '7d'
    await flushPromises()

    slow.resolve({ rows: [{ user_id: 77, email: 'stale@example.com', weighted: 10, up: 1, down: 1 }], total_weighted: 10 })
    await flushPromises()
    expect(wrapper.text()).not.toContain('#77')
  })
})

describe('AuditLogs.vue — 旧响应不覆盖新结果', () => {
  it('连续改筛选时，旧请求的迟到响应被丢弃', async () => {
    const slow = deferred()
    adminApi.auditLogs = vi.fn()
      .mockImplementationOnce(() => slow.promise)
      .mockImplementationOnce(() => Promise.resolve(withPagination([
        { id: 2, type: 'system', action: 'NEW-RESULT', status: 200, created_at: '2026-01-01T00:00:00Z' },
      ])))
    const wrapper = track(mount(AuditLogs, { attachTo: document.body }))
    await flushPromises()
    // 首请求挂着；改类型触发第二次请求
    wrapper.vm.typeFilter = 'system'
    await flushPromises()
    expect(wrapper.text()).toContain('NEW-RESULT')
    // 每次请求都把 config（含 abort signal）透传给 auditLogs，旧请求才能被取消
    expect(adminApi.auditLogs.mock.calls[0][1]?.signal).toBeInstanceOf(AbortSignal)

    slow.resolve(withPagination([{ id: 1, type: 'system', action: 'STALE-OLD', status: 200, created_at: '2026-01-01T00:00:00Z' }]))
    await flushPromises()
    expect(wrapper.text()).toContain('NEW-RESULT')
    expect(wrapper.text()).not.toContain('STALE-OLD')
  })
})
