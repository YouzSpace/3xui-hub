import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 节点列表页 × 行内 agent 版本角标。
 *
 * 这里守的是「模板里调了、script 里没定义」这类只有渲染到那一行才会炸的 bug：
 * 列表模板用 `rowAgentOutdated(n)` / `rowAgentTitle(n)` 两处（有指标 / 无指标两个分支），
 * 函数一被删/一改名，挂载直接抛 "is not a function"，用例立刻红。
 *
 * 口径（见 Nodes.vue 注释）：have 与 want 都拿得到才比较，缺任何一个都算「未上报」，
 * 不能因为面板还没拿到 manifest 就把所有节点标成「落后」。
 */

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn() },
}))

vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ useToast: () => toast }))
// 列表分页走 usePagedList（页码来自路由 query），这里不需要真路由
vi.mock('vue-router', () => ({
  useRoute: () => ({ query: {} }),
  useRouter: () => ({ push: vi.fn(), replace: vi.fn() }),
}))

import Nodes from '@/views/admin/Nodes.vue'

const nodeBase = {
  port: 443, scheme: 'https', status: 'online', latency: 12,
  inbounds: { vless: [1], trojan: [], hysteria: [] },
}

// 四种上报状态各一行：落后 / 一致 / 节点没上报 / 面板没拿到 manifest
const OUTDATED = {
  ...nodeBase, id: 1, name: '老旧节点', driver_type: 'xray', host: 'n1.example.com',
  agent_version: '1.0.9', agent_latest: '1.1.0',
  agent: { cpu: 10, mem: 20, conns: 3 },
}
const SAME = {
  ...nodeBase, id: 2, name: '已是最新', driver_type: 'xray', host: 'n2.example.com',
  agent_version: '1.1.0', agent_latest: '1.1.0',
}
const NO_REPORT = {
  ...nodeBase, id: 3, name: '刚上线', driver_type: 'xray', host: 'n3.example.com',
  agent_version: null, agent_latest: '1.1.0',
}
const NO_MANIFEST = {
  ...nodeBase, id: 4, name: '面板没版本号', driver_type: 'xray', host: 'n4.example.com',
  agent_version: '1.0.9', agent_latest: null,
}

beforeEach(() => {
  adminApi.listNodes = vi.fn(() => Promise.resolve([OUTDATED, SAME, NO_REPORT, NO_MANIFEST]))
  vi.clearAllMocks()
})

const mounted = []
afterEach(() => {
  mounted.forEach((w) => w.unmount())
  mounted.length = 0
})

// 这些用例守的是表格视图的列与行内角标，所以先把视图钉在 table。
const mountPage = async (view = 'table') => {
  localStorage.setItem('admin_servers_view', view)
  const wrapper = mount(Nodes, { attachTo: document.body })
  mounted.push(wrapper)
  await flushPromises()
  return wrapper
}

/** 按节点名找到那一行（表格里一行一个节点） */
const rowOf = (wrapper, name) => wrapper.findAll("tbody tr[data-test=\"server-row\"]").find((tr) => tr.text().includes(name))

describe('Nodes.vue — 行内 agent 版本判断函数', () => {
  it('rowAgentOutdated / rowAgentTitle 在组件上确实定义且可调用', async () => {
    const wrapper = await mountPage()

    // 模板里两处调用点都靠这两个函数；缺一个整页渲染就崩
    expect(typeof wrapper.vm.rowAgentOutdated).toBe('function')
    expect(typeof wrapper.vm.rowAgentTitle).toBe('function')
  })

  it('rowAgentOutdated：只有「两边都有且不一致」才算落后', async () => {
    const wrapper = await mountPage()
    const fn = wrapper.vm.rowAgentOutdated

    expect(fn(OUTDATED)).toBe(true)
    expect(fn(SAME)).toBe(false)
    expect(fn(NO_REPORT)).toBe(false)
    expect(fn(NO_MANIFEST)).toBe(false)
    // 空行 / 缺字段不能抛异常（列表首帧 nodes 还是空数组）
    expect(fn(null)).toBe(false)
    expect(fn(undefined)).toBe(false)
    expect(fn({})).toBe(false)
  })

  it('rowAgentTitle：缺 manifest 时给「未加载」而不是拿 null 比大小', async () => {
    const wrapper = await mountPage()
    const fn = wrapper.vm.rowAgentTitle

    expect(fn(OUTDATED)).toBe('节点上报 1.0.9 / 面板最新 1.1.0')
    // 节点没上报版本：文案里显式写「未上报」，不是空白
    expect(fn(NO_REPORT)).toBe('节点上报 未上报 / 面板最新 1.1.0')
    expect(fn(NO_MANIFEST)).toBe('面板还没拿到最新版本号（manifest 未加载）')
  })
})

