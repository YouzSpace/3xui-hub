import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 转发页（admin/Forward.vue）× 列表 / 筛选 / 批量 / 端口契约。
 *
 * 这页最容易坏的不是渲染，而是「发出去的请求和列表上写的不是一回事」：
 *   - PUT /forwards/:id 带 ports 数组 = **整体替换**，漏传一个端口就会被后端删掉；
 *   - 同节点同端口后端会 400，前端必须先挡；
 *   - 批量操作没有批量接口，必须**串行**逐条调，不能 Promise.all 一把梭；
 *   - remote_addr 不是 host:port 时后端会拒绝，前端也要先挡。
 * 下面把这几条硬契约逐条钉住，顺带覆盖搜索 / 三维筛选 / 单条删除的确认流程。
 */

const { adminApi, toast, confirmMock } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn(), warning: vi.fn() },
  confirmMock: vi.fn(),
}))

vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ useToast: () => toast }))
vi.mock('@/composables/useConfirm', () => ({
  useConfirm: () => ({ confirm: confirmMock, ConfirmHost: { template: '<div />' } }),
}))

import Forward from '@/views/admin/Forward.vue'
import Select from '@/components/ui/Select.vue'
import MultiSelect from '@/components/ui/MultiSelect.vue'
import ForwardPortEditor from '@/components/admin/forward/ForwardPortEditor.vue'
import {
  parseHostPort,
  validatePortRows,
  validateForwardForm,
  buildForwardPayload,
  matchesForwardQuery,
  parseImportData,
  buildExportItems,
} from '@/components/admin/forward/forwardModel'
import { portsSummary, forwardFlowText } from '@/components/admin/forward/forwardDisplay'

/* ── 测试数据 ─────────────────────────────────────────────────── */

const TUNNELS = [
  { id: 1, name: '港一 → 日本', protocol: 'tls' },
  { id: 2, name: '港二 → 美国', protocol: 'ws' },
]
const NODES = [
  { id: 11, name: '香港入口' },
  { id: 22, name: '日本入口' },
]

const mkForward = (over = {}) => ({
  id: 1,
  tunnel_id: 1,
  name: '规则一',
  remote_addr: '203.0.113.10:443',
  strategy: 'fifo',
  in_flow: 0,
  out_flow: 0,
  max_conn: 0,
  ip_max_conn: 0,
  proxy_protocol: 0,
  proxy_protocol_receive: 0,
  proxy_protocol_send: 0,
  status: 1,
  ports: [{ id: 101, forward_id: 1, node_id: 11, port: 20001, in_ip: '' }],
  ...over,
})

const FORWARDS = [
  mkForward({ id: 1, name: '香港 → 东京', tunnel_id: 1, remote_addr: '203.0.113.10:443', ports: [{ id: 101, node_id: 11, port: 20001, in_ip: '' }] }),
  mkForward({
    id: 2, name: '香港 → 大阪', tunnel_id: 1, remote_addr: '198.51.100.7:8443', status: 0, strategy: 'round',
    ports: [{ id: 102, node_id: 22, port: 30002, in_ip: '' }, { id: 103, node_id: 11, port: 30002, in_ip: '' }],
  }),
  mkForward({ id: 3, name: '备用线路', tunnel_id: 2, remote_addr: 'osaka.example.com:9443', ports: [] }),
]

beforeEach(() => {
  adminApi.listRelayForwards = vi.fn(() => Promise.resolve(FORWARDS.map((f) => ({ ...f }))))
  adminApi.listRelayTunnels = vi.fn(() => Promise.resolve(TUNNELS))
  adminApi.listNodes = vi.fn(() => Promise.resolve(NODES))
  adminApi.updateRelayForward = vi.fn(() => Promise.resolve({}))
  adminApi.createRelayForward = vi.fn(() => Promise.resolve({}))
  adminApi.deleteRelayForward = vi.fn(() => Promise.resolve({}))
  confirmMock.mockReset()
  confirmMock.mockResolvedValue(true)
  vi.clearAllMocks()
})

