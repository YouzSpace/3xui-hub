import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import AdminLogin from '@/views/admin/Login.vue'

vi.mock('@/components/ui/Toast.vue', () => ({
  default: { template: '<div />' },
  useToast: () => ({ success: vi.fn(), error: vi.fn(), info: vi.fn() }),
}))

// login-config 用可控 mock：登录页 onMounted 会读它决定要不要先展示验证码框。
const loginConfig = vi.fn()
vi.mock('@/api/admin', () => ({
  adminApi: {
    loginConfig: (...args) => loginConfig(...args),
    login: vi.fn(),
  },
}))

function mountLogin() {
  const router = createRouter({ history: createMemoryHistory(), routes: [] })
  return mount(AdminLogin, { global: { plugins: [router] } })
}

describe('Admin Login.vue', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    localStorage.clear()
    loginConfig.mockReset()
    loginConfig.mockResolvedValue({})
  })

  it('renders title and inputs', () => {
    const wrapper = mountLogin()
    expect(wrapper.text()).toContain('ControlHub Admin')
    expect(wrapper.findAll('input').length).toBeGreaterThanOrEqual(2)
  })

  // 站点开了谷歌 2FA：首屏就要展示验证码框，一次填完一次提交，
  // 不能「先提交被拒、框才出现、再提交」那样二次校验。
  it('2FA 开启（otp_required=true）时首屏展示谷歌验证码框', async () => {
    loginConfig.mockResolvedValue({ provider: '', otp_required: true })
    const wrapper = mountLogin()
    await flushPromises()
    expect(wrapper.text()).toContain('谷歌验证码')
  })

  // 站点没开 2FA：绝对不能冒出验证码框，否则等于凭空多一步。
  it('2FA 关闭（otp_required=false）时不展示谷歌验证码框', async () => {
    loginConfig.mockResolvedValue({ provider: '', otp_required: false })
    const wrapper = mountLogin()
    await flushPromises()
    expect(wrapper.text()).not.toContain('谷歌验证码')
  })
})