describe('Nodes.vue — 行内 agent 角标渲染', () => {
  it('落后节点标黄，其余不标；提示文案各自对上', async () => {
    const wrapper = await mountPage()

    const outdated = rowOf(wrapper, '老旧节点').find('.an-agent-ver')
    expect(outdated.classes()).toContain('is-outdated')
    expect(outdated.attributes('title')).toBe('节点上报 1.0.9 / 面板最新 1.1.0')
    expect(outdated.text()).toContain('1.0.9')

    const same = rowOf(wrapper, '已是最新').find('.an-agent-ver')
    expect(same.classes()).not.toContain('is-outdated')
    expect(same.attributes('title')).toBe('节点上报 1.1.0 / 面板最新 1.1.0')

    // 没上报指标的分支（v-else-if）也要渲染出版本角标，不能只在有 metrics 时才出现
    const noReport = rowOf(wrapper, '刚上线').find('.an-agent-ver')
    expect(noReport.exists()).toBe(true)
    expect(noReport.classes()).not.toContain('is-outdated')
    expect(noReport.text()).toContain('未上报')

    const noManifest = rowOf(wrapper, '面板没版本号').find('.an-agent-ver')
    expect(noManifest.classes()).not.toContain('is-outdated')
    expect(noManifest.attributes('title')).toBe('面板还没拿到最新版本号（manifest 未加载）')
  })

  it('非 xray 节点（3x-ui 面板）不渲染 agent 角标', async () => {
    adminApi.listNodes = vi.fn(() => Promise.resolve([
      { ...nodeBase, id: 9, name: '面板节点', driver_type: '3x-ui', host: 'p1.example.com', username: 'admin' },
    ]))
    const wrapper = await mountPage()

    expect(rowOf(wrapper, '面板节点').find('.an-agent-ver').exists()).toBe(false)
  })
})

/**
 * 地区功能-13：节点列表新增「地区 / 绑定用户·容量 / 配置来源」三列。
 *
 * 这三列的数据来自后端新增字段（region_id / bound_users / capacity），
 * 后端还没合入时字段整体缺失 —— 那里必须显示「—」而不是把 undefined/null 印在页面上。
 * 所以这组用例同时钉两件事：字段在时的渲染口径，字段不在时的兜底。
 */
const REGION_NODES = [
  // 容量为 null = 不限（这就是变异测试要打的地方）
  { ...nodeBase, id: 21, name: '港A', driver_type: '3x-ui', host: 'hk1.example.com', region_id: 7, bound_users: 3, capacity: null },
  // 容量有值：原样显示数字
  { ...nodeBase, id: 22, name: '港B', driver_type: '3x-ui', host: 'hk2.example.com', region_id: 7, bound_users: 2, capacity: 50 },
  // 明确未归属（region_id = null）：全量下发
  { ...nodeBase, id: 23, name: '无地区', driver_type: 'xray', host: 'n9.example.com', region_id: null, bound_users: 0, capacity: null },
  // 老接口：三个字段全缺，一律「—」，不能崩也不能编
  { ...nodeBase, id: 24, name: '老字段', driver_type: 'xray', host: 'old.example.com' },
  // 连 driver_type 都没有的异常行：配置来源同样不能印 undefined
  { ...nodeBase, id: 25, name: '无来源', host: 'x.example.com' },
]

/** 打开某行详情弹窗：点行内「详情」按钮（title="详情"）。 */
const openDetailOf = async (wrapper, name) => {
  const row = rowOf(wrapper, name)
  const detailBtn = row.findAll('button').find((b) => b.attributes('title') === '详情')
  await detailBtn.trigger('click')
  await flushPromises()
}

describe('Nodes.vue — 地区 / 绑定容量 / 配置来源', () => {
  beforeEach(() => {
    adminApi.listRegions = vi.fn(() => Promise.resolve([{ id: 7, name: '香港' }, { id: 8, name: '日本' }]))
    adminApi.listNodes = vi.fn(() => Promise.resolve(REGION_NODES))
    adminApi.getNode = vi.fn((id) => Promise.resolve(REGION_NODES.find((n) => n.id === id)))
  })

  it('列表列：状态 / 名称·地区 / IP / 版本 / 在线 / 流量 / 操作', async () => {
    const wrapper = await mountPage()
    const heads = wrapper.findAll('thead th').map((th) => th.text())
    expect(heads).toEqual(['状态', '名称 / 地区', 'IP', '版本', '在线', '流量', '操作'])
    // 地区名仍在「名称 / 地区」列内展示
    expect(rowOf(wrapper, '港A').find('.an-region').text()).toBe('香港')
  })

  it('地区：有归属显示地区名，null 显示「未归属（全量）」，字段缺失显示「—」', async () => {
    const wrapper = await mountPage()
    expect(rowOf(wrapper, '港A').find('.an-region').text()).toBe('香港')
    expect(rowOf(wrapper, '无地区').find('.an-region').text()).toBe('未归属（全量）')
    expect(rowOf(wrapper, '老字段').find('.an-region').text()).toBe('—')
  })

  it('绑定用户/容量：capacity 为空显示「不限」，有值原样显示（详情弹窗）', async () => {
    const wrapper = await mountPage()
    await openDetailOf(wrapper, '港A')
    expect(document.body.textContent).toContain('绑定用户 / 容量：3 / 不限')

    await wrapper.vm.$nextTick()
    // 关掉再开下一台
    wrapper.vm.detailOpen = false
    await flushPromises()
    await openDetailOf(wrapper, '港B')
    expect(document.body.textContent).toContain('绑定用户 / 容量：2 / 50')
  })

  it('绑定用户/容量：bound_users 字段缺失显示「—」，不显示 undefined', async () => {
    const wrapper = await mountPage()
    await openDetailOf(wrapper, '老字段')
    expect(document.body.textContent).toContain('绑定用户 / 容量：—')
    expect(document.body.textContent).not.toContain('undefined')
  })

  it('配置来源：3x-ui 与 xray 各自文案，字段缺失「—」（详情弹窗）', async () => {
    const wrapper = await mountPage()
    await openDetailOf(wrapper, '港A')
    expect(document.body.textContent).toContain('3x-ui（手动配置）')

    wrapper.vm.detailOpen = false
    await flushPromises()
    await openDetailOf(wrapper, '无地区')
    expect(document.body.textContent).toContain('模板 / 自定义')

    wrapper.vm.detailOpen = false
    await flushPromises()
    await openDetailOf(wrapper, '无来源')
    expect(document.body.textContent).toContain('配置来源—')
  })

  it('地区字典拉不到时（后端未合入）地区名退回 #id，页面照常渲染', async () => {
    adminApi.listRegions = vi.fn(() => Promise.reject({ message: '404' }))
    const wrapper = await mountPage()
    expect(rowOf(wrapper, '港A').find('.an-region').text()).toBe('#7')
    expect(rowOf(wrapper, '无地区').find('.an-region').text()).toBe('未归属（全量）')
  })

  it('地区字典是 data:{regions:[...]} 包裹形状时也要认（后端列表口径）', async () => {
    adminApi.listRegions = vi.fn(() => Promise.resolve({ regions: [{ id: 7, name: '香港' }] }))
    const wrapper = await mountPage()
    expect(rowOf(wrapper, '港A').find('.an-region').text()).toBe('香港')
  })
})

