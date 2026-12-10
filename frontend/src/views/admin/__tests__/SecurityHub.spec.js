import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createRouter, createMemoryHistory } from 'vue-router'

/**
 * 设置 → 安全：三个二级 tab（人机验证 / 限流规则 / 管理员路径）。
 * 守两件事：默认进入第一个 tab；点第二个 tab 会切过去并把 ?tab= 写进 URL（刷新不丢）。
 */

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn(), warning: vi.fn() },
}))
vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ default: { template: '<div />' }, useToast: () => toast }))

import SecurityHub from '@/views/admin/SecurityHub.vue'
import SettingsHub from '@/views/admin/SettingsHub.vue'

const mountPage = async (query = '') => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/', component: { template: '<div/>' } }],
  })
  router.push('/?section=security' + query)
  await router.isReady()
  const wrapper = mount(SecurityHub, { global: { plugins: [router], stubs: { Captcha: true } } })
  await flushPromises()
  return { wrapper, router }
}

beforeEach(() => {
  vi.clearAllMocks()
  adminApi.getCaptcha = vi.fn(() => Promise.resolve({}))
  adminApi.getRateLimits = vi.fn(() => Promise.resolve({}))
  adminApi.getAdminPath = vi.fn(() => Promise.resolve({ path: 'admin' }))
})

describe('SecurityHub.vue', () => {
  it('渲染三个二级 tab，默认停在人机验证', async () => {
    const { wrapper } = await mountPage()
    const tabs = wrapper.findAll('.email-tab')
    expect(tabs.map((t) => t.text())).toEqual(['人机验证', '限流规则', '管理员路径'])
    expect(wrapper.find('.email-tab--active').text()).toBe('人机验证')
    wrapper.unmount()
  })

  it('点「限流规则」切过去，并把 tab=rate 写进 URL', async () => {
    const { wrapper, router } = await mountPage()
    const rateTab = wrapper.findAll('.email-tab').find((t) => t.text() === '限流规则')
    await rateTab.trigger('click')
    await flushPromises()

    expect(wrapper.find('.email-tab--active').text()).toBe('限流规则')
    // 4 组限流卡片（Issue #187：42 → 8 键，卡片从 9 组收敛到 4 组）
    expect(wrapper.findAll('[data-group]')).toHaveLength(4)
    expect(router.currentRoute.value.query.tab).toBe('rate')
    wrapper.unmount()
  })

  it('URL 带 ?tab=path 时直接打开管理员路径', async () => {
    const { wrapper } = await mountPage('&tab=path')
    expect(wrapper.find('.email-tab--active').text()).toBe('管理员路径')
    expect(wrapper.find('[data-test="admin-path-input"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('设置一级菜单里有「安全」，且不再单列「人机验证」', async () => {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/', component: { template: '<div/>' } }],
    })
    router.push('/?section=security')
    await router.isReady()
    const wrapper = mount(SettingsHub, { global: { plugins: [router] } })
    await flushPromises()

    const labels = wrapper.findAll('.hub-tab').map((t) => t.text())
    expect(labels).toContain('安全')
    expect(labels).not.toContain('人机验证')
    // 10 项一级 tab，安全排在「管理员账户」与「域名」之间
    expect(labels).toHaveLength(10)
    expect(labels[labels.indexOf('安全') - 1]).toBe('管理员账户')
    expect(labels[labels.indexOf('安全') + 1]).toBe('域名')
    // 安全 tab 当前激活时，二级 tab 同时可用
    expect(wrapper.find('[data-test="security-tab-rate"]').exists()).toBe(true)
    wrapper.unmount()
  })
})
