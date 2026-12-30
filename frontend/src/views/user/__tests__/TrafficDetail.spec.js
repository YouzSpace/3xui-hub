import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

const { userApi } = vi.hoisted(() => ({
  userApi: { trafficHistory: vi.fn() },
}))
vi.mock('@/api/user', () => ({ userApi }))

import TrafficDetail from '@/views/user/TrafficDetail.vue'

const GIB = 1024 ** 3
const toGB = (bytes) => (bytes / GIB).toFixed(1)

const DAILY = Array.from({ length: 30 }, (_, index) => {
  const day = index + 1
  const gb = day === 28 ? 29 : day === 30 ? 20 : 10 + (day % 5)
  return {
    date: `2026-12-${String(day).padStart(2, '0')}`,
    weighted_bytes: Math.round(gb * GIB),
    up_bytes: Math.round(gb * 0.2 * GIB),
    down_bytes: Math.round(gb * 0.8 * GIB),
  }
})
const TOTAL_WEIGHTED = DAILY.reduce((sum, day) => sum + day.weighted_bytes, 0)
const TOTAL_UP = DAILY.reduce((sum, day) => sum + day.up_bytes, 0)
const COMPLETED_AVG = DAILY.slice(0, -1).reduce((sum, day) => sum + day.weighted_bytes, 0) / 29
const PEAK = DAILY.reduce((best, day) => (day.weighted_bytes > best.weighted_bytes ? day : best), DAILY[0])
const NODE_A = Math.round(TOTAL_WEIGHTED * 0.6)
const NODE_B = TOTAL_WEIGHTED - NODE_A

const PAYLOAD = {
  timezone: 'Asia/Shanghai',
  utc_offset: '+08:00',
  generated_at: '2026-12-30T04:00:00Z',
  range: { from: '2026-12-01', to: '2026-12-30' },
  data_start: '2026-12-01',
  daily: DAILY,
  nodes: [
    { id: 1, name: 'HK-01', up_bytes: NODE_A / 5, down_bytes: (NODE_A * 4) / 5, weighted_bytes: NODE_A, share: 0.6, deleted: false },
    { id: 2, name: 'JP-01', up_bytes: NODE_B / 5, down_bytes: (NODE_B * 4) / 5, weighted_bytes: NODE_B, share: 0.4, deleted: true },
  ],
  totals: { up_bytes: TOTAL_UP, down_bytes: TOTAL_WEIGHTED - TOTAL_UP, weighted_bytes: TOTAL_WEIGHTED },
  cycle: { kind: 'period', used_bytes: Math.round(389.4 * GIB), limit_bytes: 1000 * GIB, reset_at: '2026-12-30T16:00:00Z' },
}

let frames = []
let nextFrameId = 0

function stepFrame() {
  const queued = frames
  frames = []
  for (const item of queued) item.callback(performance.now())
  return flushPromises()
}

beforeEach(() => {
  frames = []
  nextFrameId = 0
  vi.stubGlobal('requestAnimationFrame', (callback) => {
    nextFrameId += 1
    frames.push({ id: nextFrameId, callback })
    return nextFrameId
  })
  vi.stubGlobal('cancelAnimationFrame', (id) => {
    frames = frames.filter((item) => item.id !== id)
  })
  userApi.trafficHistory.mockReset()
  userApi.trafficHistory.mockResolvedValue(PAYLOAD)
})

afterEach(() => {
  vi.unstubAllGlobals()
  document.body.innerHTML = ''
})

describe('TrafficDetail.vue — 懒加载与分帧渲染', () => {
  it('模块导入/挂载前不请求，挂载后先骨架、数据回来先柱图、第二帧才渲染排行与套餐周期', async () => {
    expect(userApi.trafficHistory).not.toHaveBeenCalled()
    const wrapper = mount(TrafficDetail)
    expect(userApi.trafficHistory).toHaveBeenCalledTimes(1)
    expect(wrapper.find('.td-skeleton-layout').exists()).toBe(true)
    expect(wrapper.find('.td-overview').exists()).toBe(false)

    await flushPromises()
    expect(wrapper.find('.td-skeleton-layout').exists()).toBe(false)
    expect(wrapper.find('.td-overview').exists()).toBe(true)
    expect(wrapper.findAll('.td-bar')).toHaveLength(30)
    expect(wrapper.find('.td-lower-grid').exists()).toBe(false)

    await stepFrame()
    expect(wrapper.find('.td-lower-grid').exists()).toBe(false)
    await stepFrame()
    expect(wrapper.find('.td-lower-grid').exists()).toBe(true)
    expect(wrapper.find('.td-ranking').text()).toContain('HK-01')
    expect(wrapper.find('.td-cycle').text()).toContain('套餐周期')
    wrapper.unmount()
  })

  it('加载失败展示真实错误，点重新加载会重新请求并渲染', async () => {
    userApi.trafficHistory.mockRejectedValueOnce({ message: '网络开小差了' })
    const wrapper = mount(TrafficDetail)
    await flushPromises()
    expect(wrapper.find('.td-state-card').exists()).toBe(true)
    expect(wrapper.find('.td-state-card').text()).toContain('网络开小差了')
    expect(wrapper.findAll('.td-bar')).toHaveLength(0)

    await wrapper.find('.td-primary-btn').trigger('click')
    await flushPromises()
    expect(userApi.trafficHistory).toHaveBeenCalledTimes(2)
    expect(wrapper.find('.td-state-card').exists()).toBe(false)
    expect(wrapper.findAll('.td-bar')).toHaveLength(30)
    wrapper.unmount()
  })
})