const mounted = []
afterEach(() => {
  mounted.forEach((w) => w.unmount())
  mounted.length = 0
})

const mountPage = async () => {
  const wrapper = mount(Forward, { attachTo: document.body })
  mounted.push(wrapper)
  await flushPromises()
  return wrapper
}

const rowsOf = (wrapper) => wrapper.findAll('tbody tr[data-test="forward-row"]')
const rowNames = (wrapper) => rowsOf(wrapper).map((tr) => tr.find('.fw-name-text').text())

/* ── 纯函数：地址 / 端口 / 表单 / 导入导出 ─────────────────────── */

describe('forwardModel — host:port 与入口端口校验', () => {
  it('parseHostPort 接受域名 / IPv4 / [IPv6]，拒绝裸 IPv6 与非法端口', () => {
    expect(parseHostPort('example.com:443')).toEqual({ host: 'example.com', port: 443 })
    expect(parseHostPort('203.0.113.10:8443')).toEqual({ host: '203.0.113.10', port: 8443 })
    expect(parseHostPort('[2001:db8::1]:443')).toEqual({ host: '2001:db8::1', port: 443 })

    expect(parseHostPort('2001:db8::1:443').error).toContain('IPv6')
    expect(parseHostPort('example.com').error).toBeTruthy()
    expect(parseHostPort('example.com:0').error).toContain('1-65535')
    expect(parseHostPort('example.com:70000').error).toContain('1-65535')
    expect(parseHostPort('').error).toBeTruthy()
  })

  it('validatePortRows 拦住「同节点同端口」——后端会 400 的那一条', () => {
    expect(validatePortRows([{ node_id: 11, port: '20001' }])).toBe('')
    // 不同节点同端口是允许的
    expect(validatePortRows([{ node_id: 11, port: '20001' }, { node_id: 22, port: '20001' }])).toBe('')
    expect(validatePortRows([{ node_id: 11, port: '20001' }, { node_id: 11, port: '20001' }])).toContain('重复')
    expect(validatePortRows([{ node_id: 0, port: '20001' }])).toContain('请选择入口节点')
    expect(validatePortRows([{ node_id: 11, port: 'abc' }])).toContain('1-65535')
  })

  it('validateForwardForm：名称 / 线路 / 落地地址 / 端口齐全才通过', () => {
    const ok = {
      name: '规则', tunnel_id: 1, remote_addr: '203.0.113.10:443', strategy: 'fifo',
      max_conn: 0, ip_max_conn: 0, ports: [{ node_id: 11, port: '20001' }],
    }
    expect(validateForwardForm(ok)).toEqual({})

    expect(validateForwardForm({ ...ok, name: '  ' }).name).toBeTruthy()
    expect(validateForwardForm({ ...ok, tunnel_id: null }).tunnel_id).toBeTruthy()
    expect(validateForwardForm({ ...ok, remote_addr: 'no-port' }).remote_addr).toBeTruthy()
    expect(validateForwardForm({ ...ok, strategy: 'bad' }).strategy).toBeTruthy()
    expect(validateForwardForm({ ...ok, max_conn: 'abc' }).max_conn).toBeTruthy()
    expect(validateForwardForm({ ...ok, ports: [{ node_id: 11, port: '1' }, { node_id: 11, port: '1' }] }).ports).toContain('重复')
  })

  it('buildForwardPayload 把端口行数字化、并把 ports 原样整体带上（PUT = 整体替换）', () => {
    const payload = buildForwardPayload({
      name: '  规则  ', tunnel_id: '1', remote_addr: ' 203.0.113.10:443 ', strategy: 'round',
      status: 0, max_conn: '10', ip_max_conn: '',
      proxy_protocol: 1, proxy_protocol_receive: 0, proxy_protocol_send: 1,
      ports: [{ node_id: '11', port: '20001', in_ip: ' 10.0.0.1 ' }, { node_id: 22, port: '20002' }],
    })
    expect(payload.name).toBe('规则')
    expect(payload.tunnel_id).toBe(1)
    expect(payload.remote_addr).toBe('203.0.113.10:443')
    expect(payload.strategy).toBe('round')
    expect(payload.status).toBe(0)
    expect(payload.max_conn).toBe(10)
    expect(payload.ip_max_conn).toBe(0)
    expect(payload.proxy_protocol).toBe(1)
    expect(payload.proxy_protocol_send).toBe(1)
    expect(payload.ports).toEqual([
      { node_id: 11, port: 20001, in_ip: '10.0.0.1' },
      { node_id: 22, port: 20002, in_ip: '' },
    ])
  })

  it('matchesForwardQuery 命中名称 / 落地地址 / 入口端口号', () => {
    const f = FORWARDS[1]
    expect(matchesForwardQuery(f, '大阪')).toBe(true)
    expect(matchesForwardQuery(f, '198.51.100')).toBe(true)
    expect(matchesForwardQuery(f, '30002')).toBe(true)
    expect(matchesForwardQuery(f, '不存在的关键字')).toBe(false)
    expect(matchesForwardQuery(f, '')).toBe(true)
  })
})

