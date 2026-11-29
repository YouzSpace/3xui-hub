import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 中转页（Relay.vue）。
 *
 * 守的是这一页的「看法」而不是像素：同一份「线路 + 规则」数据，
 * 三视角（链路流 / 按入口 / 按落地）分组对不对、搜索/筛选命中哪些行、
 * 「未中转节点」是不是按规则上的入口端口算的，以及两件不能错的事：
 *   - 延迟探测没实现时只能提示，不能凭空出现延迟数字；
 *   - 一条链路都没有时给出去「隧道」「转发」的引导，而不是空白页。
 */

const { relayApi, adminApi, toast, router } = vi.hoisted(() => ({
  relayApi: {},
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn(), warning: vi.fn() },
  router: { push: vi.fn() },
}))

vi.mock('@/api/relay', () => ({ relayApi }))
vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ useToast: () => toast }))
vi.mock('vue-router', () => ({ useRouter: () => router }))

import Relay from '@/views/admin/Relay.vue'

const NODES = [
  { id: 11, name: 'HK-01', host: '1.1.1.1' },
  { id: 12, name: 'JP-01', host: '2.2.2.2' },
  // 没有任何转发规则入口端口的机器 = 未中转
  { id: 13, name: 'SG-01', host: '3.3.3.3', region_name: '新加坡' },
]

const TUNNELS = [
  { id: 1, name: '香港-东京 TLS', protocol: 'tls', status: 1, sort: 0, forward_count: 2, entry_nodes: [11], entry_names: ['HK-01'] },
  { id: 2, name: '香港-大阪 WS', protocol: 'ws', status: 0, sort: 1, forward_count: 1, entry_nodes: [12], entry_names: ['JP-01'] },
]

const FORWARDS = [
  {
    id: 101, tunnel_id: 1, name: '东京落地', remote_addr: '203.0.113.10:443', status: 1,
    tunnel_name: '香港-东京 TLS', ports: [{ id: 1, forward_id: 101, node_id: 11, port: 20001, in_ip: '' }],
  },
  {
    // 线路停用 → 异常
    id: 102, tunnel_id: 2, name: '大阪落地', remote_addr: '198.51.100.7:8443', status: 1,
    tunnel_name: '香港-大阪 WS', ports: [{ id: 2, forward_id: 102, node_id: 12, port: 20002, in_ip: '' }],
  },
  {
    // 一个入口端口都没有 → 异常
    id: 103, tunnel_id: 1, name: '无入口落地', remote_addr: '192.0.2.9:80', status: 1,
    tunnel_name: '香港-东京 TLS', ports: [],
  },
]

beforeEach(() => {
  vi.clearAllMocks()
  localStorage.clear()
  relayApi.listTunnels = vi.fn(() => Promise.resolve(TUNNELS.map((t) => ({ ...t }))))
  relayApi.listForwards = vi.fn(() => Promise.resolve(FORWARDS.map((f) => ({ ...f }))))
  adminApi.listNodes = vi.fn(() => Promise.resolve(NODES.map((n) => ({ ...n }))))
})

const mounted = []
afterEach(() => {
  mounted.forEach((w) => w.unmount())
  mounted.length = 0
})

const mountPage = async () => {
  const wrapper = mount(Relay, { attachTo: document.body })
  mounted.push(wrapper)
  await flushPromises()
  return wrapper
}

const flowRows = (wrapper) => wrapper.findAll('.rl-line')
const groupCards = (wrapper) => wrapper.findAll('.rl-group')

describe('Relay.vue — 链路流视角', () => {
  it('每条规则一行，入口端口 / 线路名 / 落地地址都画出来', async () => {
    const wrapper = await mountPage()

    expect(flowRows(wrapper)).toHaveLength(3)
    const text = wrapper.text()
    expect(text).toContain('HK-01')
    expect(text).toContain('1.1.1.1:20001')
    expect(text).toContain('香港-东京 TLS')
    expect(text).toContain('东京落地')
    expect(text).toContain('203.0.113.10:443')
  })

  it('线路停用 / 无入口端口标记为异常，正常链路不标', async () => {
    const wrapper = await mountPage()
    const rows = flowRows(wrapper)

    const byText = (s) => rows.find((r) => r.text().includes(s))
    expect(byText('东京落地').classes()).not.toContain('is-issue')
    expect(byText('大阪落地').classes()).toContain('is-issue')
    expect(byText('大阪落地').text()).toContain('线路停用')
    expect(byText('无入口落地').classes()).toContain('is-issue')
    expect(byText('无入口落地').text()).toContain('无入口端口')
  })

  it('汇总口径：3 条链路 / 1 正常 / 2 异常 / 覆盖 2 个入口 / 1 台未中转', async () => {
    const wrapper = await mountPage()

    const summary = wrapper.findAll('.rl-pill').map((p) => p.text())
    expect(summary[0]).toContain('全部线路 3')
    expect(summary[1]).toContain('异常 / 暂停 2')
    expect(summary[2]).toContain('未中转节点 1')
    expect(wrapper.text()).toContain('1 条正常 · 覆盖 2 个入口节点')
  })
})

