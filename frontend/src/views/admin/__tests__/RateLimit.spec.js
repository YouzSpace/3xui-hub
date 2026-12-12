import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 安全 · 限流规则页。
 *
 * 守四件事：
 *  1. 9 组卡片都渲染出来，开关 + 参数键齐全，且「全站防护」排第一；
 *  2. 开关关闭时该组参数输入框 disabled（值保留，重新打开不用重填）；
 *  3. 保存提交的是一份「全部键都是 '0'/'1' 或 0~1000000 整数串」的对象
 *     （rate_preset 例外：三档英文名或空串）；
 *     非法值前端就拦下，不发请求；
 *  4. 选模板后提交 rate_preset，手改数值则回落到「自定义」。
 */

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))
vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ default: { template: '<div />' }, useToast: () => toast }))

import RateLimit from '@/views/admin/RateLimit.vue'
import Select from '@/components/ui/Select.vue'

// 「全站防护」已移到首位
const GROUP_KEYS = ['global', 'login', 'token', 'register', 'verify', 'payment_notify', 'payment_ops', 'sub_reset', 'admin_login']

const mountPage = async (server = {}) => {
  adminApi.getRateLimits = vi.fn(() => Promise.resolve(server))
  const wrapper = mount(RateLimit)
  await flushPromises()
  return wrapper
}

const inputByKey = (wrapper, key) => wrapper.find(`[data-test="input-${key}"]`)
const presetSelect = (wrapper) => wrapper.find('[data-test="preset-global"]')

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
    // 全量键数：9 个组开关 + 取挑战子开关 1 个 + 模板 1 个 + 21 个参数键
    expect(Number(wrapper.find('.rl-groups').attributes('data-keys'))).toBe(32)
    wrapper.unmount()
  })

  it('全站防护排第一，组内有模板下拉与三个新参数，不再有 rps/burst', async () => {
    const wrapper = await mountPage({})
    expect(wrapper.findAll('[data-group]')[0].attributes('data-group')).toBe('global')
    expect(wrapper.find('[data-group="global"]').text()).toContain('全站防护')
    expect(presetSelect(wrapper).exists()).toBe(true)
    expect(inputByKey(wrapper, 'rate_ip_per_minute').exists()).toBe(true)
    expect(inputByKey(wrapper, 'rate_ban_minutes').exists()).toBe(true)
    expect(inputByKey(wrapper, 'rate_probe_per_minute').exists()).toBe(true)
    expect(inputByKey(wrapper, 'rate_global_rps').exists()).toBe(false)
    expect(inputByKey(wrapper, 'rate_global_burst').exists()).toBe(false)
    wrapper.unmount()
  })

  it('页面顶部有模板说明', async () => {
    const wrapper = await mountPage({})
    expect(wrapper.find('.rl-note').text()).toContain('防护强度用模板一键设置')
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
    expect(payload.rate_ip_per_minute).toBe('300')
    expect(payload.rate_ban_minutes).toBe('30')
    expect(payload.rate_probe_per_minute).toBe('20')
    expect(payload.rate_preset).toBe('')
    for (const [k, v] of Object.entries(payload)) {
      expect(typeof v, k).toBe('string')
      if (k === 'rate_preset') expect(['', 'loose', 'standard', 'strict']).toContain(v)
      else if (k.endsWith('_enabled')) expect(['0', '1']).toContain(v)
      else expect(v).toMatch(/^\d+$/)
    }
    expect(toast.success).toHaveBeenCalled()
    wrapper.unmount()
  })

  it('选标准档后提交 rate_preset=standard，并用返回值回填表单', async () => {
    const wrapper = await mountPage({})
    adminApi.saveRateLimits = vi.fn(() =>
      Promise.resolve({
        rate_preset: 'standard',
        rate_ip_per_minute: '300',
        rate_ban_minutes: '30',
        rate_probe_per_minute: '20',
      }),
    )

    // 通过 Select 的 v-model 选中「标准」档
    wrapper.findComponent(Select).vm.$emit('update:modelValue', 'standard')
    await flushPromises()

    const btn = wrapper.findAll('button').find((b) => b.text().includes('保存'))
    await btn.trigger('click')
    await flushPromises()

    expect(adminApi.saveRateLimits).toHaveBeenCalledTimes(1)
    const payload = adminApi.saveRateLimits.mock.calls[0][0]
    expect(payload.rate_preset).toBe('standard')
    // 保存成功后按后端返回的全量回填
    expect(inputByKey(wrapper, 'rate_ip_per_minute').element.value).toBe('300')
    expect(inputByKey(wrapper, 'rate_ban_minutes').element.value).toBe('30')
    wrapper.unmount()
  })

  it('手改模板组数值后模板回落自定义', async () => {
    const wrapper = await mountPage({ rate_preset: 'standard' })
    await inputByKey(wrapper, 'rate_ip_per_minute').setValue('500')
    await flushPromises()

    const btn = wrapper.findAll('button').find((b) => b.text().includes('保存'))
    await btn.trigger('click')
    await flushPromises()

    const payload = adminApi.saveRateLimits.mock.calls[0][0]
    expect(payload.rate_ip_per_minute).toBe('500')
    expect(payload.rate_preset).toBe('')
    wrapper.unmount()
  })

  it('参数非法（超上限）就地拦下，不发请求', async () => {
    const wrapper = await mountPage({ rate_ip_per_minute: '9999999' })
    const btn = wrapper.findAll('button').find((b) => b.text().includes('保存'))
    await btn.trigger('click')
    await flushPromises()

    expect(adminApi.saveRateLimits).not.toHaveBeenCalled()
    expect(toast.error).toHaveBeenCalled()
    wrapper.unmount()
  })

  it('参数为空就地拦下，不发请求', async () => {
    const wrapper = await mountPage({})
    const input = inputByKey(wrapper, 'rate_probe_per_minute')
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
    const input = inputByKey(wrapper, 'rate_ip_per_minute')
    await input.setValue('-1a2')
    await flushPromises()
    expect(inputByKey(wrapper, 'rate_ip_per_minute').element.value).toBe('12')
    wrapper.unmount()
  })
})
