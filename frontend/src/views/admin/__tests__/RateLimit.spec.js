import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 安全 · 限流规则页（Issue #187 限流参数减负：42 → 8）。
 *
 * 守四件事：
 *  1. 4 张卡片都渲染出来，8 个参数键齐全（无开关 —— 开关已随旧参数一起收敛）；
 *  2. 后端值回填（缺省展示默认值）；
 *  3. 保存提交的是一份「全部键都是 1~1000000 整数串」的对象；
 *     非法值（0 / 空 / 超上限）前端就拦下，不发请求；
 *  4. 量纲统一是「分钟 / 小时」，界面不出现「每秒」。
 */

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))
vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ default: { template: '<div />' }, useToast: () => toast }))

import RateLimit from '@/views/admin/RateLimit.vue'

const GROUP_KEYS = ['global', 'probe', 'login', 'register']

// 全部 8 个键（顺序无关）
const ALL_KEYS = [
  'rate_ip_per_minute',
  'rate_ban_minutes',
  'rate_ban_hours',
  'rate_probe_per_minute',
  'rate_probe_ban_minutes',
  'rate_login_max_attempts',
  'rate_login_lock_seconds',
  'rate_register_ip_hourly',
].sort()

const mountPage = async (server = {}) => {
  adminApi.getRateLimits = vi.fn(() => Promise.resolve(server))
  const wrapper = mount(RateLimit)
  await flushPromises()
  return wrapper
}

const inputByKey = (wrapper, key) => wrapper.find(`[data-test="input-${key}"]`)

beforeEach(() => {
  vi.clearAllMocks()
  adminApi.saveRateLimits = vi.fn(() => Promise.resolve({}))
})

describe('RateLimit.vue — 渲染', () => {
  it('渲染 4 张卡片、8 个输入框，没有开关', async () => {
    const wrapper = await mountPage({})
    const cards = wrapper.findAll('[data-group]')
    expect(cards).toHaveLength(4)
    expect(cards.map((c) => c.attributes('data-group'))).toEqual(GROUP_KEYS)
    for (const key of ALL_KEYS) {
      expect(inputByKey(wrapper, key).exists(), key).toBe(true)
    }
    expect(wrapper.find('[data-test^="toggle-"]').exists()).toBe(false)
    expect(Number(wrapper.find('.rl-groups').attributes('data-keys'))).toBe(8)
    wrapper.unmount()
  })

  it('后端值回填：缺省时展示默认值', async () => {
    const wrapper = await mountPage({ rate_ip_per_minute: '200', rate_login_max_attempts: '8' })
    expect(inputByKey(wrapper, 'rate_ip_per_minute').element.value).toBe('200')
    expect(inputByKey(wrapper, 'rate_login_max_attempts').element.value).toBe('8')
    // 未配置的走默认值
    expect(inputByKey(wrapper, 'rate_ban_minutes').element.value).toBe('5')
    expect(inputByKey(wrapper, 'rate_ban_hours').element.value).toBe('24')
    expect(inputByKey(wrapper, 'rate_probe_per_minute').element.value).toBe('8')
    expect(inputByKey(wrapper, 'rate_probe_ban_minutes').element.value).toBe('10')
    expect(inputByKey(wrapper, 'rate_login_lock_seconds').element.value).toBe('300')
    expect(inputByKey(wrapper, 'rate_register_ip_hourly').element.value).toBe('10')
    wrapper.unmount()
  })

  it('界面文案不出现「每秒」量纲', async () => {
    const wrapper = await mountPage({})
    expect(wrapper.text()).not.toContain('每秒')
    expect(wrapper.text()).not.toContain('/秒')
    wrapper.unmount()
  })
})

describe('RateLimit.vue — 保存', () => {
  it('保存提交全部 8 键，值为整数串', async () => {
    const wrapper = await mountPage({})
    const btn = wrapper.findAll('button').find((b) => b.text().includes('保存'))
    await btn.trigger('click')
    await flushPromises()

    expect(adminApi.saveRateLimits).toHaveBeenCalledTimes(1)
    const payload = adminApi.saveRateLimits.mock.calls[0][0]
    expect(Object.keys(payload).sort()).toEqual(ALL_KEYS)
    expect(payload.rate_ip_per_minute).toBe('60')
    expect(payload.rate_ban_minutes).toBe('5')
    expect(payload.rate_ban_hours).toBe('24')
    expect(payload.rate_probe_per_minute).toBe('8')
    expect(payload.rate_probe_ban_minutes).toBe('10')
    for (const [k, v] of Object.entries(payload)) {
      expect(v, k).toMatch(/^\d+$/)
    }
    expect(toast.success).toHaveBeenCalled()
    wrapper.unmount()
  })

  it('参数为 0 就地拦下，不发请求', async () => {
    const wrapper = await mountPage({})
    await inputByKey(wrapper, 'rate_ip_per_minute').setValue('0')
    const btn = wrapper.findAll('button').find((b) => b.text().includes('保存'))
    await btn.trigger('click')
    await flushPromises()
    expect(adminApi.saveRateLimits).not.toHaveBeenCalled()
    expect(toast.error).toHaveBeenCalled()
    wrapper.unmount()
  })

  it('参数为空就地拦下，不发请求', async () => {
    const wrapper = await mountPage({})
    await inputByKey(wrapper, 'rate_ip_per_minute').setValue('')
    const btn = wrapper.findAll('button').find((b) => b.text().includes('保存'))
    await btn.trigger('click')
    await flushPromises()
    expect(adminApi.saveRateLimits).not.toHaveBeenCalled()
    expect(toast.error).toHaveBeenCalled()
    wrapper.unmount()
  })

  it('非法字符被剔掉（-1a2 → 12）', async () => {
    const wrapper = await mountPage({})
    await inputByKey(wrapper, 'rate_ip_per_minute').setValue('-1a2')
    expect(inputByKey(wrapper, 'rate_ip_per_minute').element.value).toBe('12')
    wrapper.unmount()
  })
})
