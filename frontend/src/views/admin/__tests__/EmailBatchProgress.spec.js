import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { nextTick } from 'vue'

// 手动发信进度条（独立组件 ManualMail）：每 5 秒轮询一次 batch-progress。
// 覆盖：① 入队后立刻拉一次进度，done 后停表；② 失败提示；③ 切走停表、切回续上；
// ④ 卸载停表；⑤ 刷新后从 /email/batches 恢复任务进度（不再依赖内存里的 batchResult）。
const { adminApi } = vi.hoisted(() => ({ adminApi: {} }))

vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({
  default: { template: '<div />' },
  useToast: () => ({ success: vi.fn(), error: vi.fn(), info: vi.fn() }),
}))

import ManualMail from '@/components/admin/ManualMail.vue'

const mountPage = async () => {
  const wrapper = mount(ManualMail, { props: { active: true } })
  await flushPromises()
  await nextTick()
  return wrapper
}

// 提交一次手动发信：返回发完后的 wrapper
const submitBatch = async (wrapper, res) => {
  adminApi.batchSendEmail.mockResolvedValueOnce(res)
  await wrapper.find('textarea.mm-addresses').setValue('a@example.com')
  await wrapper.find('input[placeholder="例如：您的套餐即将到期"]').setValue('标题')
  await wrapper.find('textarea[placeholder="邮件内容，支持下方变量"]').setValue('正文')
  const btn = wrapper.findAll('button').find((b) => b.text().trim() === '发送')
  expect(btn, '找不到发送按钮').toBeTruthy()
  await btn.trigger('click')
  await flushPromises()
  await nextTick()
}

describe('ManualMail 手动发信进度', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    Object.assign(adminApi, {
      listPlans: vi.fn(() => Promise.resolve([])),
      mailBatchList: vi.fn(() => Promise.resolve({ items: [] })),
      batchSendEmail: vi.fn(),
      mailBatchProgress: vi.fn(),
    })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('入队后立刻拉一次进度并显示「已发 X / Y」，done 后停表', async () => {
    const wrapper = await mountPage()

    adminApi.mailBatchProgress
      .mockResolvedValueOnce({ sent: 1, failed: 0, total: 3, done: false })
      .mockResolvedValueOnce({ sent: 3, failed: 0, total: 3, done: true })

    await submitBatch(wrapper, { batch_id: 2026102801, total: 3, estimate_seconds: 120 })

    // 入队成功后立刻拉一次，不等 5 秒
    expect(adminApi.mailBatchProgress).toHaveBeenCalledTimes(1)
    expect(adminApi.mailBatchProgress).toHaveBeenCalledWith(2026102801)
    expect(wrapper.text()).toContain('已发 1 / 3')
    expect(wrapper.text()).toContain('预计 2 分钟内发完')

    // 5 秒后第二轮：done=true → 显示完成、隐藏预计时长
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    await nextTick()
    expect(adminApi.mailBatchProgress).toHaveBeenCalledTimes(2)
    expect(wrapper.text()).toContain('已发 3 / 3')
    expect(wrapper.text()).toContain('发送完成（成功 3 / 失败 0）')
    expect(wrapper.text()).not.toContain('预计 2 分钟内发完')

    // done 之后再走多久都不再请求
    await vi.advanceTimersByTimeAsync(30000)
    await flushPromises()
    expect(adminApi.mailBatchProgress).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('失败数 > 0 时标红并提示去「日志」Tab 看原因', async () => {
    const wrapper = await mountPage()

    adminApi.mailBatchProgress
      .mockResolvedValueOnce({ sent: 1, failed: 1, total: 3, done: false })
      .mockResolvedValueOnce({ sent: 2, failed: 1, total: 3, done: true })

    await submitBatch(wrapper, { batch_id: 2026102802, total: 3, estimate_seconds: 0 })

    expect(wrapper.text()).toContain('已发 1 / 3')
    expect(wrapper.text()).toContain('失败 1 封，去「日志」Tab 看原因')
    expect(wrapper.text()).toContain('刷新页面后仍会保留')

    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    await nextTick()
    expect(wrapper.text()).toContain('已发 2 / 3')
    expect(wrapper.text()).toContain('发送完成（成功 2 / 失败 1）')
    expect(wrapper.text()).not.toContain('预计')
    expect(wrapper.text()).toContain('失败 1 封，去「日志」Tab 看原因')
    // 进度条宽度按「已发+失败」算
    expect(wrapper.find('.mm-fill').attributes('style')).toContain('width: 100%')
    wrapper.unmount()
  })

  it('离开 Tab（active=false）停轮询，切回来若没发完才继续', async () => {
    const wrapper = await mountPage()

    adminApi.mailBatchProgress.mockResolvedValue({ sent: 0, failed: 0, total: 5, done: false })
    await submitBatch(wrapper, { batch_id: 2026102804, total: 5, estimate_seconds: 300 })
    expect(adminApi.mailBatchProgress).toHaveBeenCalledTimes(1)

    await wrapper.setProps({ active: false })
    await vi.advanceTimersByTimeAsync(20000)
    await flushPromises()
    expect(adminApi.mailBatchProgress).toHaveBeenCalledTimes(1)

    await wrapper.setProps({ active: true })
    await flushPromises()
    expect(adminApi.mailBatchProgress).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('组件卸载后不再轮询（定时器必须清掉）', async () => {
    const wrapper = await mountPage()

    adminApi.mailBatchProgress.mockResolvedValue({ sent: 0, failed: 0, total: 5, done: false })
    await submitBatch(wrapper, { batch_id: 2026102803, total: 5, estimate_seconds: 300 })
    expect(adminApi.mailBatchProgress).toHaveBeenCalledTimes(1)

    wrapper.unmount()
    await vi.advanceTimersByTimeAsync(20000)
    await flushPromises()
    expect(adminApi.mailBatchProgress).toHaveBeenCalledTimes(1)
  })

  it('刷新后（重新挂载）从 /email/batches 恢复任务进度，并立即续上轮询', async () => {
    adminApi.mailBatchList.mockResolvedValueOnce({
      items: [
        {
          batch_id: 99,
          subject: '测试标题',
          mode: 'single',
          total: 3,
          sent: 1,
          failed: 0,
          remaining: 2,
          done: false,
          status: 'running',
          created_at: '2026-12-30T10:00:00Z',
        },
      ],
    })
    adminApi.mailBatchProgress.mockResolvedValue({
      sent: 2,
      failed: 0,
      total: 3,
      remaining: 1,
      done: false,
      status: 'running',
    })

    const wrapper = await mountPage()
    await flushPromises()
    await nextTick()

    expect(adminApi.mailBatchList).toHaveBeenCalled()
    // 从任务表恢复后立刻拉一次最新进度（由 1/3 刷到 2/3）
    expect(adminApi.mailBatchProgress).toHaveBeenCalledWith(99)
    expect(wrapper.text()).toContain('已发 2 / 3')
    wrapper.unmount()
  })
})