describe('forwardModel — 导入格式（对齐 FLYX import-format.ts）', () => {
  it('接受 dest / listen_port / name，连续拼接的 JSON 对象也能拆开', () => {
    const text = '{"dest":["203.0.113.10:443"],"listen_port":20001,"name":"A"}{"dest":"198.51.100.7:443","name":"B"}'
    const items = parseImportData(text)
    expect(items).toHaveLength(2)
    expect(items[0].data).toMatchObject({ name: 'A', dest: ['203.0.113.10:443'], listen_port: 20001 })
    expect(items[1].data).toMatchObject({ name: 'B', dest: ['198.51.100.7:443'], listen_port: null })
  })

  it('非法条目逐条给错误，不牵连其它条目', () => {
    const items = parseImportData('[{"dest":["x"],"name":"bad"},{"dest":["a:1"],"name":"ok"}]')
    expect(items[0].error).toBeTruthy()
    expect(items[1].data.name).toBe('ok')
  })

  it('落地地址只支持单个 host:port（后端 remote_addr 是单值）', () => {
    const items = parseImportData('{"dest":["a:1","b:2"],"name":"多目标"}')
    expect(items[0].error).toContain('单个')
  })

  it('导出条目可被原样导入（名字 / 地址 / 端口还原）', () => {
    const [item] = buildExportItems([FORWARDS[0]], {
      tunnelNameOf: (id) => TUNNELS.find((t) => t.id === id)?.name || '',
      nodeNameOf: (id) => NODES.find((n) => n.id === id)?.name || '',
    })
    expect(item).toMatchObject({ name: '香港 → 东京', dest: ['203.0.113.10:443'], listen_port: 20001 })
    expect(item.ports[0]).toMatchObject({ node_id: 11, port: 20001, node_name: '香港入口' })

    const back = parseImportData(JSON.stringify([item]))
    expect(back[0].data).toMatchObject({ name: '香港 → 东京', dest: ['203.0.113.10:443'], listen_port: 20001 })
  })
})

describe('forwardDisplay — 列表展示口径', () => {
  it('流量按 ↑上行 ↓下行；端口摘要超过 2 个折叠成 +N', () => {
    expect(forwardFlowText({ in_flow: 1024, out_flow: 2048 })).toBe('↑2.0 KB ↓1.0 KB')

    const nameOf = (id) => NODES.find((n) => n.id === id)?.name || `#${id}`
    expect(portsSummary([{ node_id: 11, port: 20001 }], nameOf)).toBe('香港入口:20001')
    expect(portsSummary([{ node_id: 11, port: 1 }, { node_id: 22, port: 2 }, { node_id: 11, port: 3 }], nameOf))
      .toBe('香港入口:1、日本入口:2 +1')
    expect(portsSummary([], nameOf)).toBe('未设置')
  })
})

/* ── 页面：加载 / 筛选 / 搜索 ─────────────────────────────────── */