/**
 * 地区功能-22：编辑弹窗里容量框下方的「系统建议」一行。
 *
 * 数据来自 GET /nodes/:id/capacity-recommend（后端按最近 7 天内存样本反推）。
 * 两件事必须守住：
 *  1. 有推荐时显示「💡 系统建议 X 万（置信度 Y）」，「采用」只是把数字填进容量框（不直接提交）；
 *  2. 接口不存在（404 / 方法都没有）时整行不渲染，也不弹错误 —— 保存节点的链路不能受影响。
 */
describe('Nodes.vue — 容量建议', () => {
  const openEditOf = async (wrapper, name) => {
    // 行内四个按钮：测试 / 详情 / 编辑 / 删除 —— 按 title 找「编辑」
    const row = rowOf(wrapper, name)
    const editBtn = row.findAll('button').find((b) => b.attributes('title') === '编辑')
    await editBtn.trigger('click')
    await flushPromises()
  }

  beforeEach(() => {
    adminApi.listRegions = vi.fn(() => Promise.resolve([{ id: 7, name: '香港' }]))
    adminApi.listNodes = vi.fn(() => Promise.resolve(REGION_NODES))
    adminApi.getNode = vi.fn((id) => Promise.resolve(REGION_NODES.find((n) => n.id === id)))
    adminApi.setNodeCapacity = vi.fn(() => Promise.resolve({}))
    adminApi.capacityRecommend = vi.fn(() =>
      Promise.resolve({ NodeID: 21, Suggest: 342000, PerUserKB: 0, Basis: 'percent', Confidence: 'high', Samples: 42, Reason: '按占用百分比斜率推算' }),
    )
  })

  it('弹窗里按 万 显示建议容量 + 置信度，「采用」把值填进容量框', async () => {
    const wrapper = await mountPage()
    await openEditOf(wrapper, '港A')

    const line = document.body.querySelector('[data-test="capacity-rec"]')
    expect(line).toBeTruthy()
    expect(line.textContent).toContain('系统建议 34.2 万')
    expect(line.textContent).toContain('置信度 高')

    const adoptBtn = [...line.querySelectorAll('button')].find((b) => b.textContent.trim() === '采用')
    expect(adoptBtn).toBeTruthy()
    adoptBtn.click()
    await flushPromises()

    // 采用 = 填进容量框（走原来的保存流程才落库，可反悔）
    expect(wrapper.vm.form.capacity).toBe('342000')
    expect(adminApi.setNodeCapacity).not.toHaveBeenCalled()
  })

  it('推荐接口不存在时不渲染这一行，也不弹错误，弹窗照常打开', async () => {
    adminApi.capacityRecommend = undefined
    const wrapper = await mountPage()
    await openEditOf(wrapper, '港A')

    expect(document.body.querySelector('[data-test="capacity-rec"]')).toBeNull()
    expect(toast.error).not.toHaveBeenCalled()
    expect(wrapper.vm.modalOpen).toBe(true)
    expect(wrapper.vm.form.capacity).toBe('')
  })

  it('接口报错（节点没有样本 / 404）同样静默：不渲染、不弹错误', async () => {
    adminApi.capacityRecommend = vi.fn(() => Promise.reject({ message: '404 page not found' }))
    const wrapper = await mountPage()
    await openEditOf(wrapper, '港A')

    expect(document.body.querySelector('[data-test="capacity-rec"]')).toBeNull()
    expect(toast.error).not.toHaveBeenCalled()
  })
})

/**
 * 服务器页对齐 ：详情弹窗的 10 个操作。
 *
 * 三项要守住：
 *  1. 10 个按钮一个不少、顺序固定；
 *  2. 后端没接口的（443 端口复用 / 回退）按钮显示为不可用，且 title 写明「后端待接入」；
 *  3. 可用按钮点了要发对应请求：调优 → sysctl、升级 → upgrade-agent、测试点 → test。
 */