describe('Relay.vue — 视角切换与分组', () => {
  it('按入口：每条链路落在它的入口节点组里；选择写进 localStorage', async () => {
    const wrapper = await mountPage()
    const btn = wrapper.findAll('.rl-vbtn').find((b) => b.text().includes('按入口'))
    await btn.trigger('click')
    await flushPromises()

    const titles = groupCards(wrapper).map((g) => g.find('.rl-group-title').text())
    expect(titles.sort()).toEqual(['HK-01', 'JP-01', '未配置入口'])
    // 东京落地只挂在 HK-01 下，行主标题是这台机器上的入口端口
    const hk = groupCards(wrapper).find((g) => g.text().includes('HK-01'))
    expect(hk.text()).toContain('东京落地')
    expect(hk.text()).not.toContain('大阪落地')
    expect(hk.find('.rl-row-title').text()).toBe('1.1.1.1:20001')
    expect(localStorage.getItem('relay-lines-view-mode')).toBe('byEntry')
  })

  it('按落地：按落地 host 分组（同落地一条规则，组内条数对）', async () => {
    const wrapper = await mountPage()
    const btn = wrapper.findAll('.rl-vbtn').find((b) => b.text().includes('按落地'))
    await btn.trigger('click')
    await flushPromises()

    const titles = groupCards(wrapper).map((g) => g.find('.rl-group-title').text())
    expect(titles).toEqual(['192.0.2.9', '198.51.100.7', '203.0.113.10'])
    const tokyo = groupCards(wrapper).find((g) => g.text().includes('203.0.113.10'))
    expect(tokyo.text()).toContain('1 条')
  })

  it('记住上次视角：localStorage 里是 byLanding 时直接按落地打开', async () => {
    localStorage.setItem('relay-lines-view-mode', 'byLanding')
    const wrapper = await mountPage()

    expect(flowRows(wrapper)).toHaveLength(0)
    expect(groupCards(wrapper)).toHaveLength(3)
  })
})

describe('Relay.vue — 搜索 / 筛选 / 排序', () => {
  it('搜索落地地址只留命中的链路', async () => {
    const wrapper = await mountPage()
    await wrapper.find('.rl-search input').setValue('203.0.113.10')
    await flushPromises()

    expect(flowRows(wrapper)).toHaveLength(1)
    expect(flowRows(wrapper)[0].text()).toContain('东京落地')
  })

  it('搜索入口节点名 / 端口一样命中（入口、隧道、落地、端口都能搜）', async () => {
    const wrapper = await mountPage()
    const input = wrapper.find('.rl-search input')

    await input.setValue('HK-01')
    await flushPromises()
    expect(flowRows(wrapper)).toHaveLength(1)

    await input.setValue(':20002')
    await flushPromises()
    expect(flowRows(wrapper)).toHaveLength(1)
    expect(flowRows(wrapper)[0].text()).toContain('大阪落地')
  })

  it('筛选「异常 / 暂停」只留异常链路', async () => {
    const wrapper = await mountPage()
    const pill = wrapper.findAll('.rl-pill').find((p) => p.text().includes('异常 / 暂停'))
    await pill.trigger('click')
    await flushPromises()

    expect(flowRows(wrapper)).toHaveLength(2)
    expect(wrapper.text()).not.toContain('东京落地')
  })

  it('筛选「未中转节点」列出没有入口端口的机器，并可点去「转发」', async () => {
    const wrapper = await mountPage()
    const pill = wrapper.findAll('.rl-pill').find((p) => p.text().includes('未中转节点'))
    await pill.trigger('click')
    await flushPromises()

    expect(flowRows(wrapper)).toHaveLength(0)
    const items = wrapper.findAll('.rl-unrelayed')
    expect(items).toHaveLength(1)
    expect(items[0].text()).toContain('SG-01')
    expect(items[0].text()).toContain('3.3.3.3')

    await items[0].trigger('click')
    expect(router.push).toHaveBeenCalledWith({ path: '/admin/forward', query: { node: '13' } })
  })

  it('按落地名称排序（含 localStorage 记忆）', async () => {
    localStorage.setItem('relay-lines-sort-mode', 'name_asc')
    const wrapper = await mountPage()

    const names = flowRows(wrapper).map((r) => r.find('.rl-seg--landing .rl-seg-title').text())
    // 不钉死具体语言下的排序结果（ICU 版本不同会变），只要求「与名称升序一致且不是后端原序」
    expect(names).toEqual([...names].sort((a, b) => a.localeCompare(b, 'zh-CN')))
    // 后端默认顺序是 东京 / 大阪 / 无入口；按名称排后首条不应还是「东京落地」
    expect(names[0]).not.toBe('东京落地')

    // 排序下拉里确实有「按落地名称」这个选项（否则用户换不回来）
    const sortSelect = wrapper
      .findAllComponents({ name: 'Select' })
      .find((c) => (c.props('options') || []).some((o) => o.value === 'name_asc'))
    expect(sortSelect).toBeTruthy()
  })
})

