import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import TrafficHistoryChart from '@/components/user/TrafficHistoryChart.vue'

const GIB = 1024 ** 3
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

let frames = []
let frameId = 0

function stepFrame() {
  const queued = frames
  frames = []
  for (const item of queued) item.callback(performance.now())
  return flushPromises()
}

function pointerEvent(type, props = {}) {
  const event = new Event(type, { bubbles: true, cancelable: true })
  const values = { button: 0, pointerId: 1, clientX: 0, ...props }
  for (const [key, value] of Object.entries(values)) {
    Object.defineProperty(event, key, { value, configurable: true })
  }
  return event
}

async function mountWithLayout() {
  const wrapper = mount(TrafficHistoryChart, { props: { daily: DAILY } })
  const el = wrapper.find('.td-chart-scroll').element
  const inner = wrapper.find('.td-chart-inner').element
  const track = wrapper.find('.td-chart-scrollbar-track').element
  const thumb = wrapper.find('.td-chart-scrollbar-thumb').element
    const scrollbar = wrapper.find('.td-chart-scrollbar').element
  let left = 0
  Object.defineProperty(el, 'clientWidth', { value: 300, configurable: true })
  Object.defineProperty(el, 'scrollWidth', {
    get: () => 1257 + parseFloat(inner.style.getPropertyValue('--chart-pad') || '0'),
    configurable: true,
  })
  Object.defineProperty(el, 'scrollLeft', {
    get: () => left,
    set: (value) => {
      const max = Math.max(0, el.scrollWidth - el.clientWidth)
      left = Math.min(Math.max(0, Number(value) || 0), max)
    },
    configurable: true,
  })
  el.scrollBy = vi.fn((options) => {
    el.scrollLeft += Number(options?.left || 0)
    el.dispatchEvent(new Event('scroll'))
  })
  Object.defineProperty(track, 'clientWidth', { value: 300, configurable: true })
  Object.defineProperty(thumb, 'offsetWidth', { value: 64, configurable: true })
  track.getBoundingClientRect = () => ({
    left: 0, width: 300, top: 0, height: 16, right: 300, bottom: 16, x: 0, y: 0, toJSON() {},
  })
  await flushPromises()
  await stepFrame()
  return { wrapper, el, track, thumb, scrollbar, getLeft: () => left }
}

beforeEach(() => {
  frames = []
  frameId = 0
  vi.stubGlobal('requestAnimationFrame', (callback) => {
    frameId += 1
    frames.push({ id: frameId, callback })
    return frameId
  })
  vi.stubGlobal('cancelAnimationFrame', (id) => {
    frames = frames.filter((item) => item.id !== id)
  })
})

afterEach(() => {
  vi.unstubAllGlobals()
  document.body.classList.remove('is-td-scrollbar-dragging')
  document.body.innerHTML = ''
})

describe('TrafficHistoryChart.vue — 柱图与日期详情', () => {
  it('30 根柱子数值不带单位、日期 12/2 格式，默认选中今天，hover 不改详情', async () => {
    const wrapper = mount(TrafficHistoryChart, { props: { daily: DAILY } })
    await flushPromises()
    const bars = wrapper.findAll('.td-bar')
    expect(bars).toHaveLength(30)
    expect(wrapper.findAll('.td-bar-value')[0].text()).toBe('11.0')
    expect(wrapper.findAll('.td-date')[1].text()).toBe('12/2')
    expect(wrapper.find('.td-day-detail-date').text()).toBe('12/30')
    expect(wrapper.find('.td-today-tag').exists()).toBe(true)

    await bars[4].trigger('mouseenter')
    expect(wrapper.find('.td-day-detail-date').text()).toBe('12/30')

    await bars[4].trigger('click')
    expect(wrapper.find('.td-day-detail-date').text()).toBe('12/5')
    expect(wrapper.find('.td-today-tag').exists()).toBe(false)
    expect(bars[4].attributes('aria-pressed')).toBe('true')
    wrapper.unmount()
  })

  it('柱顶只写数值，单位在标题/说明中统一标注为 GB', async () => {
    const wrapper = mount(TrafficHistoryChart, { props: { daily: DAILY } })
    await flushPromises()
    expect(wrapper.text()).toContain('单位 GB')
    expect(wrapper.text()).toContain('单位：GB')
    for (const value of wrapper.findAll('.td-bar-value')) {
      expect(value.text()).not.toContain('GB')
    }
    wrapper.unmount()
  })
})

