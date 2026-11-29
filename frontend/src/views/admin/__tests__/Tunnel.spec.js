import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 隧道页（线路管理）。
 *
 * 守的几件事：
 *  1. 列表口径：协议 / 引擎 / IP 偏好 / 倍率 / 流量方向 / 入口节点（名称缺失时退回 #id）；
 *  2. 新建：必填校验在前端拦下，提交的 payload 数字是 number（后端 ShouldBindJSON 对
 *     "1.5" 这种字符串塞 float 字段会报参数错误）；
 *  3. 编辑：回填后端字段，PUT 只提交表单里的字段；
 *  4. 状态开关：乐观回写，接口失败必须回滚到原状态；
 *  5. 删除：确认弹窗讲清「连带删除规则与入口端口」，确认后调 DELETE；
 *  6. 展开：按 tunnel_id 拉规则，展示端口与跳转转发页的入口。
 */

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))

vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ useToast: () => toast }))

import Tunnel from '@/views/admin/Tunnel.vue'

const TUNNELS = [
  {
    id: 1,
    name: '香港 → 东京',
    protocol: 'tls',
    engine: 'realm',
    ip_preference: 'v4',
    probe_target_host: 'www.bing.com',
    probe_target_port: 443,
    traffic_ratio: 1.5,
    in_flow: 2 * 1024 * 1024,
    out_flow: 4 * 1024 * 1024,
    status: 1,
    sort: 0,
    forward_count: 2,
    entry_nodes: [11, 12],
    entry_names: ['hk-1', 'hk-2'],
  },
  {
    id: 2,
    name: '备用线路',
    protocol: 'ws',
    engine: '',
    ip_preference: '',
    probe_target_host: '',
    probe_target_port: 0,
    traffic_ratio: 1,
    in_flow: 0,
    out_flow: 0,
    status: 0,
    sort: 1,
    forward_count: 0,
    // 名称取不到时退回 #节点id，不谎报「无入口」
    entry_nodes: [13],
    entry_names: [],
  },
]

const RULES = [
  {
    id: 101,
    tunnel_id: 1,
    name: '东京-01',
    remote_addr: '10.0.0.8:8443',
    strategy: 'fifo',
    status: 1,
    ports: [
      { node_id: 11, port: 20001, in_ip: '' },
      { node_id: 12, port: 20002, in_ip: '192.0.2.1' },
    ],
    node_names: ['hk-1', 'hk-2'],
  },
]

beforeEach(() => {
  vi.clearAllMocks()
  document.body.innerHTML = ''
  adminApi.listTunnels = vi.fn(() => Promise.resolve(TUNNELS.map((t) => ({ ...t }))))
  adminApi.createTunnel = vi.fn(() => Promise.resolve({ id: 3 }))
  adminApi.updateTunnel = vi.fn((id, data) => Promise.resolve({ id, ...data }))
  adminApi.deleteTunnel = vi.fn(() => Promise.resolve({ id: 1 }))
  adminApi.listForwards = vi.fn(() => Promise.resolve(RULES.map((r) => ({ ...r }))))
})

const mounted = []
afterEach(() => {
  mounted.forEach((w) => w.unmount())
  mounted.length = 0
  document.body.innerHTML = ''
})

// router-link 在单测里没有真路由：stub 成带 href 的 <a>，跳转链接的断言才有意义
const RouterLinkStub = {
  props: ['to'],
  template: '<a :href="to"><slot /></a>',
}

const mountPage = async () => {
  const wrapper = mount(Tunnel, {
    attachTo: document.body,
    global: { stubs: { RouterLink: RouterLinkStub } },
  })
  mounted.push(wrapper)
  await flushPromises()
  return wrapper
}

/** 按 label 找表单字段里的输入框（label 内 span 文案 + Input 组件） */
const fieldInput = (labelText) => {
  const field = [...document.body.querySelectorAll('.ch-modal-card .ch-field')].find((el) =>
    el.querySelector('span')?.textContent.includes(labelText),
  )
  return field?.querySelector('input') || null
}

const rowOf = (wrapper, name) =>
  wrapper.findAll('tr[data-test="tunnel-row"]').find((tr) => tr.text().includes(name))

const modalButton = (label) =>
  [...document.body.querySelectorAll('.ch-modal-footer button')].find((b) => b.textContent.includes(label))

