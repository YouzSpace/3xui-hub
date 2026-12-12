import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'

/**
 * 用户端仪表盘 ·「重置流量」按钮的套餐级开关（plans.reset_enabled）。
 *
 * 口径（2026-12-12 定）：
 *  - 开关关闭 → 按钮不出现（后端同样拒绝，前端藏起来只是别让用户白点）；
 *  - 开关打开 → 按钮出现，价格按套餐重置价原样展示（没有 999 保底价）；
 *  - 开关已开但价格没配（<=0）→ 按钮仍出现（这是配置问题），但弹窗里明说
 *    「暂未设置重置价格」，下单按钮禁用，不让用户点了再吃后端错误。
 */

const { userApi, toast } = vi.hoisted(() => ({
  userApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))

vi.mock('@/api/user', () => ({ userApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ default: { template: '<div />' }, useToast: () => toast }))
vi.mock('vue-router', () => ({ useRouter: () => ({ push: vi.fn() }) }))

import Dashboard from '@/views/user/Dashboard.vue'
import { useAuthStore } from '@/stores/auth'

const mountWith = async (over = {}) => {
  const auth = useAuthStore()
  auth.user = {
    plan_id: 3,
    plan_type: 'period',
    plan_name: '月度100G',
    plan_reset_price: 5,
    plan_reset_enabled: true,
    traffic_used: 0,
    monthly_traffic_used: 0,
    monthly_traffic_limit: 100,
    ...over,
  }
  // 仪表盘 onMounted 会再拉一次 /api/me；测试里没有真实接口，保持上面这组用户数据不变。
  auth.fetchMe = vi.fn(async () => auth.user)
  const wrapper = mount(Dashboard, {
    global: {
      stubs: {
        QrSheet: true,
        BottomSheet: {
          props: ['modelValue'],
          template: '<div class="reset-sheet"><slot /><slot name="footer" /></div>',
        },
      },
    },
  })
  await flushPromises()
  return wrapper
}

const resetButton = (wrapper) =>
  wrapper.findAll('button').find((b) => b.text().includes('重置流量'))

beforeEach(() => {
  setActivePinia(createPinia())
  userApi.paymentMethods = vi.fn(() => Promise.resolve([{ id: 1, name: '余额' }]))
  userApi.createResetOrder = vi.fn(() => Promise.resolve({ status: 'pending' }))
  vi.clearAllMocks()
})

afterEach(() => {
  document.body.innerHTML = ''
})

describe('Dashboard.vue — 自助重置开关', () => {
  it('开关关闭：不显示「重置流量」按钮', async () => {
    const wrapper = await mountWith({ plan_reset_enabled: false })
    expect(resetButton(wrapper)).toBeFalsy()
    wrapper.unmount()
  })

  it('开关打开：显示按钮，价格按套餐重置价（不是 999 保底价）展示', async () => {
    const wrapper = await mountWith({ plan_reset_enabled: true, plan_reset_price: 5 })
    const btn = resetButton(wrapper)
    expect(btn).toBeTruthy()
    await btn.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('支付 ¥5')
    expect(wrapper.text()).not.toContain('999')
    wrapper.unmount()
  })

  it('开关打开、价格已配，但没有可用支付方式：明说没有支付方式，下单按钮禁用', async () => {
    userApi.paymentMethods = vi.fn(() => Promise.resolve([]))
    const wrapper = await mountWith({ plan_reset_enabled: true, plan_reset_price: 5 })
    await resetButton(wrapper).trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('暂无可用的支付方式')
    const ok = wrapper.findAll('button').find((b) => b.text().includes('支付 ¥5'))
    expect(ok).toBeTruthy()
    expect(ok.attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it('开关打开但价格没配：弹窗明说未设置价格，下单按钮禁用', async () => {
    const wrapper = await mountWith({ plan_reset_enabled: true, plan_reset_price: 0 })
    const btn = resetButton(wrapper)
    expect(btn).toBeTruthy()
    await btn.trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('暂未设置重置价格')
    const ok = wrapper.findAll('button').find((b) => b.text().includes('暂不可购买'))
    expect(ok).toBeTruthy()
    expect(ok.attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })
})
