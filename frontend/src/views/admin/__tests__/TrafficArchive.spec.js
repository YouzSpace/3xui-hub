import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 管理端流量记录（最近 30 天滚动历史，只读页）。
 *
 * 守三件事：
 *  1. 请求形状：默认 1/50 + 三个筛选只在填了才带上（空值不发空串）；
 *  2. 展示口径：流量按字节换算可读单位、没读到用户名/节点名的行显示「—」；
 *  3. 空态 / 失败重试：空表只留一行提示，失败显示真实原因并可重试。
 */

const { adminApi } = vi.hoisted(() => ({ adminApi: {} }))
vi.mock('@/api/admin', () => ({ adminApi }))

import TrafficArchive from '@/views/admin/TrafficArchive.vue'

const GB = 1024 ** 3

const ROWS = [
  {
    id: 4, user_id: 7, user_name: 'zhang@example.com', node_id: 30, node_name: 'HK-1',
    date: '2026-12-12', up_delta: GB, down_delta: 2 * GB, weighted_delta: 3 * GB,
    updated_at: '2026-12-12 08:00:00',
  },
  {
    id: 3, user_id: 9, user_name: null, node_id: 32, node_name: null,
    date: '2026-12-09', up_delta: 0, down_delta: 1024, weighted_delta: 1024,
    updated_at: null,
  },
]

const mountPage = async (res) => {
  adminApi.trafficHistory.mockResolvedValue(res)
  const wrapper = mount(TrafficArchive)
  await flushPromises()
  return wrapper
}

beforeEach(() => {
  adminApi.trafficHistory = vi.fn()
  vi.clearAllMocks()
})

afterEach(() => {
  document.body.innerHTML = ''
})

describe('TrafficArchive.vue', () => {
  it('页面标题与说明对齐最近 30 天流量记录', async () => {
    const wrapper = await mountPage({ items: [], total: 0, page: 1, per_page: 50 })
    expect(wrapper.find('h1').text()).toBe('流量记录')
    expect(wrapper.text()).toContain('最近 30 天')
    wrapper.unmount()
  })

  it('默认按 1/50 请求，表格展示用户/节点/日期/三列流量/更新时间', async () => {
    const wrapper = await mountPage({ items: ROWS, total: 2, page: 1, per_page: 50 })

    expect(adminApi.trafficHistory).toHaveBeenCalledWith({ page: 1, per_page: 50 })

    const rows = wrapper.findAll('tbody tr')
    expect(rows).toHaveLength(2)
    // 用户名 + ID 两行；节点名 + ID 两行
    expect(rows[0].text()).toContain('zhang@example.com')
    expect(rows[0].text()).toContain('ID 7')
    expect(rows[0].text()).toContain('HK-1')
    expect(rows[0].text()).toContain('ID 30')
    expect(rows[0].text()).toContain('2026-12-12')
    expect(rows[0].text()).toContain('1.0 GB')
    expect(rows[0].text()).toContain('2.0 GB')
    expect(rows[0].text()).toContain('3.0 GB')
    expect(rows[0].text()).toContain('2026-12-12 08:00:00')

    // 没读到用户名/节点名 → 占位符，不猜也不留空白
    expect(rows[1].text()).toContain('—')
    expect(rows[1].findAll('td')[0].text()).toContain('ID 9')
    // 0 字节是真实数据，显示 0 B 而不是占位符
    expect(rows[1].text()).toContain('0 B')

    wrapper.unmount()
  })

  it('筛选只在填了值时才发给后端，点查询回到第 1 页', async () => {
    const wrapper = await mountPage({ items: [], total: 0, page: 1, per_page: 50 })

    const inputs = wrapper.findAll('input')
    // 用户 ID / 节点 ID / 开始日期 / 结束日期
    expect(inputs.length).toBeGreaterThanOrEqual(4)
    await inputs[0].setValue('7')
    await inputs[1].setValue('30')
    await inputs[2].setValue('2026-12-01')
    await inputs[3].setValue('2026-12-12')

    const queryBtn = wrapper.findAll('button').find((b) => b.text().includes('查询'))
    await queryBtn.trigger('click')
    await flushPromises()

    expect(adminApi.trafficHistory).toHaveBeenLastCalledWith({
      page: 1,
      per_page: 50,
      user_id: '7',
      node_id: '30',
      date_from: '2026-12-01',
      date_to: '2026-12-12',
    })

    wrapper.unmount()
  })

  it('没有记录时给空态，不画空表头行', async () => {
    const wrapper = await mountPage({ items: [], total: 0, page: 1, per_page: 50 })

    expect(wrapper.findAll('tbody tr')).toHaveLength(1)
    expect(wrapper.text()).toContain('暂无流量记录')

    wrapper.unmount()
  })

  it('失败时显示真实原因，重试重新请求', async () => {
    adminApi.trafficHistory.mockRejectedValue(new Error('服务器错误'))
    const wrapper = mount(TrafficArchive)
    await flushPromises()

    expect(wrapper.text()).toContain('加载失败：服务器错误')

    adminApi.trafficHistory.mockResolvedValue({ items: ROWS, total: 2, page: 1, per_page: 50 })
    const retry = wrapper.findAll('button').find((b) => b.text().includes('重试'))
    await retry.trigger('click')
    await flushPromises()

    expect(adminApi.trafficHistory).toHaveBeenCalledTimes(2)
    expect(wrapper.findAll('tbody tr')).toHaveLength(2)

    wrapper.unmount()
  })
})