describe('Tunnel.vue — 列表', () => {
  it('渲染协议 / 引擎 / IP 偏好 / 倍率 / 入口节点', async () => {
    const wrapper = await mountPage()
    const row = rowOf(wrapper, '香港 → 东京')

    expect(row).toBeTruthy()
    expect(row.text()).toContain('TLS')
    expect(row.text()).toContain('realm')
    expect(row.text()).toContain('IPv4')
    expect(row.text()).toContain('1.5×')
    expect(row.text()).toContain('hk-1、hk-2')
    // 探测目标拼在名称下方
    expect(row.text()).toContain('探测 www.bing.com:443')
  })

  it('流量方向：↑ 上传（out_flow）/ ↓ 下载（in_flow）', async () => {
    const wrapper = await mountPage()
    const row = rowOf(wrapper, '香港 → 东京')
    expect(row.text()).toContain('↑ 4.0 MB / ↓ 2.0 MB')
  })

  it('引擎为空显示「面板内置」，IP 偏好为空显示「跟随节点」，入口名缺失退回 #id', async () => {
    const wrapper = await mountPage()
    const row = rowOf(wrapper, '备用线路')
    expect(row.text()).toContain('面板内置')
    expect(row.text()).toContain('跟随节点')
    expect(row.text()).toContain('#13')
  })

  it('搜索与状态筛选都在前端做，不重新请求', async () => {
    const wrapper = await mountPage()
    expect(adminApi.listTunnels).toHaveBeenCalledTimes(1)

    await wrapper.find('.tn-search input').setValue('备用')
    expect(wrapper.findAll('tr[data-test="tunnel-row"]')).toHaveLength(1)
    expect(rowOf(wrapper, '备用线路')).toBeTruthy()

    await wrapper.find('.tn-search input').setValue('')
    expect(wrapper.findAll('tr[data-test="tunnel-row"]')).toHaveLength(2)
    expect(adminApi.listTunnels).toHaveBeenCalledTimes(1)
  })

  it('加载失败显示原因与重试，不白屏', async () => {
    adminApi.listTunnels = vi.fn(() => Promise.reject({ message: '线路服务不可用' }))
    const wrapper = await mountPage()
    expect(wrapper.text()).toContain('加载失败：线路服务不可用')
    expect(wrapper.text()).toContain('重试')
  })
})

describe('Tunnel.vue — 新建 / 编辑', () => {
  it('名称为空时前端拦下，不发请求', async () => {
    const wrapper = await mountPage()
    await wrapper.find('[data-test="tunnel-create"]').trigger('click')
    await flushPromises()

    modalButton('创建').click()
    await flushPromises()

    expect(adminApi.createTunnel).not.toHaveBeenCalled()
    expect(document.body.textContent).toContain('请填写线路名称')
  })

  it('新建提交的 payload 数字是 number，默认协议 tls / 引擎空 / 倍率 1', async () => {
    const wrapper = await mountPage()
    await wrapper.find('[data-test="tunnel-create"]').trigger('click')
    await flushPromises()

    const nameInput = fieldInput('线路名称')
    nameInput.value = '新线路'
    nameInput.dispatchEvent(new Event('input'))
    await flushPromises()

    modalButton('创建').click()
    await flushPromises()

    expect(adminApi.createTunnel).toHaveBeenCalledTimes(1)
    const payload = adminApi.createTunnel.mock.calls[0][0]
    expect(payload).toMatchObject({
      name: '新线路',
      protocol: 'tls',
      engine: '',
      ip_preference: '',
      traffic_ratio: 1,
      status: 1,
    })
    expect(typeof payload.traffic_ratio).toBe('number')
    expect(typeof payload.sort).toBe('number')
    expect(typeof payload.probe_target_port).toBe('number')
  })

  it('协议三选一：点 WS 后提交 protocol=ws', async () => {
    const wrapper = await mountPage()
    await wrapper.find('[data-test="tunnel-create"]').trigger('click')
    await flushPromises()

    const nameInput = fieldInput('线路名称')
    nameInput.value = 'WS 线路'
    nameInput.dispatchEvent(new Event('input'))
    document.body.querySelector('[data-test="tunnel-protocol-ws"]').click()
    await flushPromises()

    modalButton('创建').click()
    await flushPromises()

    expect(adminApi.createTunnel.mock.calls[0][0].protocol).toBe('ws')
  })

  it('编辑回填后端字段，并走 PUT', async () => {
    const wrapper = await mountPage()
    rowOf(wrapper, '香港 → 东京').find('[data-test="tunnel-edit"]').trigger('click')
    await flushPromises()

    const nameInput = fieldInput('线路名称')
    expect(nameInput.value).toBe('香港 → 东京')
    expect(fieldInput('流量倍率').value).toBe('1.5')

    nameInput.value = '香港 → 东京（改名）'
    nameInput.dispatchEvent(new Event('input'))
    await flushPromises()

    modalButton('保存').click()
    await flushPromises()

    expect(adminApi.updateTunnel).toHaveBeenCalledTimes(1)
    expect(adminApi.updateTunnel.mock.calls[0][0]).toBe(1)
    expect(adminApi.updateTunnel.mock.calls[0][1].name).toBe('香港 → 东京（改名）')
  })

  it('后端业务错误（名称已存在）原样弹出', async () => {
    adminApi.createTunnel = vi.fn(() => Promise.reject({ message: '线路名称已存在' }))
    const wrapper = await mountPage()
    await wrapper.find('[data-test="tunnel-create"]').trigger('click')
    await flushPromises()

    const nameInput = fieldInput('线路名称')
    nameInput.value = '香港 → 东京'
    nameInput.dispatchEvent(new Event('input'))
    await flushPromises()

    modalButton('创建').click()
    await flushPromises()

    expect(toast.error).toHaveBeenCalledWith('线路名称已存在')
  })
})

