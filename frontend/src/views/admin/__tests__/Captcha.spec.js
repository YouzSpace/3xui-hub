import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'

/**
 * 人机验证设置页（T3）：6 个入口开关。
 *
 * 守三件事：
 *  1. 6 个入口开关都渲染；后端值回填成 checked；
 *  2. 没选服务商时开关 disabled（开关单独存在没有意义）；
 *  3. 保存提交的是 '1'/'0' 字符串（后端 validator 只收这两个值），
 *     且每次提交都带齐 6 个键。
 */

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))
vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({
  default: { template: '<div />' },
  useToast: () => toast,
}))

import Captcha from '@/views/admin/Captcha.vue'

const SCOPE_KEYS = [
  'captcha_on_register',
  'captcha_on_send_code',
  'captcha_on_user_email_login',
  'captcha_on_user_token_login',
  'captcha_on_forgot_password',
  'captcha_on_admin_login',
]

const mountPage = async (server = {}) => {
  adminApi.getCaptcha = vi.fn(() => Promise.resolve(server))
  const router = createRouter({ history: createMemoryHistory(), routes: [] })
  const wrapper = mount(Captcha, { global: { plugins: [router] } })
  await flushPromises()
  return wrapper
}

beforeEach(() => {
  vi.clearAllMocks()
  setActivePinia(createPinia())
  adminApi.saveCaptcha = vi.fn(() => Promise.resolve({}))
})

describe('Captcha.vue — 入口开关', () => {
  it('渲染 6 个入口开关', async () => {
    const wrapper = await mountPage({ captcha_provider: 'altcha' })
    expect(wrapper.find('[data-test="captcha-scopes"]').exists()).toBe(true)
    for (const key of SCOPE_KEYS) {
      expect(wrapper.find(`[data-test="scope-${key}"]`).exists()).toBe(true)
    }
    wrapper.unmount()
  })

  it('后端值回填：只有值为 1 的开关是勾选状态', async () => {
    const wrapper = await mountPage({
      captcha_provider: 'altcha',
      captcha_on_register: '1',
      captcha_on_admin_login: '0',
    })
    expect(wrapper.find('[data-test="scope-captcha_on_register"]').element.checked).toBe(true)
    expect(wrapper.find('[data-test="scope-captcha_on_admin_login"]').element.checked).toBe(false)
    wrapper.unmount()
  })

  it('未选服务商时开关全部 disabled', async () => {
    const wrapper = await mountPage({ captcha_provider: '' })
    for (const key of SCOPE_KEYS) {
      expect(wrapper.find(`[data-test="scope-${key}"]`).element.disabled).toBe(true)
    }
    wrapper.unmount()
  })

  it('保存提交 6 个开关的 1/0 字符串，且勾选状态被读对', async () => {
    const wrapper = await mountPage({
      captcha_provider: 'altcha',
      altcha_hmac_key: 'plain',
      captcha_on_register: '0',
      captcha_on_admin_login: '1',
    })
    // 通过 UI 把注册口打开
    await wrapper.find('[data-test="scope-captcha_on_register"]').setValue(true)
    await wrapper.find('.cap-head button').trigger('click')
    await flushPromises()

    expect(adminApi.saveCaptcha).toHaveBeenCalledTimes(1)
    const payload = adminApi.saveCaptcha.mock.calls[0][0]
    for (const key of SCOPE_KEYS) {
      expect(payload[key] === '1' || payload[key] === '0').toBe(true)
    }
    expect(payload.captcha_on_register).toBe('1')
    expect(payload.captcha_on_admin_login).toBe('1')
    expect(payload.captcha_on_send_code).toBe('0')
    wrapper.unmount()
  })
})