describe('Nodes.vue — 服务器详情弹窗 9 个操作', () => {
  const XRAY = {
    ...nodeBase, id: 31, name: '裸机A', driver_type: 'xray', host: '1.1.1.1',
    status: 'online', agent_version: '1.0.9', agent_latest: '1.1.0',
    agent: { cpu: 5, mem: 9, conns: 1, active_users: 2, up_speed: 1024, down_speed: 2048 },
    inbounds: { vless: [3] },
  }

  beforeEach(() => {
    adminApi.listRegions = vi.fn(() => Promise.resolve([]))
    adminApi.listNodes = vi.fn(() => Promise.resolve([XRAY]))
    adminApi.getNode = vi.fn(() => Promise.resolve({ ...XRAY, install_command: 'curl foo', node_secret: 'SECRET' }))
    adminApi.monitorSummary = vi.fn(() => Promise.resolve({ nodes: [] }))
    adminApi.sysctlApply = vi.fn(() => Promise.resolve({ result: { applied: { 'net.ipv4.tcp_congestion_control': 'bbr' } } }))
    adminApi.upgradeNodeAgent = vi.fn(() => Promise.resolve({ message: '已下发' }))
    adminApi.testNode = vi.fn(() => Promise.resolve({ latency_ms: 12 }))
  })

  const actionButtons = () => [...document.body.querySelectorAll('[data-test="server-actions"] .sv-action')]

  it('9 个操作全部在位，顺序固定', async () => {
    const wrapper = await mountPage()
    await openDetailOf(wrapper, '裸机A')
    expect(actionButtons().map((b) => b.textContent.trim())).toEqual([
      '监控', '安装命令', '调优', '443 端口复用', '编辑', '测试点', '升级', '回退', '删除',
    ])
  })

  it('后端无接口的「443 端口复用 / 回退」标为不可用，title 写明后端待接入', async () => {
    const wrapper = await mountPage()
    await openDetailOf(wrapper, '裸机A')
    for (const key of ['port-mux', 'rollback']) {
      const btn = document.body.querySelector(`[data-action="${key}"]`)
      expect(btn.getAttribute('aria-disabled')).toBe('true')
      expect(btn.getAttribute('title')).toContain('后端待接入')
    }
  })

  it('点「调优」弹调优框，下发走 sysctl 接口', async () => {
    const wrapper = await mountPage()
    await openDetailOf(wrapper, '裸机A')
    document.body.querySelector('[data-action="tune"]').click()
    await flushPromises()
    expect(wrapper.vm.tuneOpen).toBe(true)
    await wrapper.vm.applyTune()
    expect(adminApi.sysctlApply).toHaveBeenCalledWith(31, { profile: 'bbr' })
  })

  it('点「升级」下发 upgrade-agent；点「测试点」走 test 接口', async () => {
    const wrapper = await mountPage()
    await openDetailOf(wrapper, '裸机A')
    document.body.querySelector('[data-action="upgrade"]').click()
    await flushPromises()
    expect(adminApi.upgradeNodeAgent).toHaveBeenCalledWith(31)

    document.body.querySelector('[data-action="test"]').click()
    await flushPromises()
    expect(adminApi.testNode).toHaveBeenCalledWith(31)
  })

  it('「监控」「安装命令」在弹窗内切换子视图，不再另发请求', async () => {
    const wrapper = await mountPage()
    await openDetailOf(wrapper, '裸机A')
    const getCalls = adminApi.getNode.mock.calls.length

    document.body.querySelector('[data-action="monitor"]').click()
    await flushPromises()
    expect(wrapper.vm.detailOpen).toBe(true)
    expect(document.body.querySelector('[data-test="server-actions"]')).toBeTruthy()

    document.body.querySelector('[data-action="install"]').click()
    await flushPromises()
    const cmd = document.body.querySelector('[data-test="install-command"]')
    expect(cmd).toBeTruthy()
    expect(cmd.value).toBe('curl foo')
    expect(adminApi.getNode.mock.calls.length).toBe(getCalls)
  })

  it('「删除」先关详情再走现有删除确认', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(true)
    adminApi.deleteNode = vi.fn(() => Promise.resolve({ message: '已删除' }))
    const wrapper = await mountPage()
    await openDetailOf(wrapper, '裸机A')
    document.body.querySelector('[data-action="delete"]').click()
    await flushPromises()
    expect(wrapper.vm.detailOpen).toBe(false)
    expect(adminApi.deleteNode).toHaveBeenCalledWith(31)
    confirmSpy.mockRestore()
  })
})

