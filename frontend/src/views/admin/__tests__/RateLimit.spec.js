import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 安全 · 限流规则页。
 *
 * 守三件事：
 *  1. 9 组卡片都渲染出来，开关 + 参数键齐全；
 *  2. 开关关闭时该组参数输入框 disabled（值保留，重新打开不用重填）；
 *  3. 保存提交的是一份「全部键都是 '0'/'1' 或 0~1000000 整数串」的对象；
 *     非法值前端就拦下，不发请求。
 */

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))
vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ default: { template: '<div />' }, useToast: () => toast }))

import RateLimit from '@/views/admin/RateLimit.vue'

const GROUP_KEYS = ['login', 'token', 'register', 'verify', 'payment_notify', 'payment_ops', 'sub_reset', 'admin_login', 'global']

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
  it('渲染 9 组卡片，每组都有关闭/开启开关', async () => {
    const wrapper = await mountPage({})
    const cards = wrapper.findAll('[data-group]')
    expect(cards).toHaveLength(9)
    expect(cards.map((c) => c.attributes('data-group'))).toEqual(GROUP_KEYS)
    for (const key of GROUP_KEYS) {
      expect(wrapper.find(`[data-test="toggle-${key}"]`).exists()).toBe(true)
    }
    // 全量键数：9 个组开关 + 取挑战子开关 1 个 + 21 个参数键
    expect(Number(wrapper.find('.rl-groups').attributes('data-keys'))).toBe(31)
    wrapper.unmount()
  })

  it('后端值回填：关闭的组显示关闭状态', async () => {
    const wrapper = await mountPage({ rate_login_enabled: '0', rate_login_max_attempts: '8' })
    expect(inputByKey(wrapper, 'rate_login_max_attempts').element.value).toBe('8')
    expect(wrapper.find('[data-test="toggle-login"]').element.checked).toBe(false)
    wrapper.unmount()
  })
})

describe('RateLimit.vue — 开关关闭时置灰', () => {
  it('关闭的组输入 disabled，其它组不受影响', async () => {
    const wrapper = await mountPage({ rate_login_enabled: '0' })
    expect(inputByKey(wrapper, 'rate_login_max_attempts').element.disabled).toBe(true)
    expect(inputByKey(wrapper, 'rate_login_lock_seconds').element.disabled).toBe(true)
    // 其它组仍可编辑
    expect(inputByKey(wrapper, 'rate_token_login_per_minute').element.disabled).toBe(false)
    wrapper.unmount()
  })

  it('重新打开开关后输入恢复可编辑，且原值保留', async () => {
    const wrapper = await mountPage({ rate_login_enabled: '0', rate_login_max_attempts: '7' })
    await wrapper.find('[data-test="toggle-login"]').setValue(true, true)
    await flushPromises()
    const el = inputByKey(wrapper, 'rate_login_max_attempts')
    expect(el.element.disabled).toBe(false)
    expect(el.element.value).toBe('7')
    wrapper.unmount()
  })
})

describe('RateLimit.vue — 保存', () => {
  it('保存提交全部键，开关为 0/1 字符串、参数为整数串', async () => {
    const wrapper = await mountPage({ rate_login_enabled: '0' })
    const btn = wrapper.findAll('button').find((b) => b.text().includes('保存'))
    await btn.trigger('click')
    await flushPromises()

    expect(adminApi.saveRateLimits).toHaveBeenCalledTimes(1)
    const payload = adminApi.saveRateLimits.mock.calls[0][0]
    expect(payload.rate_login_enabled).toBe('0')
    expect(payload.rate_token_login_enabled).toBe('1')
    expect(payload.rate_captcha_challenge_enabled).toBe('1')
    expect(payload.rate_global_max_ips).toBe('20000')
    for (const [k, v] of Object.entries(payload)) {
      expect(typeof v, k).toBe('string')
      if (k.endsWith('_enabled')) expect(['0', '1']).toContain(v)
      else expect(v).toMatch(/^\d+$/)
    }
    expect(toast.success).toHaveBeenCalled()
    wrapper.unmount()
  })

  it('参数非法（超上限）就地拦下，不发请求', async () => {
    const wrapper = await mountPage({ rate_global_rps: '9999999' })
    const btn = wrapper.findAll('button').find((b) => b.text().includes('保存'))
    await btn.trigger('click')
    await flushPromises()

    expect(adminApi.saveRateLimits).not.toHaveBeenCalled()
    expect(toast.error).toHaveBeenCalled()
    wrapper.unmount()
  })

  it('参数为空就地拦下，不发请求', async () => {
    const wrapper = await mountPage({ rate_global_burst: '' })
    const input = inputByKey(wrapper, 'rate_global_burst')
    await input.setValue('')
    const btn = wrapper.findAll('button').find((b) => b.text().includes('保存'))
    await btn.trigger('click')
    await flushPromises()

    expect(adminApi.saveRateLimits).not.toHaveBeenCalled()
    expect(toast.error).toHaveBeenCalled()
    wrapper.unmount()
  })

  it('输入阶段剔除非数字字符', async () => {
    const wrapper = await mountPage({})
    const input = inputByKey(wrapper, 'rate_global_rps')
    await input.setValue('-1a2')
    await flushPromises()
    expect(inputByKey(wrapper, 'rate_global_rps').element.value).toBe('12')
    wrapper.unmount()
  })
})
