import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createRouter, createMemoryHistory } from 'vue-router'

// 日志 Tab：① 任务进度来自持久化接口 /email/batches（刷新后能恢复）；
// ② 验证码邮件（code）有中文类型、场景文案，未注册/已跳过也能显示；③ 收件人不再被前端打码。
const { adminApi } = vi.hoisted(() => ({ adminApi: {} }))

vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({
  default: { template: '<div />' },
  useToast: () => ({ success: vi.fn(), error: vi.fn(), info: vi.fn() }),
}))

import Email from '@/views/admin/Email.vue'

const mountLogs = async () => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/', component: { template: '<div/>' } }],
  })
  router.push('/?tab=logs')
  await router.isReady()
  return mount(Email, { global: { plugins: [router] } })
}

describe('Email.vue 日志 Tab', () => {
  beforeEach(() => {
    Object.assign(adminApi, {
      getEmail: vi.fn(() => Promise.resolve({})),
      getEmailNotify: vi.fn(() => Promise.resolve({})),
      getEmailSchedule: vi.fn(() => Promise.resolve({ enabled: false, config: {} })),
      listPlans: vi.fn(() => Promise.resolve([])),
      listSmtpAccounts: vi.fn(() => Promise.resolve([])),
      saveEmail: vi.fn(() => Promise.resolve()),
      saveEmailNotify: vi.fn(() => Promise.resolve()),
      saveEmailSchedule: vi.fn(() => Promise.resolve()),
      getEmailLogs: vi.fn(() =>
        Promise.resolve([
          {
            id: 1,
            type: 'code',
            status: 'sent',
            to_email: 'someone@example.com',
            subject: '找回密码',
            scene: 'password_reset',
            created_at: '2026-12-29T15:19:49Z',
          },
          {
            id: 2,
            type: 'code',
            status: 'skipped',
            to_email: 'nobody@example.com',
            subject: '找回密码',
            scene: 'password_reset',
            error: 'unregistered',
            created_at: '2026-12-29T15:20:00Z',
          },
        ]),
      ),
      mailBatchList: vi.fn(() =>
        Promise.resolve({
          items: [
            {
              batch_id: 123456789,
              mode: 'single',
              subject: '手动发信标题',
              total: 4,
              sent: 1,
              failed: 1,
              remaining: 2,
              done: false,
              status: 'running',
              created_at: '2026-12-30T10:00:00Z',
            },
          ],
        }),
      ),
    })
  })

  it('日志页展示发送任务进度 + 完整邮箱 + 验证码类型/场景中文', async () => {
    const wrapper = await mountLogs()
    await flushPromises()

    expect(adminApi.mailBatchList).toHaveBeenCalled()
    expect(wrapper.text()).toContain('发送任务')
    expect(wrapper.text()).toContain('手动发信标题')
    expect(wrapper.text()).toContain('已发 1 / 4')
    expect(wrapper.text()).toContain('失败 1 封')
    expect(wrapper.text()).toContain('发送中')

    // 验证码邮件的类型/场景/状态都要有中文，而不是裸 code / password_reset
    expect(wrapper.text()).toContain('验证码邮件')
    expect(wrapper.text()).toContain('找回密码')
    expect(wrapper.text()).toContain('已跳过')
    expect(wrapper.text()).not.toContain('***@example.com')
    expect(wrapper.text()).toContain('someone@example.com')
    expect(wrapper.text()).toContain('nobody@example.com')

    const state = wrapper.vm.$.setupState
    expect(state.logTypeOptions.some((o) => o.value === 'code')).toBe(true)
    expect(state.logStatusOptions.some((o) => o.value === 'skipped')).toBe(true)
    wrapper.unmount()
  })
})
