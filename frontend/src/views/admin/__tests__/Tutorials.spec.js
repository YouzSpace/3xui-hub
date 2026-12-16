import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { nextTick } from 'vue'

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))

vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ useToast: () => toast }))

import Tutorials from '@/views/admin/Tutorials.vue'

const DOCS = [
  { id: 1, title: 'Windows 安装', category: '客户端', content: '# Windows\n\n安装说明', sort: 10, enabled: true },
  { id: 2, title: 'Android 安装', category: '客户端', content: '## 安卓\n\n安装说明', sort: 20, enabled: true },
  { id: 3, title: '常见问题', category: 'FAQ', content: '## 排错\n\n检查订阅', sort: 110, enabled: false },
]

const mounted = []
const mountPage = async () => {
  const wrapper = mount(Tutorials, {
    attachTo: document.body,
    global: {
      stubs: {
        Teleport: true,
      },
    },
  })
  mounted.push(wrapper)
  await flushPromises()
  return wrapper
}

const buttonByText = (wrapper, text) => wrapper.findAll('button').find((button) => button.text().includes(text))

beforeEach(() => {
  vi.clearAllMocks()
  adminApi.listTutorials = vi.fn(() => Promise.resolve(DOCS.map((doc) => ({ ...doc }))))
  adminApi.createTutorial = vi.fn((data) => Promise.resolve({ id: 99, ...data }))
  adminApi.updateTutorial = vi.fn(() => Promise.resolve({}))
  adminApi.deleteTutorial = vi.fn(() => Promise.resolve({ message: 'ok' }))
})

afterEach(() => {
  mounted.splice(0).forEach((wrapper) => wrapper.unmount())
  document.body.innerHTML = ''
  vi.unstubAllGlobals()
})

describe('Tutorials.vue — 后台文档管理', () => {
  it('保留分类、启用状态与排序信息展示', async () => {
    const wrapper = await mountPage()

    expect(wrapper.text()).toContain('3 篇教程')
    expect(wrapper.text()).toContain('2 个分类')
    expect(wrapper.text()).toContain('2 篇已启用')
    expect(wrapper.findAll('.tut-group')).toHaveLength(2)
    expect(wrapper.text()).toContain('排序: 10')
    expect(wrapper.text()).toContain('已禁用')
  })

  it('新建时随分类自动排到组末，手动修改 sort 后不再覆盖', async () => {
    const wrapper = await mountPage()
    await buttonByText(wrapper, '新建教程').trigger('click')
    await nextTick()

    const categoryInput = wrapper.find('input[list="tut-category-options"]')
    const sortInput = wrapper.find('.tut-settings-card input[type="number"]')

    await categoryInput.setValue('客户端')
    expect(sortInput.element.value).toBe('30')

    await sortInput.setValue('15')
    await categoryInput.setValue('FAQ')
    expect(sortInput.element.value).toBe('15')

    await categoryInput.setValue('新分类')
    expect(sortInput.element.value).toBe('15')
  })

  it('新分类默认落在下一组末尾', async () => {
    const wrapper = await mountPage()
    await buttonByText(wrapper, '新建教程').trigger('click')
    await nextTick()

    await wrapper.find('input[list="tut-category-options"]').setValue('新分类')
    expect(wrapper.find('.tut-settings-card input[type="number"]').element.value).toBe('310')
  })

  it('编辑页保留 Markdown 预览并清理危险属性', async () => {
    const wrapper = await mountPage()
    await wrapper.findAll('.tut-icon-btn[title="编辑"]')[0].trigger('click')
    await nextTick()

    await wrapper.find('textarea').setValue('# 预览标题\n\n<img src=x onerror="alert(1)">')
    await buttonByText(wrapper, '预览').trigger('click')
    const preview = wrapper.find('.tut-preview')

    expect(preview.html()).toContain('id="预览标题"')
    expect(preview.find('img').attributes('onerror')).toBeUndefined()
  })

  it('预览态使用整页宽度，不渲染侧栏设置', async () => {
    const wrapper = await mountPage()
    await wrapper.findAll('.tut-icon-btn[title="编辑"]')[0].trigger('click')
    await nextTick()

    expect(wrapper.find('.tut-form-grid').classes()).not.toContain('is-preview')
    await buttonByText(wrapper, '预览').trigger('click')
    await nextTick()

    expect(wrapper.find('.tut-form-grid').classes()).toContain('is-preview')
    expect(wrapper.find('.tut-editor-side').exists()).toBe(true)
  })

  it('保存新文档后提交完整字段并刷新列表', async () => {
    const wrapper = await mountPage()
    await buttonByText(wrapper, '新建教程').trigger('click')
    await nextTick()

    await wrapper.find('input[placeholder="如：Clash 使用教程"]').setValue('新教程')
    await wrapper.find('input[list="tut-category-options"]').setValue('客户端')
    await wrapper.find('textarea').setValue('# 新教程\n\n正文')
    await buttonByText(wrapper, '保存').trigger('click')
    await flushPromises()

    expect(adminApi.createTutorial).toHaveBeenCalledWith({
      title: '新教程',
      category: '客户端',
      content: '# 新教程\n\n正文',
      sort: 30,
      enabled: true,
      icon: '',
    })
    expect(adminApi.listTutorials).toHaveBeenCalledTimes(2)
  })

  it('图标可选择内置预设、填写链接，并在保存时提交', async () => {
    const wrapper = await mountPage()
    await buttonByText(wrapper, '新建教程').trigger('click')
    await nextTick()

    await wrapper.find('input[placeholder="如：Clash 使用教程"]').setValue('图标教程')
    await wrapper.find('input[list="tut-category-options"]').setValue('客户端')
    await wrapper.find('textarea').setValue('# 图标教程\n\n正文')

    const preset = wrapper.findAll('.tut-icon-preset').find((button) => button.text().includes('安全'))
    await preset.trigger('click')
    expect(wrapper.find('.tut-icon-field input').element.value).toBe('shieldCheck')

    await wrapper.find('.tut-icon-field input').setValue('https://cdn.example.com/doc.svg')
    await buttonByText(wrapper, '保存').trigger('click')
    await flushPromises()

    expect(adminApi.createTutorial).toHaveBeenCalledWith(expect.objectContaining({
      icon: 'https://cdn.example.com/doc.svg',
    }))
  })

  it('A→Z 仍按组内标题顺序批量保存 sort', async () => {
    const wrapper = await mountPage()
    const clientGroup = wrapper.findAll('.tut-group')[0]
    await clientGroup.find('.tut-sort-btn').trigger('click')
    await flushPromises()

    expect(adminApi.updateTutorial).toHaveBeenCalledWith(2, { sort: 10 })
    expect(adminApi.updateTutorial).toHaveBeenCalledWith(1, { sort: 20 })
  })
})
