import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 操作审计页：type / status / search 三个筛选到后端参数的映射 + error 折叠展开。
 *
 * 后端只有 type / status / search 三个参数（system_sqlstore.go OperationLogPage）。
 * 这里盯的就是这条映射别写反、别悄悄丢掉分页。
 *
 * 3x-ui 下线后，「对账漂移 / 3x-ui 写回失败」二级筛选与漂移行标色已随之后端不再写
 * 这两类 action 而移除；系统事件只剩 agent 升级、REALITY 巡检/故障转移、登录审计等。
 */

const { adminApi } = vi.hoisted(() => ({ adminApi: {} }))
vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('vue-router', () => ({
  useRoute: () => ({ query: {} }),
  useRouter: () => ({ push: vi.fn(), replace: vi.fn() }),
}))

import AuditLogs from '@/views/admin/AuditLogs.vue'

// 故意写长：> 80 字，用来验默认截断与「展开」看全文
const LONG_ERR =
  '节点 agent 自动升级失败：指令已下发但 300 秒内没有回执，节点可能离线或 agent 版本过旧；' +
  '已按重试策略退避重放，超过上限后放弃并留痕（节点 hk01，指令 #1234）。'

const LOGS = [
  {
    id: 4, type: 'system', actor_name: 'agent-upgrade', action: '节点 agent 升级失败',
    method: 'CLI', path: 'node#1', status: 500, error: LONG_ERR, ip: null,
    created_at: '2026-11-07T02:00:00.000000Z',
  },
  {
    id: 3, type: 'system', actor_name: 'reality-audit', action: 'REALITY 巡检',
    method: 'CLI', path: 'inbound#7', status: 500, error: '目标拨测失败：握手超时', ip: null,
    created_at: '2026-11-07T01:30:00.000000Z',
  },
  {
    id: 2, type: 'system', actor_name: 'reality-failover', action: 'reality-failover',
    method: 'CLI', path: 'inbound#7', status: 500, error: '主目标连续失败 3 次，已切换到备用目标', ip: null,
    created_at: '2026-11-07T01:00:00.000000Z',
  },
  {
    id: 1, type: 'admin', actor_name: 'admin', action: '导出备份',
    method: 'POST', path: '/admin-api/backup/export', status: 200, error: null, ip: '10.0.0.2',
    created_at: '2026-11-07T00:00:00.000000Z',
  },
]

beforeEach(() => {
  vi.clearAllMocks()
  // 模拟后端 auditLogs：search 按 action/路径/操作者/报错做 LIKE（system_sqlstore.go OperationLogPage）
  adminApi.auditLogs = vi.fn((params = {}) => {
    const list = params.search
      ? LOGS.filter((l) => String(l.action).includes(params.search))
      : params.type
        ? LOGS.filter((l) => l.type === params.type)
        : LOGS.slice()
    return Promise.resolve(
      Object.assign(list, {
        pagination: { current_page: 1, last_page: 1, total: list.length, per_page: 50 },
      }),
    )
  })
})

const mountPage = async () => {
  const wrapper = mount(AuditLogs, { attachTo: document.body })
  await flushPromises()
  return wrapper
}

const lastParams = () => adminApi.auditLogs.mock.calls.at(-1)[0]

const rowOf = (wrapper, text) => wrapper.findAll('tbody tr').find((tr) => tr.text().includes(text))

describe('AuditLogs.vue — 筛选参数映射', () => {
  it('默认不带任何筛选参数，全量 4 行', async () => {
    const wrapper = await mountPage()
    expect(lastParams().type).toBeUndefined()
    expect(lastParams().search).toBeUndefined()
    expect(wrapper.findAll('tbody tr')).toHaveLength(4)
  })

  it('类型选「系统」→ 请求带 type=system，不误加 search', async () => {
    const wrapper = await mountPage()

    wrapper.vm.typeFilter = 'system'
    await flushPromises()

    expect(lastParams()).toMatchObject({ type: 'system' })
    expect(lastParams().search).toBeUndefined()
    expect(wrapper.findAll('tbody tr')).toHaveLength(3)
  })

  it('搜索词走 search 参数（去首尾空格，350ms 防抖后生效）', async () => {
    const wrapper = await mountPage()

    wrapper.vm.searchQuery = '  REALITY  '
    await new Promise((r) => setTimeout(r, 450))
    await flushPromises()

    expect(lastParams()).toMatchObject({ search: 'REALITY' })
    // 模拟后端按 action LIKE（区分大小写）：只命中「REALITY 巡检」一行
    expect(wrapper.findAll('tbody tr')).toHaveLength(1)
    expect(wrapper.find('tbody tr').text()).toContain('REALITY 巡检')
  })
})