describe('TrafficHistoryChart.vue — 桌面自定义滚动条', () => {
  it('初始对齐最右、结尾补 9px 空白的整柱边界，滑块/箭头/键盘/滚轮都能滚动', async () => {
    const { wrapper, el, scrollbar } = await mountWithLayout()
    expect(wrapper.find('.td-chart-inner').element.style.getPropertyValue('--chart-pad')).toBe('9px')
    expect(el.scrollLeft).toBe(966)
    expect(scrollbar.getAttribute('aria-valuenow')).toBe('100')

    const navButtons = wrapper.findAll('.td-chart-nav')
    expect(navButtons[0].attributes('disabled')).toBeUndefined()
    expect(navButtons[1].attributes('disabled')).toBeDefined()

    await navButtons[0].trigger('click')
    expect(el.scrollBy).toHaveBeenCalledWith({ left: -252, behavior: 'smooth' })
    expect(el.scrollLeft).toBe(714)
    expect(scrollbar.getAttribute('aria-valuenow')).toBe('74')
    expect(navButtons[1].attributes('disabled')).toBeUndefined()

    const pressKey = (key) => {
      scrollbar.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true }))
    }
    pressKey('ArrowLeft')
    await flushPromises()
    expect(el.scrollLeft).toBe(672)
    pressKey('Home')
    await flushPromises()
    expect(el.scrollLeft).toBe(0)
    expect(scrollbar.getAttribute('aria-valuenow')).toBe('0')
    pressKey('End')
    await flushPromises()
    expect(el.scrollLeft).toBe(966)

    const wheel = new WheelEvent('wheel', { deltaY: -120, bubbles: true, cancelable: true })
    el.dispatchEvent(wheel)
    expect(wheel.defaultPrevented).toBe(true)
    expect(el.scrollLeft).toBe(846)

    pressKey('Home')
    await flushPromises()
    const edgeWheel = new WheelEvent('wheel', { deltaY: -120, bubbles: true, cancelable: true })
    el.dispatchEvent(edgeWheel)
    expect(edgeWheel.defaultPrevented).toBe(false)
    expect(el.scrollLeft).toBe(0)
    wrapper.unmount()
  })

  it('轨道点击定位；只有滑块能拖动，拖动时普通箭头、结束后恢复', async () => {
    const { wrapper, el, track, thumb, getLeft } = await mountWithLayout()
    expect(document.body.classList.contains('is-td-scrollbar-dragging')).toBe(false)

    track.dispatchEvent(pointerEvent('pointerdown', { clientX: 34 }))
    expect(getLeft()).toBe(0)
    track.dispatchEvent(pointerEvent('pointerdown', { clientX: 266 }))
    expect(getLeft()).toBe(966)

    await wrapper.find('.td-chart-scrollbar').trigger('keydown', { key: 'Home' })
    thumb.dispatchEvent(pointerEvent('pointerdown', { clientX: 100, pointerId: 7 }))
    expect(document.body.classList.contains('is-td-scrollbar-dragging')).toBe(true)
    thumb.dispatchEvent(pointerEvent('pointermove', { clientX: 160, pointerId: 7 }))
    expect(getLeft()).toBeCloseTo((60 / 232) * 966, 0)
    thumb.dispatchEvent(pointerEvent('pointerup', { pointerId: 7 }))
    expect(document.body.classList.contains('is-td-scrollbar-dragging')).toBe(false)
    wrapper.unmount()
  })

  it('在柱图区域按下指针不会触发拖拽滚动', async () => {
    const { wrapper, el, getLeft } = await mountWithLayout()
    await wrapper.find('.td-chart-scrollbar').trigger('keydown', { key: 'Home' })
    const bar = wrapper.find('.td-bar').element
    bar.dispatchEvent(pointerEvent('pointerdown', { clientX: 120, pointerId: 3 }))
    bar.dispatchEvent(pointerEvent('pointermove', { clientX: 240, pointerId: 3 }))
    expect(document.body.classList.contains('is-td-scrollbar-dragging')).toBe(false)
    expect(getLeft()).toBe(0)
    expect(el.style.cursor).not.toMatch(/grab|pointer/)
    wrapper.unmount()
  })
})