describe('Relay.vue — 延迟探测与导航', () => {
  it('延迟探测未实现：点击只提示，不出现任何延迟数字', async () => {
    const wrapper = await mountPage()

    // 默认没有延迟数据，所有链路显示占位符
    expect(wrapper.text()).not.toMatch(/\d+\s*ms/)

    const latBtn = wrapper.find('.rl-lat-btn')
    await latBtn.trigger('click')
    expect(toast.info).toHaveBeenCalledWith('延迟探测需要后端支持（未实现）')
    expect(wrapper.text()).not.toMatch(/\d+\s*ms/)

    const all = wrapper.findAll('.rl-head-actions button').find((b) => b.text().includes('测延迟'))
    await all.trigger('click')
    expect(toast.info).toHaveBeenCalledTimes(2)
  })

  it('点链路跳到「转发」页对应规则（本页只读，不改规则）', async () => {
    const wrapper = await mountPage()
    await flowRows(wrapper)[0].trigger('click')
    expect(router.push).toHaveBeenCalledWith({ path: '/admin/forward', query: { forward: '101' } })
  })
})

describe('Relay.vue — 空状态', () => {
  it('没有任何规则：给出「隧道 → 转发」的引导，按钮真的会跳转', async () => {
    relayApi.listForwards = vi.fn(() => Promise.resolve([]))
    const wrapper = await mountPage()

    expect(wrapper.text()).toContain('还没有配置中转')
    expect(wrapper.text()).toContain('先去「隧道」建线路，再到「转发」加规则')

    const btns = wrapper.findAll('.rl-empty-actions button')
    await btns[0].trigger('click')
    expect(router.push).toHaveBeenCalledWith({ path: '/admin/tunnel' })
    await btns[1].trigger('click')
    expect(router.push).toHaveBeenCalledWith({ path: '/admin/forward' })
  })

  it('还没有节点：提示先搭节点', async () => {
    adminApi.listNodes = vi.fn(() => Promise.resolve([]))
    relayApi.listForwards = vi.fn(() => Promise.resolve([]))
    const wrapper = await mountPage()

    expect(wrapper.text()).toContain('还没有节点')
  })

  it('节点接口失败但链路拿得到：照常画链路，不误报「还没有节点」', async () => {
    adminApi.listNodes = vi.fn(() => Promise.reject({ message: 'boom' }))
    const wrapper = await mountPage()

    expect(wrapper.text()).not.toContain('还没有节点')
    expect(flowRows(wrapper)).toHaveLength(3)
    // 名称退回编号，并且明确提示节点列表没拿到
    expect(wrapper.text()).toContain('节点 #11')
    expect(wrapper.text()).toContain('节点列表加载失败')
  })

  it('有规则但搜索无命中：给出「没有匹配」而不是空链接路', async () => {
    const wrapper = await mountPage()
    await wrapper.find('.rl-search input').setValue('不存在的关键词')
    await flushPromises()

    expect(flowRows(wrapper)).toHaveLength(0)
    expect(wrapper.text()).toContain('没有匹配的中转链路')
  })

  it('筛选「全部线路」可以从未中转视图切回来；节点不在筛选里时也能看到链路', async () => {
    const wrapper = await mountPage()
    await wrapper.findAll('.rl-pill').find((p) => p.text().includes('未中转节点')).trigger('click')
    await flushPromises()
    expect(flowRows(wrapper)).toHaveLength(0)

    await wrapper.findAll('.rl-pill').find((p) => p.text().includes('全部线路')).trigger('click')
    await flushPromises()
    expect(flowRows(wrapper)).toHaveLength(3)
  })
})
