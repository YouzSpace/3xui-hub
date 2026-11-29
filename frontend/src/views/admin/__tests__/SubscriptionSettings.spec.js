import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 订阅配置页（SubscriptionSettings.vue）—— 订阅模板部分。
 *
 * 守四件事：
 *  1. 两个模板都能编辑并随 PUT /subscription-settings 一起提交；
 *  2. 「载入默认」分别打各自的后端接口，把默认内容填进对应编辑器；
 *  3. sing-box 实时 JSON 校验：错的行标红、保存被拦；占位符快捷按钮在光标处插入；
 *  4. 模板留空 = 用内置默认（界面上说清楚），Xray 格式不给编辑框。
 */

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn(), warning: vi.fn() },
}))

vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ useToast: () => toast }))

import SubscriptionSettings from '@/views/admin/SubscriptionSettings.vue'

const DEFAULT_CLASH =
  'mode: rule\n{{proxies}}\nproxy-groups:\n  - name: "Proxy"\n    type: select\n    proxies:\n      - "regex:.*"\nrules:\n  - MATCH,Proxy\n'
const DEFAULT_SINGBOX = `{
  "log": { "level": "warn", "timestamp": true },
  "outbounds": [
    { "type": "direct", "tag": "direct" },
    { "type": "selector", "tag": "proxy", "outbounds": ["direct", "__TAGS__"] },
    "__ALL__"
  ],
  "route": { "final": "proxy" }
}
`

const SETTINGS = {
  sub_clash_enabled: '1',
  sub_singbox_enabled: '1',
  sub_show_traffic: '1',
  sub_show_expire: '0',
  sub_show_flag: '0',
  sub_show_userid: '0',
  sub_rename_enabled: '0',
  sub_rename_regex: '',
  sub_rename_replacement: '',
  sub_custom_info_enabled: '0',
  sub_custom_info_text: '',
  sub_title: '柚子云',
  sub_clash_template: '',
  sub_singbox_template: '',
}

beforeEach(() => {
  vi.clearAllMocks()
  adminApi.getSubscriptionSettings = vi.fn(() => Promise.resolve({ ...SETTINGS }))
  adminApi.updateSubscriptionSettings = vi.fn(() => Promise.resolve(null))
  adminApi.getDefaultClashTemplate = vi.fn(() => Promise.resolve(DEFAULT_CLASH))
  adminApi.getDefaultSingboxTemplate = vi.fn(() => Promise.resolve(DEFAULT_SINGBOX))
})

const mounted = []
afterEach(() => {
  mounted.forEach((w) => w.unmount())
  mounted.length = 0
  vi.unstubAllGlobals()
})

const mountPage = async () => {
  const wrapper = mount(SubscriptionSettings, { attachTo: document.body })
  mounted.push(wrapper)
  await flushPromises()
  return wrapper
}

const card = (wrapper, name) => wrapper.find(`[data-test="${name}"]`)
const textareaOf = (wrapper, name) => card(wrapper, name).find('textarea')
const buttonOf = (el, text) => el.findAll('button').find((b) => b.text().includes(text))
const saveButton = (wrapper) =>
  wrapper.findAll('.sub-settings-actions button').find((b) => b.text().includes('保存'))

const inputText = async (el, value) => {
  await el.setValue(value)
  await flushPromises()
}

describe('SubscriptionSettings.vue — 模板区结构', () => {
  it('渲染 Clash / sing-box / Xray 三张卡，Xray 不给编辑框', async () => {
    const wrapper = await mountPage()

    expect(card(wrapper, 'tpl-clash').exists()).toBe(true)
    expect(card(wrapper, 'tpl-singbox').exists()).toBe(true)
    expect(card(wrapper, 'tpl-xray').exists()).toBe(true)
    // Clash / sing-box 各有编辑器，Xray 明确没有
    expect(textareaOf(wrapper, 'tpl-clash').exists()).toBe(true)
    expect(textareaOf(wrapper, 'tpl-singbox').exists()).toBe(true)
    expect(card(wrapper, 'tpl-xray').find('textarea').exists()).toBe(false)
    expect(card(wrapper, 'tpl-xray').text()).toContain('没有模板概念')
  })

  it('空值语义写明了：留空 = 内置默认', async () => {
    const wrapper = await mountPage()
    expect(card(wrapper, 'sub-templates').text()).toContain('留空 = 使用内置默认模板')
    expect(card(wrapper, 'tpl-clash').text()).toContain('当前：内置默认模板')
    expect(card(wrapper, 'tpl-singbox').text()).toContain('当前：内置默认模板')
  })

  it('载入已保存的自定义模板后显示「当前：自定义模板」', async () => {
    adminApi.getSubscriptionSettings = vi.fn(() =>
      Promise.resolve({ ...SETTINGS, sub_clash_template: 'proxies: {{proxies}}\n' }),
    )
    const wrapper = await mountPage()

    expect(textareaOf(wrapper, 'tpl-clash').element.value).toBe('proxies: {{proxies}}\n')
    expect(card(wrapper, 'tpl-clash').text()).toContain('当前：自定义模板')
    expect(card(wrapper, 'tpl-singbox').text()).toContain('当前：内置默认模板')
  })
})

