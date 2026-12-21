import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { nextTick } from 'vue'

const { userApi, toast, router } = vi.hoisted(() => ({
  userApi: {},
  toast: {
    success: vi.fn(),
    error: vi.fn(),
    info: vi.fn(),
    warning: vi.fn(),
  },
  router: {
    replace: vi.fn(),
    push: vi.fn(),
  },
}))

vi.mock('@/api/user', () => ({ userApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ useToast: () => toast }))
vi.mock('vue-router', () => ({ useRouter: () => router }))

import Register from '@/views/user/Register.vue'
import { useAuthStore } from '@/stores/auth'
import { useSiteConfigStore } from '@/stores/siteConfig'

const mountPage = () => {
  const pinia = createPinia()
  setActivePinia(pinia)
  const siteConfig = useSiteConfigStore()
  siteConfig.config = {
    ...siteConfig.config,
    register_email_verify: true,
    captcha_provider: '',
    captcha_on_register: '0',
    captcha_on_send_code: '0',
  }
  return mount(Register, {
    global: {
      plugins: [pinia],
      stubs: {
        RouterLink: { template: '<a><slot /></a>' },
        ThemeToggle: true,
        CaptchaWidget: true,
      },
    },
  })
}

const fillForm = async (
  wrapper,
  {
    email = 'user@example.com',
    password = 'secret1',
    confirmPassword = 'secret1',
    emailCode = '123456',
  } = {},
) => {
  const inputs = wrapper.findAll('input')
  await inputs[0].setValue(email)
  await inputs[1].setValue(password)
  await inputs[2].setValue(confirmPassword)
  await inputs[3].setValue(emailCode)
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.useRealTimers()
  localStorage.clear()
  sessionStorage.clear()
  userApi.captchaUrl = vi.fn(() => '/api/captcha')
  userApi.register = vi.fn()
  userApi.sendEmailVerifyCode = vi.fn()
  userApi.me = vi.fn()
})

afterEach(() => {
  vi.useRealTimers()
})

describe('Register.vue — 注册响应与发码冷却', () => {
  it('注册成功后立即进入仪表盘，不再等待 /api/me', async () => {
    userApi.register.mockResolvedValue({
      access_token: 'access-token',
      token: 'sub-token',
      provisioning: true,
    })
    const wrapper = mountPage()
    await fillForm(wrapper)

    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(userApi.register).toHaveBeenCalledWith(
      'user@example.com',
      'secret1',
      '',
      '123456',
    )
    expect(userApi.me).not.toHaveBeenCalled()
    expect(toast.success).toHaveBeenCalledWith('注册成功')
    expect(router.replace).toHaveBeenCalledWith('/dashboard')
    expect(useAuthStore().user).toEqual({
      email: 'user@example.com',
      token: 'sub-token',
    })
    expect(useAuthStore().ready).toBe(true)
    wrapper.unmount()
  })

  it('data=null 通用响应给出中性提示并引导登录，不抛 TypeError', async () => {
    userApi.register.mockResolvedValue(null)
    const wrapper = mountPage()
    await fillForm(wrapper)

    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(toast.info).toHaveBeenCalledWith('请查收邮件，或前往登录确认账号状态')
    expect(toast.error).not.toHaveBeenCalled()
    expect(toast.success).not.toHaveBeenCalled()
    expect(router.replace).toHaveBeenCalledWith('/login')
    expect(useAuthStore().token).toBe('')
    expect(wrapper.find('.reg-btn-spinner').exists()).toBe(false)
    wrapper.unmount()
  })

  it('注册超时或网络歧义时提示优先登录，不把底层错误直接抛给用户', async () => {
    userApi.register.mockRejectedValue({
      message: 'timeout of 30000ms exceeded',
      raw: { code: 'ECONNABORTED', message: 'timeout of 30000ms exceeded' },
    })
    const wrapper = mountPage()
    await fillForm(wrapper)

    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(toast.warning).toHaveBeenCalledWith(
      '请求响应异常，账号可能已创建，请优先前往登录确认',
      6000,
    )
    expect(toast.error).not.toHaveBeenCalled()
    expect(router.replace).not.toHaveBeenCalled()
    expect(wrapper.find('.reg-btn-spinner').exists()).toBe(false)
    wrapper.unmount()
  })

  it('注册请求进行中防重入，并禁用发码按钮', async () => {
    let resolveRegister
    userApi.register.mockReturnValue(new Promise((resolve) => {
      resolveRegister = resolve
    }))
    const wrapper = mountPage()
    await fillForm(wrapper)

    await wrapper.find('form').trigger('submit')
    await nextTick()
    expect(wrapper.find('.reg-send-code-btn').attributes('disabled')).toBeDefined()

    await wrapper.find('form').trigger('submit')
    expect(userApi.register).toHaveBeenCalledTimes(1)

    resolveRegister({ access_token: 'access-token', token: 'sub-token' })
    await flushPromises()
    wrapper.unmount()
  })

  it('60 秒发码冷却按规范化邮箱持久化，刷新与重输邮箱后可恢复', async () => {
    vi.useFakeTimers()
    const now = new Date('2026-12-21T01:00:00Z')
    vi.setSystemTime(now)
    userApi.sendEmailVerifyCode.mockResolvedValue(null)
    const wrapper = mountPage()
    const emailInput = wrapper.findAll('input')[0]
    await emailInput.setValue(' User@Example.com ')

    await wrapper.find('.reg-send-code-btn').trigger('click')
    await flushPromises()

    expect(userApi.sendEmailVerifyCode).toHaveBeenCalledWith('User@Example.com', '')
    expect(wrapper.find('.reg-send-code-btn').attributes('disabled')).toBeDefined()
    expect(wrapper.find('.reg-send-code-btn').text()).toBe('重新获取')
    expect(
      sessionStorage.getItem('register_email_code_deadline:user@example.com'),
    ).toBe(String(now.getTime() + 60_000))
    wrapper.unmount()

    const restored = mountPage()
    const restoredEmail = restored.findAll('input')[0]
    await restoredEmail.setValue('user@example.com')
    await nextTick()
    expect(restored.find('.reg-send-code-btn').attributes('disabled')).toBeDefined()

    vi.advanceTimersByTime(20_000)
    await nextTick()
    expect(restored.find('.reg-send-code-btn').attributes('disabled')).toBeDefined()

    await restoredEmail.setValue('other@example.com')
    await nextTick()
    expect(restored.find('.reg-send-code-btn').attributes('disabled')).toBeUndefined()

    await restoredEmail.setValue('USER@EXAMPLE.COM')
    await nextTick()
    expect(restored.find('.reg-send-code-btn').attributes('disabled')).toBeDefined()

    vi.advanceTimersByTime(40_000)
    await nextTick()
    expect(restored.find('.reg-send-code-btn').attributes('disabled')).toBeUndefined()
    restored.unmount()
  })

  it('发码请求进行中重复点击不会重复发信', async () => {
    let resolveSend
    userApi.sendEmailVerifyCode.mockReturnValue(new Promise((resolve) => {
      resolveSend = resolve
    }))
    const wrapper = mountPage()
    await wrapper.findAll('input')[0].setValue('user@example.com')
    const button = wrapper.find('.reg-send-code-btn')

    await button.trigger('click')
    await button.trigger('click')

    expect(userApi.sendEmailVerifyCode).toHaveBeenCalledTimes(1)
    resolveSend(null)
    await flushPromises()
    wrapper.unmount()
  })
})
