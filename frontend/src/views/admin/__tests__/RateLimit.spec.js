import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 安全 · 限流规则页（Issue #187 限流参数减负：42 → 4）。
 *
 * 守三件事：
 *  1. 3 张卡片都渲染出来，4 个参数键齐全（无开关 —— 开关已随旧参数一起收敛）；
 *  2. 后端值回填（缺省展示默认值）；
 *  3. 保存提交的是一份「全部键都是 1~1000000 整数串」的对象；
 *     非法值（0 / 空 / 超上限）前端就拦下，不发请求。
 */

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))
vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ default: { template: '<div />' }, useToast: () => toast }))

import RateLimit from '@/views/admin/RateLimit.vue'

const GROUP_KEYS = ['global', 'login', 'register']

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
  it('渲染 3 张卡片、5 个输入框，没有开关', async () => {
    const wrapper = await mountPage({})
    const cards = wrapper.findAll('[data-group]')
    expect(cards).toHaveLength(3)
    expect(cards.map((c) => c.attributes('data-group'))).toEqual(GROUP_KEYS)
    for (const key of [
      'rate_ip_per_minute',
      'rate_probe_per_minute',
      'rate_login_max_attempts',
      'rate_login_lock_seconds',
      'rate_register_ip_hourly',
    ]) {
      expect(inputByKey(wrapper, key).exists()).toBe(true)
    }
    expect(wrapper.find('[data-test^="toggle-"]').exists()).toBe(false)
    // 全量键数：5
    expect(Number(wrapper.find('.rl-groups').attributes('data-keys'))).toBe(5)
    wrapper.unmount()
  })

  it('后端值回填：缺省时展示默认值', async () => {
    const wrapper = await mountPage({ rate_ip_per_minute: '200', rate_login_max_attempts: '8' })
    expect(inputByKey(wrapper, 'rate_ip_per_minute').element.value).toBe('200')
    expect(inputByKey(wrapper, 'rate_login_max_attempts').element.value).toBe('8')
    expect(inputByKey(wrapper, 'rate_probe_per_minute').element.value).toBe('8')
    expect(inputByKey(wrapper, 'rate_login_lock_seconds').element.value).toBe('300')
    expect(inputByKey(wrapper, 'rate_register_ip_hourly').element.value).toBe('10')
    wrapper.unmount()
  })
})

describe('RateLimit.vue — 保存', () => {
  it('保存提交全部 5 键，值为整数串', async () => {
    const wrapper = await mountPage({})
    const btn = wrapper.findAll('button').find((b) => b.text().includes('保存'))
    await btn.trigger('click')
    await flushPromises()

    expect(adminApi.saveRateLimits).toHaveBeenCalledTimes(1)
    const payload = adminApi.saveRateLimits.mock.calls[0][0]
    expect(Object.keys(payload).sort()).toEqual([
      'rate_ip_per_minute',
      'rate_login_lock_seconds',
      'rate_login_max_attempts',
      'rate_probe_per_minute',
      'rate_register_ip_hourly',
    ])
    expect(payload.rate_ip_per_minute).toBe('60')
    expect(payload.rate_probe_per_minute).toBe('8')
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

  it('输入阶段剔除非数字字符', async () => {
    const wrapper = await mountPage({})
    await inputByKey(wrapper, 'rate_ip_per_minute').setValue('-1a2')
    await flushPromises()
    expect(inputByKey(wrapper, 'rate_ip_per_minute').element.value).toBe('12')
    wrapper.unmount()
  })
})
