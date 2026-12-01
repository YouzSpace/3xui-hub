import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 安全 · 管理员路径（壳）。
 *
 * 守三件事：
 *  1. 读到已有路径时回填；后端未合入（404）时静默保持默认 admin；
 *  2. 保留字 / 非法字符就地拦下，不发请求；
 *  3. 保存成功整页跳到新地址（让新前缀的路由重新加载）。
 */

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))
vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ default: { template: '<div />' }, useToast: () => toast }))

import AdminPath from '@/views/admin/AdminPath.vue'

const mountPage = async (getImpl) => {
  adminApi.getAdminPath = vi.fn(getImpl)
  const wrapper = mount(AdminPath)
  await flushPromises()
  return wrapper
}

const input = (wrapper) => wrapper.find('[data-test="admin-path-input"]')
const saveBtn = (wrapper) => wrapper.findAll('button').find((b) => b.text().includes('保存'))

beforeEach(() => {
  vi.clearAllMocks()
  adminApi.saveAdminPath = vi.fn(() => Promise.resolve({ path: 'mypanel' }))
})

describe('AdminPath.vue', () => {
  it('回填后端返回的当前路径', async () => {
    const wrapper = await mountPage(() => Promise.resolve({ path: 'mypanel' }))
    expect(input(wrapper).element.value).toBe('mypanel')
    wrapper.unmount()
  })

  it('后端 404（未合入）时静默保持默认 admin', async () => {
    const wrapper = await mountPage(() => Promise.reject({ code: 404, message: 'not found' }))
    expect(input(wrapper).element.value).toBe('admin')
    expect(toast.error).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('保留字就地拦下，不发请求', async () => {
    const wrapper = await mountPage(() => Promise.resolve({ path: 'admin' }))
    await input(wrapper).setValue('login')
    await saveBtn(wrapper).trigger('click')
    await flushPromises()

    expect(adminApi.saveAdminPath).not.toHaveBeenCalled()
    expect(toast.error).toHaveBeenCalledWith(expect.stringContaining('保留字'))
    wrapper.unmount()
  })

  it('含非法字符就地拦下，不发请求', async () => {
    const wrapper = await mountPage(() => Promise.resolve({ path: 'admin' }))
    await input(wrapper).setValue('my panel!')
    await saveBtn(wrapper).trigger('click')
    await flushPromises()

    expect(adminApi.saveAdminPath).not.toHaveBeenCalled()
    expect(toast.error).toHaveBeenCalled()
    wrapper.unmount()
  })

  it('保存成功后整页跳到新地址', async () => {
    const wrapper = await mountPage(() => Promise.resolve({ path: 'admin' }))
    await input(wrapper).setValue('mypanel')

    // jsdom 不支持真实跳转，这里拦下 href 赋值观察目标
    const hrefSpy = vi.spyOn(window, 'location', 'get').mockReturnValue({ ...window.location, href: '' })
    const location = window.location
    await saveBtn(wrapper).trigger('click')
    await flushPromises()

    expect(adminApi.saveAdminPath).toHaveBeenCalledWith('mypanel')
    expect(location.href.endsWith('/mypanel')).toBe(true)
    hrefSpy.mockRestore()
    wrapper.unmount()
  })
})