describe('Nodes.vue — 列表搜索 / 状态筛选', () => {
  const LIST = [
    { ...nodeBase, id: 41, name: '香港一号', host: 'hk1.example.com', status: 'online', driver_type: '3x-ui' },
    { ...nodeBase, id: 42, name: '日本二号', host: 'jp.example.com', status: 'offline', driver_type: '3x-ui' },
  ]

  beforeEach(() => {
    adminApi.listRegions = vi.fn(() => Promise.resolve([]))
    // 过滤态走 all=1 取全量；非过滤态分页接口返回同一份
    adminApi.listNodes = vi.fn(() => Promise.resolve(LIST))
    adminApi.monitorSummary = vi.fn(() => Promise.resolve({ nodes: [] }))
  })

  it('搜索框按名称 / IP 过滤（不区分大小写）', async () => {
    const wrapper = await mountPage()
    wrapper.vm.searchQuery = 'JP.EXAMPLE'
    await flushPromises()
    await new Promise((r) => setTimeout(r, 350)) // 搜索防抖
    await flushPromises()
    const names = wrapper.findAll('[data-test="server-row"]').map((tr) => tr.text())
    expect(names.length).toBe(1)
    expect(names[0]).toContain('日本二号')
  })

  it('状态筛选：只看离线', async () => {
    const wrapper = await mountPage()
    wrapper.vm.statusFilter = 'offline'
    await flushPromises()
    await new Promise((r) => setTimeout(r, 350))
    await flushPromises()
    const rows = wrapper.findAll('[data-test="server-row"]')
    expect(rows.length).toBe(1)
    expect(rows[0].text()).toContain('离线')
  })

  it('过滤态下隐藏分页条（结果已在前端全量过滤）', async () => {
    const wrapper = await mountPage()
    expect(wrapper.find('.ch-pagination').exists()).toBe(true)
    wrapper.vm.statusFilter = 'online'
    await flushPromises()
    expect(wrapper.find('.ch-pagination').exists()).toBe(false)
  })
})

/**
 * 服务器页补齐 剩余能力：
 * 地区 / 客户端类型筛选、流量排序、备注搜索、详情弹窗三个 tab 的内容。
 *
 * 守两件事：
 *  1. 新筛选维度真的参与过滤（不是只摆个下拉），且和搜索 / 分页的关系不变；
 *  2. 详情弹窗的「内核信息 / 监控卡片」只展示接口真给的字段 —— 缺数据必须写「未上报 / —」，
 *     不能让 undefined 或伪造的 0 漏到页面上。
 */
describe('Nodes.vue — 地区 / 客户端类型筛选 + 流量排序', () => {
  const LIST = [
    { ...nodeBase, id: 51, name: '香港A', host: 'hk1.example.com', status: 'online', driver_type: 'xray', region_id: 7 },
    { ...nodeBase, id: 52, name: '日本B', host: 'jp.example.com', status: 'offline', driver_type: '3x-ui', region_id: 8 },
    { ...nodeBase, id: 53, name: '无归属C', host: 'nz.example.com', status: 'online', driver_type: 'xray', region_id: null },
    { ...nodeBase, id: 54, name: '老字段D', host: 'old.example.com', status: 'online' },
    { ...nodeBase, id: 55, name: '备注E', host: 'e.example.com', status: 'online', driver_type: '3x-ui', region_id: 7, remark: '备用线路' },
  ]

  beforeEach(() => {
    adminApi.listRegions = vi.fn(() => Promise.resolve([{ id: 7, name: '香港' }, { id: 8, name: '日本' }]))
    adminApi.listNodes = vi.fn(() => Promise.resolve(LIST))
    adminApi.monitorSummary = vi.fn(() =>
      Promise.resolve({
        nodes: [
          { id: 51, up: 100, down: 900, total: 1000 },
          { id: 52, up: 5000, down: 7000, total: 12000 },
          // 53 / 54 / 55 没有汇总数据
        ],
      }),
    )
  })

  const rowNames = (wrapper) => wrapper.findAll('[data-test="server-row"]').map((tr) => tr.text())

  const waitDebounce = async () => {
    await flushPromises()
    await new Promise((r) => setTimeout(r, 350))
    await flushPromises()
  }

  it('按地区筛选：命中地区 / 未归属（含字段缺失）/ 全部', async () => {
    const wrapper = await mountPage()

    wrapper.vm.regionFilter = '7'
    await waitDebounce()
    expect(rowNames(wrapper).length).toBe(2)
    expect(rowNames(wrapper).join()).toContain('香港A')
    expect(rowNames(wrapper).join()).toContain('备注E')

    wrapper.vm.regionFilter = 'none'
    await waitDebounce()
    const none = rowNames(wrapper)
    expect(none.length).toBe(2)
    expect(none.join()).toContain('无归属C')
    // 字段整体缺失（后端老接口）同样算未归属
    expect(none.join()).toContain('老字段D')

    wrapper.vm.regionFilter = ''
    await waitDebounce()
    expect(rowNames(wrapper).length).toBe(5)
  })

  it('按客户端类型筛选：xray / 3x-ui（缺 driver_type 按 3x-ui 算）', async () => {
    const wrapper = await mountPage()

    wrapper.vm.clientFilter = 'xray'
    await waitDebounce()
    const xray = rowNames(wrapper)
    expect(xray.length).toBe(2)
    expect(xray.join()).toContain('香港A')
    expect(xray.join()).toContain('无归属C')

    wrapper.vm.clientFilter = '3x-ui'
    await waitDebounce()
    const panel = rowNames(wrapper)
    expect(panel.length).toBe(3)
    expect(panel.join()).toContain('日本B')
    expect(panel.join()).toContain('备注E')
    expect(panel.join()).toContain('老字段D')
  })

  it('地区下拉有「全部 / 各字典项 / 未归属」三个来源', async () => {
    const wrapper = await mountPage()
    expect(wrapper.vm.regionFilterOptions.map((o) => o.label)).toEqual(['全部地区', '香港', '日本', '未归属（全量）'])
  })

  it('按流量排序：有数据在前降序，没有汇总的排最后（不拿 0 冒充）', async () => {
    const wrapper = await mountPage()
    wrapper.vm.sortKey = 'traffic'
    await flushPromises()
    const names = rowNames(wrapper)
    expect(names[0]).toContain('日本B') // 12000
    expect(names[1]).toContain('香港A') // 1000
    // 剩下三个没有本月汇总：留在末尾
    expect(names.slice(2).join()).not.toContain('日本B')
  })

  it('搜索备注字段也能命中', async () => {
    const wrapper = await mountPage()
    wrapper.vm.searchQuery = '备用'
    await waitDebounce()
    const names = rowNames(wrapper)
    expect(names.length).toBe(1)
    expect(names[0]).toContain('备注E')
  })

  it('地区 / 客户端筛选生效时同样走全量（隐藏分页条）', async () => {
    const wrapper = await mountPage()
    expect(wrapper.find('.ch-pagination').exists()).toBe(true)
    wrapper.vm.clientFilter = 'xray'
    await waitDebounce()
    expect(wrapper.find('.ch-pagination').exists()).toBe(false)
    expect(adminApi.listNodes).toHaveBeenCalledWith({ all: 1 })
  })
})