describe('Forward.vue — 列表 / 筛选 / 搜索', () => {
  it('挂载即拉规则 + 线路 + 节点，并渲染全部规则行', async () => {
    const wrapper = await mountPage()
    expect(adminApi.listRelayForwards).toHaveBeenCalled()
    expect(adminApi.listRelayTunnels).toHaveBeenCalled()
    expect(rowNames(wrapper)).toEqual(['香港 → 东京', '香港 → 大阪', '备用线路'])
  })

  it('搜索框按名称 / 落地地址 / 端口过滤', async () => {
    const wrapper = await mountPage()
    await wrapper.find('.fw-search input').setValue('30002')
    expect(rowNames(wrapper)).toEqual(['香港 → 大阪'])

    await wrapper.find('.fw-search input').setValue('osaka.example.com')
    expect(rowNames(wrapper)).toEqual(['备用线路'])

    await wrapper.find('.fw-search input').setValue('')
    expect(rowNames(wrapper)).toHaveLength(3)
  })

  it('三维筛选：线路 / 状态（下拉选完即生效）', async () => {
    const wrapper = await mountPage()

    // 三个筛选下拉按 options 首项文案区分（全部线路 / 全部状态 / 全部节点）
    const tunnelSelect = wrapper.findAllComponents(Select)
      .find((s) => s.props('options')?.[0]?.label === '全部线路')
    tunnelSelect.vm.$emit('update:modelValue', 2)
    await flushPromises()
    expect(rowNames(wrapper)).toEqual(['备用线路'])

    tunnelSelect.vm.$emit('update:modelValue', 'all')
    await flushPromises()

    const statusSelect = wrapper.findAllComponents(Select)
      .find((s) => s.props('options')?.[0]?.label === '全部状态')
    statusSelect.vm.$emit('update:modelValue', 'disabled')
    await flushPromises()
    expect(rowNames(wrapper)).toEqual(['香港 → 大阪'])

    // 「清除筛选」一次性复位
    const reset = wrapper.findAll('button').find((b) => b.text() === '清除筛选')
    await reset.trigger('click')
    expect(rowNames(wrapper)).toHaveLength(3)
  })

  it('加载失败时显示错误文案，不发散成空白表格', async () => {
    adminApi.listRelayForwards = vi.fn(() => Promise.reject({ message: '加载炸了' }))
    const wrapper = await mountPage()
    expect(wrapper.find('.fw-warn').text()).toContain('加载炸了')
    expect(wrapper.text()).toContain('加载失败')
  })
})

/* ── 页面：批量操作（串行） ───────────────────────────────────── */

describe('Forward.vue — 批量启停 / 删除（串行）', () => {
  const selectAll = async (wrapper) => {
    // 全选框在表头第一列
    const box = wrapper.find('thead input[type="checkbox"]')
    await box.setValue(true)
  }

  it('批量启用按勾选逐条串行 PUT，且发的是 status-only（不带 ports，避免整体替换端口）', async () => {
    // 串行断言：并发计数，任意时刻最多 1 笔在飞
    let inflight = 0
    let maxInflight = 0
    adminApi.updateRelayForward = vi.fn(async () => {
      inflight += 1
      maxInflight = Math.max(maxInflight, inflight)
      await new Promise((resolve) => setTimeout(resolve, 0))
      inflight -= 1
      return {}
    })

    const wrapper = await mountPage()
    await selectAll(wrapper)
    expect(wrapper.text()).toContain('3 条已选')

    const enable = wrapper.findAll('.fw-bulk-actions button').find((b) => b.text() === '启用')
    await enable.trigger('click')
    // 每笔请求内部有一个 setTimeout(0)，3 笔串行需要让出若干轮事件循环
    for (let i = 0; i < 12; i += 1) {
      await new Promise((resolve) => setTimeout(resolve, 0))
      await flushPromises()
    }

    expect(adminApi.updateRelayForward).toHaveBeenCalledTimes(3)
    const calls = adminApi.updateRelayForward.mock.calls
    expect(calls.map((c) => c[0]).sort()).toEqual([1, 2, 3])
    for (const [, payload] of calls) {
      expect(payload).toEqual({ status: 1 })
    }
    expect(maxInflight).toBe(1)
    expect(toast.success).toHaveBeenCalled()
  })

  it('批量删除先确认；确认后逐条 DELETE', async () => {
    const wrapper = await mountPage()
    await selectAll(wrapper)
    const del = wrapper.findAll('.fw-bulk-actions button').find((b) => b.text().includes('删除选中'))
    await del.trigger('click')
    await flushPromises()

    expect(confirmMock).toHaveBeenCalledTimes(1)
    expect(adminApi.deleteRelayForward).toHaveBeenCalledTimes(3)
  })

  it('确认框返回 false 时一条也不删', async () => {
    confirmMock.mockResolvedValue(false)
    const wrapper = await mountPage()
    await selectAll(wrapper)
    const del = wrapper.findAll('.fw-bulk-actions button').find((b) => b.text().includes('删除选中'))
    await del.trigger('click')
    await flushPromises()
    expect(adminApi.deleteRelayForward).not.toHaveBeenCalled()
  })
})