describe('AuditLogs.vue — error 折叠展开', () => {
  it('error 默认截断到 80 字，点「展开」看全文，再点「收起」', async () => {
    const wrapper = await mountPage()
    const cell = rowOf(wrapper, '节点 agent 升级失败').find('.al-err-cell')

    expect(cell.find('.ex-text').text()).toBe(`${LONG_ERR.slice(0, 80)}…`)
    expect(cell.find('.ex-btn').text()).toBe('展开')

    await cell.find('.ex-btn').trigger('click')
    expect(cell.find('.ex-text').text()).toBe(LONG_ERR)
    expect(cell.find('.ex-btn').text()).toBe('收起')

    await cell.find('.ex-btn').trigger('click')
    expect(cell.find('.ex-text').text()).toBe(`${LONG_ERR.slice(0, 80)}…`)
  })

  it('短报错不截断、不给展开按钮；没有报错显示占位符', async () => {
    const wrapper = await mountPage()

    const shortCell = rowOf(wrapper, 'REALITY 巡检').find('.al-err-cell')
    expect(shortCell.find('.ex-text').text()).toBe('目标拨测失败：握手超时')
    expect(shortCell.find('.ex-btn').exists()).toBe(false)

    const emptyCell = rowOf(wrapper, '导出备份').find('.al-err-cell')
    expect(emptyCell.text()).toBe('—')
  })
})

/**
 * 地区功能-13：类型筛选新增「节点迁移 / 模板同步」。
 *
 * 后端 operation_logs.type 是精确匹配（system_sqlstore.go OperationLogPage 的 type = ?），
 * 所以这两个选项的 value 必须原样带到请求里 —— 拼错一个字就是永远空列表。
 */
describe('AuditLogs.vue — 地区功能的两个新类型', () => {
  it('类型下拉里有「节点迁移 / 模板同步」，值分别是 node_migration / template_sync', async () => {
    const wrapper = await mountPage()
    const opts = wrapper.vm.typeOptions

    expect(opts).toContainEqual({ label: '节点迁移', value: 'node_migration' })
    expect(opts).toContainEqual({ label: '模板同步', value: 'template_sync' })
    // 原有的四个选项不能被顶掉
    expect(opts.map((o) => o.value)).toEqual(['', 'admin', 'user', 'system', 'node_migration', 'template_sync'])
  })

  it('选中「节点迁移」→ 请求带 type=node_migration，不误加 search', async () => {
    const wrapper = await mountPage()

    wrapper.vm.typeFilter = 'node_migration'
    await flushPromises()

    expect(lastParams()).toMatchObject({ type: 'node_migration' })
    expect(lastParams().search).toBeUndefined()
  })

  it('列表里出现这两种 type 时，类型角标写中文而不是原始值', async () => {
    adminApi.auditLogs = vi.fn(() =>
      Promise.resolve(Object.assign([
        {
          id: 9, type: 'node_migration', actor_name: 'admin', action: '节点迁移 用户 12 港A→港B',
          method: 'POST', path: '/admin-api/nodes/2/migrate', status: 200, error: null, ip: '10.0.0.1',
          created_at: '2026-11-07T03:00:00.000000Z',
        },
      ], { pagination: { current_page: 1, last_page: 1, total: 1, per_page: 50 } })),
    )
    const wrapper = await mountPage()

    const row = wrapper.find('tbody tr')
    expect(row.text()).toContain('节点迁移')
    expect(row.text()).not.toContain('node_migration')
    expect(wrapper.vm.typeText('template_sync')).toBe('模板同步')
  })
})