describe('Nodes.vue — 详情弹窗 概览 / 监控 / 安装命令 三个 tab', () => {
  const XRAY = {
    ...nodeBase, id: 61, name: '裸机B', driver_type: 'xray', host: '2.2.2.2',
    status: 'online', xray_version: '25.1.1', agent_version: '1.0.9', agent_latest: '1.1.0',
    config_version: 12, ws_connected: true,
    inbounds: { vless: [1, 2], trojan: [3] },
    agent: { cpu: 91.2, mem: 42.5, conns: 8, active_users: 3, up_speed: 2048, down_speed: 1048576, uptime: 90061, at: 1700000000 },
  }
  const DETAIL = {
    ...XRAY,
    install_command: 'curl install.sh',
    bbr: { tcp_congestion_control: 'bbr', default_qdisc: 'fq', bbr_module: true, conntrack_max: 65535 },
  }

  beforeEach(() => {
    adminApi.listRegions = vi.fn(() => Promise.resolve([]))
    adminApi.listNodes = vi.fn(() => Promise.resolve([XRAY]))
    adminApi.getNode = vi.fn(() => Promise.resolve(DETAIL))
    adminApi.monitorSummary = vi.fn(() =>
      Promise.resolve({
        nodes: [
          { id: 61, up: 10, down: 20, total: 30, cpu_avg: 21.5, cpu_max: 80, mem_avg: 30, mem_max: 50, peak_rate: 4096 },
        ],
      }),
    )
  })

  const detailActions = () => [...document.body.querySelectorAll('[data-test="server-actions"] .sv-action')]
  const selectTab = async (wrapper, key) => {
    wrapper.vm.detailOpen = true
    await flushPromises()
    document.body.querySelector(`[data-tab="${key}"]`).click()
    await flushPromises()
  }

  it('概览 tab 有内核信息：内核 / agent / 通道 / 配置版本 + 已启用协议', async () => {
    const wrapper = await mountPage()
    await openDetailOf(wrapper, '裸机B')
    await selectTab(wrapper, 'overview')

    const box = document.body.querySelector('[data-test="kernel-info"]')
    expect(box).toBeTruthy()
    const text = box.textContent
    expect(text).toContain('25.1.1')
    expect(text).toContain('面板最新 1.1.0（可升级）')
    expect(text).toContain('WS 长连接')
    expect(text).toContain('v12')
    // 已启用协议只列启用中且有入站的协议
    expect(text).toContain('vless ×2')
    expect(text).toContain('trojan ×1')
  })

  it('监控 tab 把心跳做成数字卡片，并附本月均值/峰值', async () => {
    const wrapper = await mountPage()
    await openDetailOf(wrapper, '裸机B')
    await selectTab(wrapper, 'monitor')

    const kpi = (key) => document.body.querySelector(`[data-kpi="${key}"]`)
    expect(kpi('cpu').textContent).toContain('91.2%')
    // CPU 高占用走 danger 级
    expect(kpi('cpu').classList.contains('is-danger')).toBe(true)
    expect(kpi('mem').textContent).toContain('42.5%')
    expect(kpi('conns').textContent).toContain('8')
    expect(kpi('users').textContent).toContain('3')
    expect(kpi('up').textContent).toContain('2.0 KB/s')
    expect(kpi('down').textContent).toContain('1.0 MB/s')
    expect(kpi('uptime').textContent).toContain('1 天')

    const month = document.body.querySelector('[data-test="month-summary"]')
    expect(month).toBeTruthy()
    expect(month.textContent).toContain('21.5%')
    expect(month.textContent).toContain('80.0%')
  })

  it('监控 tab 没有汇总数据时整块不渲染，实时卡片照常', async () => {
    adminApi.monitorSummary = vi.fn(() => Promise.resolve({ nodes: [] }))
    const wrapper = await mountPage()
    await openDetailOf(wrapper, '裸机B')
    await selectTab(wrapper, 'monitor')

    expect(document.body.querySelector('[data-test="month-summary"]')).toBeNull()
    expect(document.body.querySelector('[data-kpi="cpu"]').textContent).toContain('91.2%')
  })

  it('监控 tab 刷新按钮同时重拉详情与本月汇总', async () => {
    const wrapper = await mountPage()
    await openDetailOf(wrapper, '裸机B')
    await selectTab(wrapper, 'monitor')
    const beforeDetail = adminApi.getNode.mock.calls.length
    const beforeMonth = adminApi.monitorSummary.mock.calls.length

    await wrapper.vm.refreshDetail()
    await flushPromises()
    expect(adminApi.getNode.mock.calls.length).toBe(beforeDetail + 1)
    expect(adminApi.monitorSummary.mock.calls.length).toBe(beforeMonth + 1)
  })

  it('点顶部「监控」按钮切到监控 tab；「安装命令」切到安装 tab', async () => {
    const wrapper = await mountPage()
    await openDetailOf(wrapper, '裸机B')

    document.body.querySelector('[data-action="monitor"]').click()
    await flushPromises()
    expect(document.body.querySelector('[data-test="detail-monitor"]')).toBeTruthy()

    document.body.querySelector('[data-action="install"]').click()
    await flushPromises()
    expect(document.body.querySelector('[data-test="install-command"]').value).toBe('curl install.sh')
    expect(detailActions().length).toBe(9)
  })

  it('3x-ui 面板节点：内核信息只有面板版本，协议未配置不编造', async () => {
    const PANEL = { ...nodeBase, id: 62, name: '面板C', driver_type: '3x-ui', host: 'p.example.com', driver_version: '2.6.7', inbounds: {} }
    adminApi.listNodes = vi.fn(() => Promise.resolve([PANEL]))
    adminApi.getNode = vi.fn(() => Promise.resolve(PANEL))
    const wrapper = await mountPage()
    await openDetailOf(wrapper, '面板C')

    const box = document.body.querySelector('[data-test="kernel-info"]')
    expect(box.textContent).toContain('2.6.7')
    expect(box.textContent).toContain('未配置')
  })
})