describe('TrafficDetail.vue — 数据口径与渲染', () => {
  it('30 根柱子、柱顶数值不带单位、日期 12/2 格式、汇总/日均/最高/今天口径正确', async () => {
    const wrapper = mount(TrafficDetail)
    await flushPromises()

    const bars = wrapper.findAll('.td-bar')
    expect(bars).toHaveLength(30)
    const values = wrapper.findAll('.td-bar-value')
    expect(values).toHaveLength(30)
    for (const value of values) {
      expect(value.text()).toMatch(/^\d+\.\d$/)
      expect(value.text()).not.toContain('GB')
    }
    const dates = wrapper.findAll('.td-date')
    expect(dates).toHaveLength(30)
    expect(dates[0].text()).toBe('12/1')
    expect(dates[1].text()).toBe('12/2')
    expect(dates[29].text()).toBe('12/30')
    expect(wrapper.text()).toContain('单位 GB')
    expect(wrapper.text()).toContain('北京时间 UTC+8')

    expect(wrapper.find('.td-summary-total strong').text()).toBe(`${toGB(TOTAL_WEIGHTED)}GB`)
    expect(wrapper.find('.td-summary-kicker .td-tz-chip').text()).toBe('12/1 — 12/30')

    const metricValues = wrapper.findAll('.td-metric-value').map((item) => item.text())
    expect(metricValues[0]).toBe(`${toGB(COMPLETED_AVG)} GB`)
    expect(metricValues[1]).toBe(`${toGB(PEAK.weighted_bytes)} GB`)
    expect(metricValues[2]).toBe('20.0 GB')
    const metricNotes = wrapper.findAll('.td-metric-note').map((item) => item.text())
    expect(metricNotes[0]).toBe('12/1 至 12/29')
    expect(metricNotes[1]).toBe('12/28')
    expect(metricNotes[2]).toBe('截至当前')

    expect(wrapper.find('.td-day-detail-date').text()).toBe('12/30')
    expect(wrapper.find('.td-today-tag').text()).toBe('今天 · 截至当前')
    expect(wrapper.find('.td-day-detail-total').text()).toBe('计费 20.0 GB')
    expect(wrapper.find('.td-day-detail-split').text()).toContain('上行 4.0 GB')
    expect(wrapper.find('.td-day-detail-split').text()).toContain('下行 16.0 GB')
    expect(wrapper.find('.td-chart-footnote').text()).toContain('上行 / 下行是原始方向流量，未乘节点倍率')
    expect(wrapper.find('.td-chart-footnote').text()).toContain('完整日均只计算已经结束的日期')
    wrapper.unmount()
  })

  it('hover 不切日期；click 与 focus-visible 才切换当日详情', async () => {
    const wrapper = mount(TrafficDetail)
    await flushPromises()
    const bars = wrapper.findAll('.td-bar')

    await bars[1].trigger('mouseenter')
    expect(wrapper.find('.td-day-detail-date').text()).toBe('12/30')

    await bars[1].trigger('click')
    expect(wrapper.find('.td-day-detail-date').text()).toBe('12/2')
    expect(wrapper.find('.td-today-tag').exists()).toBe(false)
    expect(wrapper.find('.td-day-detail-total').text()).toBe('计费 12.0 GB')
    expect(wrapper.find('.td-day-detail-split').text()).toContain('上行 2.4 GB')
    expect(wrapper.find('.td-day-detail-split').text()).toContain('下行 9.6 GB')
    expect(bars[1].classes()).toContain('is-active')
    expect(bars[1].attributes('aria-pressed')).toBe('true')

    bars[3].element.matches = (selector) => selector === ':focus-visible'
    await bars[3].trigger('focus')
    expect(wrapper.find('.td-day-detail-date').text()).toBe('12/4')
    wrapper.unmount()
  })

  it('节点排行与套餐周期使用各自口径：已删除节点保留、周期不是 30 天合计', async () => {
    const wrapper = mount(TrafficDetail)
    await flushPromises()
    await stepFrame()
    await stepFrame()

    const ranking = wrapper.find('.td-ranking')
    expect(ranking.text()).toContain('2 个节点')
    expect(ranking.text()).toContain('JP-01')
    expect(ranking.text()).toContain('已删除 · 记录保留')
    expect(ranking.text()).toContain(`${toGB(NODE_A)} GB`)
    expect(ranking.text()).toContain('60.0%')

    const cycleText = wrapper.find('.td-cycle').text().replace(/\s+/g, ' ')
    expect(cycleText).toContain('389.4GB')
    expect(cycleText).toContain('/ 1000 GB')
    expect(cycleText).toContain('已用 38.9%')
    expect(cycleText).toContain('剩余 610.6 GB')
    expect(cycleText).toContain('下次重置：12/31')
    expect(cycleText).toContain('不是上面的近 30 天合计')
    wrapper.unmount()
  })

  it('30 天全为 0 时不出现 NaN，节点为空显示空态，套餐未设置时显示占位', async () => {
    userApi.trafficHistory.mockResolvedValueOnce({
      ...PAYLOAD,
      daily: DAILY.map((day) => ({ ...day, weighted_bytes: 0, up_bytes: 0, down_bytes: 0 })),
      nodes: [],
      totals: { up_bytes: 0, down_bytes: 0, weighted_bytes: 0 },
      cycle: { kind: 'none', used_bytes: 0, limit_bytes: 0, reset_at: null },
    })
    const wrapper = mount(TrafficDetail)
    await flushPromises()
    await stepFrame()
    await stepFrame()
    expect(wrapper.text()).not.toContain('NaN')
    expect(wrapper.find('.td-summary-total strong').text()).toBe('0.0GB')
    expect(wrapper.find('.td-empty').text()).toBe('这 30 天还没有节点流量记录。')
    expect(wrapper.find('.td-cycle').text()).toContain('暂无周期流量')
    wrapper.unmount()
  })
})