/* ── 页面：单条删除 ───────────────────────────────────────────── */

describe('Forward.vue — 单条删除', () => {
  it('点删除 → 确认 → DELETE 该 id', async () => {
    const wrapper = await mountPage()
    const firstRow = rowsOf(wrapper)[0]
    const delBtn = firstRow.findAll('.fw-icon-btn').find((b) => b.attributes('title') === '删除')
    await delBtn.trigger('click')
    await flushPromises()

    expect(confirmMock).toHaveBeenCalledTimes(1)
    expect(adminApi.deleteRelayForward).toHaveBeenCalledWith(1)
  })
})

/* ── 入口端口编辑器（弹窗内的多选节点批量加行） ────────────────── */

describe('ForwardPortEditor — 选节点批量加端口行', () => {
  const mountEditor = async (rows = []) => {
    const wrapper = mount(ForwardPortEditor, {
      props: { modelValue: rows, nodes: NODES },
      attachTo: document.body,
    })
    mounted.push(wrapper)
    await flushPromises()
    return wrapper
  }

  it('「加一行」默认选第一个未使用的节点', async () => {
    const wrapper = await mountEditor([{ node_id: 11, port: '20001', in_ip: '' }])
    const add = wrapper.findAll('button').find((b) => b.text().includes('加一行'))
    await add.trigger('click')

    const emitted = wrapper.emitted('update:modelValue')
    const next = emitted.at(-1)[0]
    // 11 已用 → 新行落到 22
    expect(next).toHaveLength(2)
    expect(next[1].node_id).toBe(22)
  })

  it('多选节点 + 统一端口 → 每个节点各加一行；重复行不重复加', async () => {
    const wrapper = await mountEditor([])

    // 多选组件选中 11、22
    const multi = wrapper.findComponent(MultiSelect)
    multi.vm.$emit('update:modelValue', [11, 22])
    await flushPromises()

    // 统一端口
    const portInput = wrapper.findAll('.fw-port-bulk input')
    await portInput[0].setValue('20001')

    const apply = wrapper.findAll('button').find((b) => b.text() === '添加所选节点')
    await apply.trigger('click')

    let next = wrapper.emitted('update:modelValue').at(-1)[0]
    expect(next).toEqual([
      { node_id: 11, port: '20001', in_ip: '' },
      { node_id: 22, port: '20001', in_ip: '' },
    ])

    // 再来一次：完全相同的两行不再叠加
    multi.vm.$emit('update:modelValue', [11, 22])
    await flushPromises()
    await portInput[0].setValue('20001')
    await apply.trigger('click')
    next = wrapper.emitted('update:modelValue').at(-1)[0]
    expect(next).toHaveLength(2)
  })

  it('删行按索引移除，不改其它行', async () => {
    const wrapper = await mountEditor([
      { node_id: 11, port: '1', in_ip: '' },
      { node_id: 22, port: '2', in_ip: '' },
    ])
    const removeBtns = wrapper.findAll('.fw-port-row button[title="删除这行"]')
    await removeBtns[0].trigger('click')
    expect(wrapper.emitted('update:modelValue').at(-1)[0]).toEqual([
      { node_id: 22, port: '2', in_ip: '' },
    ])
  })
})