describe('SubscriptionSettings.vue — 载入默认模板', () => {
  it('Clash「载入默认」打 clash-template，填进 Clash 编辑器', async () => {
    const wrapper = await mountPage()
    await buttonOf(card(wrapper, 'tpl-clash'), '载入默认').trigger('click')
    await flushPromises()

    expect(adminApi.getDefaultClashTemplate).toHaveBeenCalledTimes(1)
    expect(adminApi.getDefaultSingboxTemplate).not.toHaveBeenCalled()
    expect(textareaOf(wrapper, 'tpl-clash').element.value).toBe(DEFAULT_CLASH)
    expect(textareaOf(wrapper, 'tpl-singbox').element.value).toBe('')
  })

  it('sing-box「载入默认」打 singbox-template，填进 sing-box 编辑器', async () => {
    const wrapper = await mountPage()
    await buttonOf(card(wrapper, 'tpl-singbox'), '载入默认').trigger('click')
    await flushPromises()

    expect(adminApi.getDefaultSingboxTemplate).toHaveBeenCalledTimes(1)
    expect(adminApi.getDefaultClashTemplate).not.toHaveBeenCalled()
    expect(textareaOf(wrapper, 'tpl-singbox').element.value).toBe(DEFAULT_SINGBOX)
  })

  it('载入默认失败给错误提示，不写坏编辑器', async () => {
    adminApi.getDefaultSingboxTemplate = vi.fn(() => Promise.reject({ message: 'boom' }))
    const wrapper = await mountPage()
    await buttonOf(card(wrapper, 'tpl-singbox'), '载入默认').trigger('click')
    await flushPromises()

    expect(toast.error).toHaveBeenCalledWith('读取默认模板失败')
    expect(textareaOf(wrapper, 'tpl-singbox').element.value).toBe('')
  })

  it('「清空（用默认）」把编辑器恢复为空', async () => {
    const wrapper = await mountPage()
    const ta = textareaOf(wrapper, 'tpl-clash')
    await inputText(ta, 'proxies: {{proxies}}\n')
    expect(card(wrapper, 'tpl-clash').text()).toContain('当前：自定义模板')

    await buttonOf(card(wrapper, 'tpl-clash'), '清空').trigger('click')
    await flushPromises()

    expect(textareaOf(wrapper, 'tpl-clash').element.value).toBe('')
    expect(card(wrapper, 'tpl-clash').text()).toContain('当前：内置默认模板')
  })
})

describe('SubscriptionSettings.vue — sing-box 实时校验', () => {
  it('默认模板（合法 JSON + 占位符）显示结构正常，占位符状态都是 ✓', async () => {
    const wrapper = await mountPage()
    await buttonOf(card(wrapper, 'tpl-singbox'), '载入默认').trigger('click')
    await flushPromises()

    const el = card(wrapper, 'tpl-singbox')
    expect(el.find('.tpl-editor-status--ok').exists()).toBe(true)
    expect(el.find('.tpl-editor-status--error').exists()).toBe(false)
    expect(el.text()).toContain('__ALL__ ✓')
    expect(el.text()).toContain('__TAGS__ ✓')
  })

  it('JSON 写坏 → 红字带行号，保存被禁用', async () => {
    const wrapper = await mountPage()
    await inputText(textareaOf(wrapper, 'tpl-singbox'), '{\n  "outbounds": [\n    "__ALL__" tag\n  ]\n}')

    const err = card(wrapper, 'tpl-singbox').find('.tpl-editor-status--error')
    expect(err.exists()).toBe(true)
    expect(err.text()).toContain('第 3 行')
    expect(textareaOf(wrapper, 'tpl-singbox').classes()).toContain('tpl-editor-textarea--invalid')
    expect(saveButton(wrapper).attributes('disabled')).toBeDefined()
  })

  it('缺占位符 → 提示要 __ALL__ / __TAGS__', async () => {
    const wrapper = await mountPage()
    await inputText(textareaOf(wrapper, 'tpl-singbox'), '{"outbounds":[]}')

    const err = card(wrapper, 'tpl-singbox').find('.tpl-editor-status--error')
    expect(err.text()).toContain('__ALL__')
    expect(err.text()).toContain('__TAGS__')
  })

  it('占位符快捷按钮在光标处插入', async () => {
    const wrapper = await mountPage()
    const ta = textareaOf(wrapper, 'tpl-singbox')
    await inputText(ta, '{"outbounds": []}')
    ta.element.focus()
    ta.element.setSelectionRange(15, 15) // 就在 [] 中间（[ 在 14，] 在 15）

    await card(wrapper, 'tpl-singbox').find('[data-test="insert-all"]').trigger('click')
    await flushPromises()

    expect(ta.element.value).toBe('{"outbounds": ["__ALL__"]}')
    expect(card(wrapper, 'tpl-singbox').text()).toContain('__ALL__ ✓')

    // 再插 __TAGS__：光标现在在 __ALL__ 之后、] 之前（] 在 24）
    ta.element.setSelectionRange(24, 24)
    await card(wrapper, 'tpl-singbox').find('[data-test="insert-tags"]').trigger('click')
    await flushPromises()
    expect(ta.element.value).toBe('{"outbounds": ["__ALL__""__TAGS__"]}')
  })
})

