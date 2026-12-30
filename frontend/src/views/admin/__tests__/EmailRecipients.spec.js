import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createRouter, createMemoryHistory } from 'vue-router'
import { nextTick } from 'vue'

// 手动发信「收件人」提交载荷的回归（2026-12-30 改造后）：
//   ① 默认「指定收件人」→ mode=single，可填未注册邮箱（后端负责解析）；
//   ② 发送方式里有「全部用户」= mode:all；
//   ③ 用户状态是后端认的 normal / depleted；
//   ④ 限定套餐：「未购买过套餐」走 include_no_plan，具体套餐走 plan_ids，可同时选（并集）。
const { adminApi } = vi.hoisted(() => ({ adminApi: {} }))

vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({
  default: { template: '<div />' },
  useToast: () => ({ success: vi.fn(), error: vi.fn(), info: vi.fn() }),
}))

import ManualMail from '@/components/admin/ManualMail.vue'
import Email from '@/views/admin/Email.vue'

const mountForm = async () => {
  const wrapper = mount(ManualMail, { props: { active: true } })
  await flushPromises()
  return wrapper
}

const mountPage = async () => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/', component: { template: '<div/>' } }],
  })
  router.push('/?tab=settings')
  await router.isReady()
  return mount(Email, { global: { plugins: [router] } })
}

const fillAndSend = async (wrapper) => {
  await wrapper.find('input[placeholder="例如：您的套餐即将到期"]').setValue('标题')
  await wrapper.find('textarea[placeholder="邮件内容，支持下方变量"]').setValue('正文')
  const btn = wrapper.findAll('button').find((b) => ['发送', '加入发送队列'].includes(b.text().trim()))
  expect(btn, '找不到发送按钮').toBeTruthy()
  await btn.trigger('click')
  await flushPromises()
  await nextTick()
}

const lastPayload = () => adminApi.batchSendEmail.mock.calls.at(-1)[0]

describe('手动发信 收件人筛选', () => {
  beforeEach(() => {
    Object.assign(adminApi, {
      getEmail: vi.fn(() => Promise.resolve({ register_email_verify: true })),
      getEmailNotify: vi.fn(() => Promise.resolve({})),
      getEmailSchedule: vi.fn(() => Promise.resolve({ enabled: false, config: {} })),
      listPlans: vi.fn(() =>
        Promise.resolve([
          { id: 3, name: '樱桃' },
          { id: 4, name: '芒果' },
        ]),
      ),
      listSmtpAccounts: vi.fn(() => Promise.resolve([])),
      getEmailLogs: vi.fn(() => Promise.resolve([])),
      saveEmail: vi.fn(() => Promise.resolve()),
      saveEmailNotify: vi.fn(() => Promise.resolve()),
      saveEmailSchedule: vi.fn(() => Promise.resolve()),
      mailBatchList: vi.fn(() => Promise.resolve({ items: [] })),
      batchSendEmail: vi.fn(() => Promise.resolve({ batch_id: 1, total: 1 })),
      mailBatchProgress: vi.fn(() => Promise.resolve({ sent: 1, failed: 0, total: 1, done: true })),
    })
  })

  it('默认是「指定收件人」，可提交未注册邮箱', async () => {
    const wrapper = await mountForm()
    await wrapper.find('textarea.mm-addresses').setValue('nobody@example.com')
    await fillAndSend(wrapper)

    const p = lastPayload()
    expect(p.mode).toBe('single')
    expect(p.single_query).toBe('nobody@example.com')
    expect(p.plan_ids).toEqual([])
    expect(p.include_no_plan).toBe(false)
    expect(p.plan_id).toBeUndefined()
    wrapper.unmount()
  })

  it('发送方式里有「全部用户」并提交 mode=all', async () => {
    const wrapper = await mountForm()

    const state = wrapper.vm.$.setupState
    expect(state.modeOptions.some((o) => o.value === 'all')).toBe(true)

    await wrapper.findAll('button.mm-mode-tab').find((b) => b.text() === '全部用户').trigger('click')
    await nextTick()
    await fillAndSend(wrapper)
    expect(lastPayload().mode).toBe('all')
    wrapper.unmount()
  })

  it('按条件筛选：勾了「未购买过套餐」→ include_no_plan=true 且不进 plan_ids', async () => {
    const wrapper = await mountForm()

    const state = wrapper.vm.$.setupState
    state.batch.mode = 'filter'
    await nextTick()
    await flushPromises()
    // 0 是「未购买过套餐」的占位值
    state.batch.plan_ids = [0, 3]
    await nextTick()
    await fillAndSend(wrapper)

    const p = lastPayload()
    expect(p.mode).toBe('filter')
    expect(p.include_no_plan).toBe(true)
    expect(p.plan_ids).toEqual([3])
    wrapper.unmount()
  })

  it('按条件筛选：只勾具体套餐 → include_no_plan=false', async () => {
    const wrapper = await mountForm()

    const state = wrapper.vm.$.setupState
    state.batch.mode = 'filter'
    await nextTick()
    await flushPromises()
    state.batch.plan_ids = [3, 4]
    await nextTick()
    await fillAndSend(wrapper)

    const p = lastPayload()
    expect(p.include_no_plan).toBe(false)
    expect(p.plan_ids).toEqual([3, 4])
    wrapper.unmount()
  })

  it('旧配置里的 over/expired 读回时归一为 depleted', async () => {
    adminApi.getEmailSchedule.mockResolvedValueOnce({
      enabled: true,
      day: 1,
      time: '09:00',
      config: { mode: 'filter', user_status: 'expired', plan_id: 4, subject: 's', body: 'b' },
    })
    const wrapper = await mountPage()
    await flushPromises()

    const cfg = wrapper.vm.$.setupState.schedule.config
    expect(cfg.user_status).toBe('depleted')
    // 旧单值 plan_id 迁移到多选
    expect(cfg.plan_ids).toEqual([4])
    wrapper.unmount()
  })
})