/* ── 页面：新建 / 编辑弹窗 ───────────────────────────────────── */

describe('Forward.vue — 新建 / 编辑弹窗', () => {
  it('「新建规则」打开弹窗；表单非法时提交不发请求并显示错误', async () => {
    const wrapper = await mountPage()
    const createBtn = wrapper.findAll('button').find((b) => b.text().includes('新建规则'))
    await createBtn.trigger('click')
    await flushPromises()

    // 弹窗内容 Teleport 到 body：直接按文本找到「创建规则」按钮
    const submit = [...document.querySelectorAll('button')].find((b) => b.textContent.trim() === '创建规则')
    expect(submit).toBeTruthy()
    submit.click()
    await flushPromises()

    expect(adminApi.createRelayForward).not.toHaveBeenCalled()
    expect(document.body.textContent).toContain('规则名称不能为空')
  })

  it('编辑已有规则：预填端口，保存时 PUT 带完整 ports（整体替换）', async () => {
    const wrapper = await mountPage()
    const row2 = rowsOf(wrapper).find((tr) => tr.text().includes('香港 → 大阪'))
    const editBtn = row2.findAll('.fw-icon-btn').find((b) => b.attributes('title') === '编辑')
    await editBtn.trigger('click')
    await flushPromises()

    const save = [...document.querySelectorAll('button')].find((b) => b.textContent.trim() === '保存修改')
    save.click()
    await flushPromises()

    expect(adminApi.updateRelayForward).toHaveBeenCalledTimes(1)
    const [id, payload] = adminApi.updateRelayForward.mock.calls[0]
    expect(id).toBe(2)
    // 两个端口都带上（整体替换语义：漏一个就被后端删掉）
    expect(payload.ports).toEqual([
      { node_id: 22, port: 30002, in_ip: '' },
      { node_id: 11, port: 30002, in_ip: '' },
    ])
  })

  it('后端返回业务错误时把 msg 原样展示（不吞成「保存失败」以外的空文案）', async () => {
    adminApi.updateRelayForward = vi.fn(() => Promise.reject({ message: '同一节点上的端口 30002 重复' }))
    const wrapper = await mountPage()
    const row2 = rowsOf(wrapper).find((tr) => tr.text().includes('香港 → 大阪'))
    const editBtn = row2.findAll('.fw-icon-btn').find((b) => b.attributes('title') === '编辑')
    await editBtn.trigger('click')
    await flushPromises()

    const save = [...document.querySelectorAll('button')].find((b) => b.textContent.trim() === '保存修改')
    save.click()
    await flushPromises()

    expect(toast.error).toHaveBeenCalledWith('同一节点上的端口 30002 重复')
  })
})

/* ── 页面：批量删除后勾选状态 ─────────────────────────────────── */

describe('Forward.vue — 刷新后清理失效勾选', () => {
  it('重新加载后，勾选里已不存在的 id 会被摘掉', async () => {
    const wrapper = await mountPage()
    await wrapper.find('thead input[type="checkbox"]').setValue(true)
    expect(wrapper.text()).toContain('3 条已选')

    // 下一次加载只剩 1 条
    adminApi.listRelayForwards = vi.fn(() => Promise.resolve([FORWARDS[0]]))
    const refresh = wrapper.findAll('button').find((b) => b.text().includes('刷新'))
    await refresh.trigger('click')
    await flushPromises()

    expect(rowNames(wrapper)).toEqual(['香港 → 东京'])
    // 只剩 1 条可见且它仍被勾着 → 全选态成立；多选的幽灵 id 不残留
    expect(wrapper.text()).not.toContain('3 条已选')
  })
})