/**
 * 服务器页卡片视图（默认视图）。
 *
 * 守三件事：
 *  1. 默认是卡片、切换写 localStorage、重挂载后恢复；
 *  2. 卡片只展示接口真给的字段 —— 没有磁盘 / 配额 / 延迟数据就不渲染，缺指标写「—」；
 *  3. 卡片上的操作按钮仍走原有方法（测试 / 详情 / 编辑 / 删除），不会被整卡点击吞掉。
 */
describe('Nodes.vue — 卡片视图', () => {
  const CARDS = [
    {
      ...nodeBase, id: 71, name: '港卡一', driver_type: 'xray', host: '10.0.0.1', host_v6: '2602::1',
      status: 'online', xray_version: '25.1.1', agent_version: '1.0.9', agent_latest: '1.1.0',
      lag_seconds: 120, region_id: 7,
      agent: { cpu: 30, mem: 72, conns: 8 },
    },
    // 3x-ui 面板节点：没有 agent 指标，也没有任何版本字段
    { ...nodeBase, id: 72, name: '面板卡二', driver_type: '3x-ui', host: 'p.example.com', status: 'offline' },
    // 高占用节点：CPU ≥85 走危险色
    { ...nodeBase, id: 73, name: '满载卡三', driver_type: 'xray', host: '10.0.0.3', status: 'online', agent: { cpu: 91, mem: 50, conns: 0 } },
  ]

  const cards = () => [...document.body.querySelectorAll('[data-test="server-card"]')]
  const cardOf = (name) => cards().find((c) => c.textContent.includes(name))

  beforeEach(() => {
    adminApi.listRegions = vi.fn(() => Promise.resolve([{ id: 7, name: '香港' }]))
    adminApi.listNodes = vi.fn(() => Promise.resolve(CARDS))
    adminApi.monitorSummary = vi.fn(() => Promise.resolve({ nodes: [{ id: 71, up: 1024, down: 3072, total: 4096 }] }))
    adminApi.testNode = vi.fn(() => Promise.resolve({ latency_ms: 12 }))
  })

  it('默认卡片视图；表格行不渲染；切换按钮写 localStorage 并切回表格', async () => {
    const wrapper = await mountPage('cards')

    expect(wrapper.find('[data-test="server-cards"]').exists()).toBe(true)
    expect(wrapper.findAll('[data-test="server-row"]').length).toBe(0)

    // 没写过 key 时默认卡片（readViewMode 的兜底）
    localStorage.clear()
    const fresh = await mountPage('cards')
    expect(fresh.vm.viewMode).toBe('cards')

    await wrapper.find('[data-test="view-table"]').trigger('click')
    await flushPromises()
    expect(wrapper.findAll('[data-test="server-row"]').length).toBe(3)
    expect(localStorage.getItem('admin_servers_view')).toBe('table')

    await wrapper.find('[data-test="view-cards"]').trigger('click')
    await flushPromises()
    expect(localStorage.getItem('admin_servers_view')).toBe('cards')
  })

  it('localStorage 里的视图选择在重新挂载后恢复', async () => {
    localStorage.setItem('admin_servers_view', 'table')
    const wrapper = await mountPage('table')
    expect(wrapper.vm.viewMode).toBe('table')
    expect(wrapper.findAll('[data-test="server-row"]').length).toBe(3)
  })

  it('卡片头部：状态点 / 名称 / xray 标签 / 地区；第二行地址 · 内核 · agent 版本', async () => {
    await mountPage('cards')

    const c = cardOf('港卡一')
    expect(c.querySelector('.an-dot').classList.contains('is-online')).toBe(true)
    expect(c.querySelector('.an-card-title').textContent).toBe('港卡一')
    expect(c.querySelector('.an-card-region').textContent).toBe('香港')
    // xray 标签只在 xray 节点出现
    expect(c.querySelector('.ch-badge').textContent).toContain('xray')
    expect(cardOf('面板卡二').querySelector('.ch-badge')).toBeNull()

    const meta = c.querySelector('.an-card-meta').textContent
    expect(meta).toContain('10.0.0.1 / 2602::1')
    expect(meta).toContain('25.1.1')
    expect(meta).toContain('agent 1.0.9')
    // 版本落后 → 标黄；面板节点不渲染 agent 角标
    expect(c.querySelector('.an-agent-ver').classList.contains('is-outdated')).toBe(true)
    expect(cardOf('面板卡二').querySelector('.an-agent-ver')).toBeNull()

    // 离线节点状态点变灰
    expect(cardOf('面板卡二').querySelector('.an-dot').classList.contains('is-offline')).toBe(true)
  })

  it('指标：CPU / 内存两列 + 阈值配色；没上报显示「—」且进度条为空', async () => {
    await mountPage('cards')

    const c = cardOf('港卡一')
    const metrics = [...c.querySelectorAll('.an-metric')]
    expect(metrics.length).toBe(2) // 没有磁盘数据，不做第三列
    expect(metrics[0].querySelector('.an-metric-value').textContent).toBe('30%')
    expect(metrics[1].querySelector('.an-metric-value').textContent).toBe('72%')
    // 72% → 警告；30% → 正常
    expect(metrics[0].querySelector('.an-bar-fill').classList.contains('is-normal')).toBe(true)
    expect(metrics[1].querySelector('.an-bar-fill').classList.contains('is-warning')).toBe(true)
    expect(metrics[1].querySelector('.an-bar-fill').style.width).toBe('72%')

    // 高占用：危险色
    const hot = cardOf('满载卡三').querySelector('.an-bar-fill')
    expect(hot.classList.contains('is-danger')).toBe(true)

    // 没指标：两个「—」，进度条为空
    const none = [...cardOf('面板卡二').querySelectorAll('.an-metric')]
    expect(none.map((m) => m.querySelector('.an-metric-value').textContent)).toEqual(['—', '—'])
    expect(none.every((m) => m.querySelector('.an-bar-fill').classList.contains('is-empty'))).toBe(true)
    // 没有 agent 时连接数也是「—」，不写成 0
    expect(cardOf('面板卡二').querySelector('.an-card-sub').textContent).toContain('连接 —')
  })

  it('流量行：本月流量 + 连接数；滞后超过 60s 才提示', async () => {
    await mountPage('cards')

    const c = cardOf('港卡一')
    expect(c.querySelector('.an-card-traffic').textContent).toContain('4.0 KB')
    expect(c.querySelector('.an-card-sub').textContent).toContain('连接 8')
    expect(c.querySelector('.an-card-sub').textContent).toContain('滞后 120s')

    // 没有汇总数据：显示「—」，不编 0
    expect(cardOf('满载卡三').querySelector('.an-card-traffic').textContent).toContain('—')
    expect(cardOf('满载卡三').querySelector('.an-card-sub').textContent).not.toContain('滞后')
  })

  it('卡片操作按钮沿用原有方法，且不会触发整卡跳详情', async () => {
    const wrapper = await mountPage('cards')
    const c = cardOf('港卡一')

    const btn = (title) => [...c.querySelectorAll('button')].find((b) => b.getAttribute('title') === title)

    btn('测试连接').click()
    await flushPromises()
    expect(adminApi.testNode).toHaveBeenCalledWith(71)

    // 编辑 / 详情 / 删除按钮都在（删除这里不点，避免 confirm）
    expect(btn('编辑')).toBeTruthy()
    expect(btn('详情')).toBeTruthy()
    expect(btn('删除')).toBeTruthy()

    // 操作按钮上的 click 已 stop：点完不会把页面带到详情弹窗
    expect(wrapper.vm.detailOpen).toBe(false)
  })

  it('整卡可点进详情', async () => {
    const wrapper = await mountPage('cards')
    const c = cardOf('港卡一')
    c.click()
    await flushPromises()
    expect(wrapper.vm.detailOpen).toBe(true)
    expect(wrapper.vm.detailNode.name).toBe('港卡一')
  })

  it('搜索 / 筛选在卡片视图下同样生效', async () => {
    await mountPage('cards')
    expect(cards().length).toBe(3)

    const input = document.body.querySelector('input[data-test="server-search"], [data-test="server-search"] input')
    input.value = '面板'
    input.dispatchEvent(new Event('input'))
    await flushPromises()
    await new Promise((r) => setTimeout(r, 350))
    await flushPromises()

    expect(cards().length).toBe(1)
    expect(cards()[0].textContent).toContain('面板卡二')
  })

  it('加载失败时给出重试入口', async () => {
    adminApi.listNodes = vi.fn(() => Promise.reject({ message: '网络错误' }))
    await mountPage('cards')
    expect(document.body.querySelector('[data-test="server-error"]').textContent).toContain('网络错误')
  })
})