describe('SubscriptionSettings.vue — 保存', () => {
  it('把两个模板一起 PUT', async () => {
    const wrapper = await mountPage()
    await inputText(textareaOf(wrapper, 'tpl-clash'), 'proxies: {{proxies}}\n')
    await inputText(textareaOf(wrapper, 'tpl-singbox'), '{"outbounds":["__ALL__"]}')

    await saveButton(wrapper).trigger('click')
    await flushPromises()

    expect(adminApi.updateSubscriptionSettings).toHaveBeenCalledTimes(1)
    const payload = adminApi.updateSubscriptionSettings.mock.calls[0][0]
    expect(payload.sub_clash_template).toBe('proxies: {{proxies}}\n')
    expect(payload.sub_singbox_template).toBe('{"outbounds":["__ALL__"]}')
    expect(toast.success).toHaveBeenCalledWith('保存成功')
  })

  it('模板留空时提交空串（= 后端用内置默认）', async () => {
    const wrapper = await mountPage()
    await saveButton(wrapper).trigger('click')
    await flushPromises()

    const payload = adminApi.updateSubscriptionSettings.mock.calls[0][0]
    expect(payload.sub_clash_template).toBe('')
    expect(payload.sub_singbox_template).toBe('')
  })

  it('前端校验不过时保存按钮禁用，点也不发请求', async () => {
    const wrapper = await mountPage()
    await inputText(textareaOf(wrapper, 'tpl-singbox'), '{"outbounds":[]}')

    expect(saveButton(wrapper).attributes('disabled')).toBeDefined()
    await saveButton(wrapper).trigger('click')
    await flushPromises()

    expect(adminApi.updateSubscriptionSettings).not.toHaveBeenCalled()
    expect(wrapper.find('.sub-settings-save-hint--error').exists()).toBe(true)
  })

  it('后端 400 的 msg 原样展示', async () => {
    adminApi.updateSubscriptionSettings = vi.fn(() =>
      Promise.reject({ message: 'YAML 语法错误：line 3: did not find expected key' }),
    )
    const wrapper = await mountPage()
    await saveButton(wrapper).trigger('click')
    await flushPromises()

    expect(toast.error).toHaveBeenCalledWith('YAML 语法错误：line 3: did not find expected key')
  })
})

describe('SubscriptionSettings.vue — Clash 预览', () => {
  it('预览把 {{proxies}} 换成示例节点，站点标题沿用表单值', async () => {
    const wrapper = await mountPage()
    await buttonOf(card(wrapper, 'tpl-clash'), '载入默认').trigger('click')
    await flushPromises()
    await buttonOf(card(wrapper, 'tpl-clash'), '预览').trigger('click')
    await flushPromises()

    const pre = document.body.querySelector('.sub-template-preview')
    expect(pre).not.toBeNull()
    expect(pre.textContent).toContain('proxies:')
    expect(pre.textContent).toContain('香港 01')
    expect(pre.textContent).toContain('MATCH,Proxy')
    expect(pre.textContent).not.toContain('{{proxies}}')
  })

  it('模板留空时预览弹窗不渲空白块，改为说明「会用内置默认」', async () => {
    const wrapper = await mountPage()
    await buttonOf(card(wrapper, 'tpl-clash'), '预览').trigger('click')
    await flushPromises()

    expect(document.body.querySelector('.sub-template-preview')).toBeNull()
    const dialog = document.body.querySelector('.ch-modal-card')
    expect(dialog.textContent).toContain('内置默认模板')
  })
})