describe('Tunnel.vue — 状态切换', () => {
  it('启用中的线路点开关 → PUT status=0', async () => {
    const wrapper = await mountPage()
    const row = rowOf(wrapper, '香港 → 东京')
    await row.find('[data-test="tunnel-status-toggle-1"]').trigger('change')
    await flushPromises()

    expect(adminApi.updateTunnel).toHaveBeenCalledWith(1, { status: 0 })
    expect(toast.success).toHaveBeenCalledWith('已停用「香港 → 东京」')
  })

  it('接口失败时回滚到原状态', async () => {
    adminApi.updateTunnel = vi.fn(() => Promise.reject({ message: '节点拒绝' }))
    const wrapper = await mountPage()
    const toggle = rowOf(wrapper, '香港 → 东京').find('[data-test="tunnel-status-toggle-1"]')
    expect(toggle.element.checked).toBe(true)

    await toggle.trigger('change')
    await flushPromises()

    // 乐观回写后失败：重新读回 DOM 里的勾选态必须是原来的「启用」
    expect(rowOf(wrapper, '香港 → 东京').find('[data-test="tunnel-status-toggle-1"]').element.checked).toBe(true)
    expect(toast.error).toHaveBeenCalledWith('节点拒绝')
  })
})

describe('Tunnel.vue — 删除', () => {
  it('确认弹窗说明会连带删除规则与入口端口，确认后调 DELETE', async () => {
    const wrapper = await mountPage()
    rowOf(wrapper, '香港 → 东京').find('[data-test="tunnel-delete"]').trigger('click')
    await flushPromises()

    const text = document.body.textContent
    expect(text).toContain('连带删除')
    expect(text).toContain('所有转发规则和入口端口')
    expect(text).toContain('2')

    document.body.querySelector('[data-test="tunnel-delete-confirm"]').click()
    await flushPromises()

    expect(adminApi.deleteTunnel).toHaveBeenCalledWith(1)
    expect(toast.success).toHaveBeenCalledWith('已删除「香港 → 东京」')
    // 删除后刷新列表
    expect(adminApi.listTunnels).toHaveBeenCalledTimes(2)
  })
})

describe('Tunnel.vue — 展开规则', () => {
  it('点行展开：按 tunnel_id 拉规则，展示落地地址 / 入口端口 / 跳转转发页', async () => {
    const wrapper = await mountPage()
    rowOf(wrapper, '香港 → 东京').trigger('click')
    await flushPromises()

    expect(adminApi.listForwards).toHaveBeenCalledWith({ tunnel_id: 1 }, expect.anything())
    const expand = wrapper.find('tr.tn-expand')
    expect(expand.exists()).toBe(true)
    expect(expand.text()).toContain('东京-01')
    expect(expand.text()).toContain('10.0.0.8:8443')
    // 端口：无监听 IP 时用同序节点名，有 in_ip 时用 in_ip
    expect(expand.text()).toContain('hk-1:20001')
    expect(expand.text()).toContain('192.0.2.1:20002')
    expect(expand.find('a[href="/admin/forward"]').exists()).toBe(true)
  })

  it('再点一次收起', async () => {
    const wrapper = await mountPage()
    rowOf(wrapper, '香港 → 东京').trigger('click')
    await flushPromises()
    expect(wrapper.find('tr.tn-expand').exists()).toBe(true)

    rowOf(wrapper, '香港 → 东京').trigger('click')
    await flushPromises()
    expect(wrapper.find('tr.tn-expand').exists()).toBe(false)
  })
})
