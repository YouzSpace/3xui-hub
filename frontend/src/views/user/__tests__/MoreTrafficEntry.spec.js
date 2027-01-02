import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'

const { userApi, router } = vi.hoisted(() => ({
  userApi: { siteConfig: vi.fn(), trafficHistory: vi.fn() },
  router: { push: vi.fn() },
}))
vi.mock('@/api/user', () => ({ userApi }))
vi.mock('vue-router', () => ({ useRouter: () => router }))

import More from '@/views/user/More.vue'
import { useAuthStore } from '@/stores/auth'

async function mountMore(user) {
  const auth = useAuthStore()
  auth.user = { email: 'alice@example.com', ...user }
  const wrapper = mount(More)
  await flushPromises()
  return wrapper
}

beforeEach(() => {
  setActivePinia(createPinia())
  router.push.mockReset()
  userApi.siteConfig.mockReset()
  userApi.trafficHistory.mockReset()
  userApi.siteConfig.mockResolvedValue({})
})

describe('More.vue — 流量详情入口', () => {
  it('服务与支持第一项显示流量详情，点它才跳转，不在「我的」页预取数据', async () => {
    const wrapper = await mountMore({ plan_id: 2, plan_include_local: true })
    const serviceGroup = wrapper.findAll('.lg').find((group) => group.find('.lg-label').text() === '服务与支持')
    expect(serviceGroup).toBeTruthy()
    const trafficRow = serviceGroup.findAll('.lr')[0]
    expect(trafficRow.text()).toContain('流量详情')
    expect(trafficRow.text()).toContain('最近 30 天各节点用量与趋势')
    expect(trafficRow.text()).toContain('30 天')
    expect(userApi.trafficHistory).not.toHaveBeenCalled()

    await trafficRow.trigger('click')
    expect(router.push).toHaveBeenCalledTimes(1)
    expect(router.push).toHaveBeenCalledWith({ name: 'user-traffic' })
    expect(userApi.trafficHistory).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('纯第三方套餐 plan_include_local === false 隐藏入口（后端同时 403 兜底）', async () => {
    const wrapper = await mountMore({ plan_id: 2, plan_include_local: false })
    expect(wrapper.text()).not.toContain('流量详情')
    expect(wrapper.text()).toContain('我的订单')
    wrapper.unmount()
  })

  it('无套餐（plan_include_local 缺省）仍显示入口', async () => {
    const wrapper = await mountMore({ plan_id: null })
    expect(wrapper.text()).toContain('流量详情')
    wrapper.unmount()
  })
})
