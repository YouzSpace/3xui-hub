/**
 * 订阅模板前端校验（composables/subscriptionTemplates.js）。
 *
 * 这些规则是后端 ValidateClashTemplate / ValidateSingboxTemplate 的镜像：
 * 编辑器里先拦一次只是为了即时反馈，口径必须逐条对上 —— 否则会出现
 * 「前端说没事、保存被 400」或者反过来「前端拦住、后端本来能过」。
 */
import { describe, it, expect } from 'vitest'
import {
  CLASH_TEMPLATE_MAX_BYTES,
  SINGBOX_ALL_SLOT,
  SINGBOX_TAGS_SLOT,
  insertAtCursor,
  renderClashPreview,
  singboxSlotsIn,
  validateClashTemplate,
  validateSingboxTemplate,
} from '@/composables/subscriptionTemplates'

// 与后端 DefaultSingboxTemplate 同结构的最小模板。
const SINGBOX_MIN = `{
  "log": { "level": "warn", "timestamp": true },
  "outbounds": [
    { "type": "direct", "tag": "direct" },
    { "type": "selector", "tag": "proxy", "outbounds": ["direct", "__TAGS__"] },
    "__ALL__"
  ],
  "route": { "final": "proxy" }
}
`

describe('validateSingboxTemplate', () => {
  it('留空 = 用内置默认，合法', () => {
    expect(validateSingboxTemplate('')).toEqual({ ok: true, message: '', line: null, lineText: '' })
    expect(validateSingboxTemplate('   \n  ').ok).toBe(true)
  })

  it('默认结构（两个占位符）合法', () => {
    expect(validateSingboxTemplate(SINGBOX_MIN).ok).toBe(true)
  })

  it('只有一个占位符也合法（允许只用 __ALL__ 或 __TAGS__）', () => {
    expect(validateSingboxTemplate('{"outbounds":["__ALL__"]}').ok).toBe(true)
    expect(validateSingboxTemplate('{"outbounds":["__TAGS__"]}').ok).toBe(true)
  })

  it('没有占位符 → 拒绝，并说明要有 __ALL__ / __TAGS__', () => {
    const r = validateSingboxTemplate('{"outbounds":[]}')
    expect(r.ok).toBe(false)
    expect(r.message).toContain('__ALL__')
    expect(r.message).toContain('__TAGS__')
  })

  it('占位符没带引号 → 单独提示「必须带引号」', () => {
    const r = validateSingboxTemplate('{"outbounds":[__ALL__]}')
    expect(r.ok).toBe(false)
    expect(r.message).toContain('引号')
  })

  it('JSON 语法错误带行号与原行文本', () => {
    const src = '{\n  "outbounds": [\n    { "type": "direct" tag: "x" },\n    "__ALL__"\n  ]\n}'
    const r = validateSingboxTemplate(src)
    expect(r.ok).toBe(false)
    expect(r.line).toBe(3)
    expect(r.lineText).toContain('direct')
  })

  it('去掉收尾括号 → 提示 JSON 不完整', () => {
    const r = validateSingboxTemplate('{"outbounds":["__ALL__"]')
    expect(r.ok).toBe(false)
    expect(r.message).toContain('不完整')
  })

  it('顶层是数组 → 拒绝（必须是 JSON 对象）', () => {
    const r = validateSingboxTemplate('["__ALL__"]')
    expect(r.ok).toBe(false)
    expect(r.message).toContain('对象')
  })

  it('整个文件就是一个占位符字符串 → 与后端一致地放行（替换后是空对象）', () => {
    // 后端 ValidateSingboxTemplate 也是「替换占位符后再解析」，
    // "__ALL__" 替换成 {} 后是合法对象，两边口径一致，这里不额外加严。
    expect(validateSingboxTemplate('"__ALL__"').ok).toBe(true)
  })

  it('占位符探测替换后仍必须能被解析（重复占位符也一样）', () => {
    // __ALL__ 作为数组元素两次：替换成 {} 后仍是合法数组
    expect(validateSingboxTemplate('{"a":["__ALL__","__ALL__"],"b":["__TAGS__"]}').ok).toBe(true)
  })
})

describe('validateClashTemplate', () => {
  it('留空 = 用内置默认，合法', () => {
    expect(validateClashTemplate('').ok).toBe(true)
  })

  it('含 {{proxies}} 即通过前端结构检查', () => {
    expect(validateClashTemplate('proxies: {{proxies}}\nrules:\n  - MATCH,Proxy\n').ok).toBe(true)
  })

  it('缺 {{proxies}} → 拒绝并说明节点不会出现', () => {
    const r = validateClashTemplate('rules:\n  - MATCH,DIRECT\n')
    expect(r.ok).toBe(false)
    expect(r.message).toContain('{{proxies}}')
  })

  it('超过 512 KB 上限 → 拒绝（按 UTF-8 字节算）', () => {
    // 全是多字节字符，字符数不到上限、字节数超了，验证不是按 length 算的
    const big = '{{proxies}}\n' + '中'.repeat(Math.ceil(CLASH_TEMPLATE_MAX_BYTES / 3))
    expect(big.length).toBeLessThanOrEqual(CLASH_TEMPLATE_MAX_BYTES)
    const r = validateClashTemplate(big)
    expect(r.ok).toBe(false)
    expect(r.message).toContain('KB')
  })
})

describe('singboxSlotsIn / insertAtCursor / renderClashPreview', () => {
  it('singboxSlotsIn 报告两个占位符是否存在', () => {
    expect(singboxSlotsIn(SINGBOX_MIN)).toEqual({ all: true, tags: true })
    expect(singboxSlotsIn('{"a":["__ALL__"]}')).toEqual({ all: true, tags: false })
    expect(singboxSlotsIn('')).toEqual({ all: false, tags: false })
  })

  it('insertAtCursor 在光标处插入并返回新光标', () => {
    const r = insertAtCursor('ab', 1, 1, 'XY')
    expect(r.text).toBe('aXYb')
    expect(r.cursor).toBe(3)
  })

  it('insertAtCursor 非数字/越界光标安全降级', () => {
    expect(insertAtCursor('abc', undefined, undefined, 'Z').text).toBe('abcZ')
    expect(insertAtCursor('abc', 99, 99, 'Z').text).toBe('abcZ')
  })

  it('renderClashPreview 替换节点段与站点标题', () => {
    const out = renderClashPreview('name: {{app_name}}\n{{proxies}}', '柚子云')
    expect(out).toContain('name: 柚子云')
    expect(out).toContain('proxies:')
    expect(out).toContain('香港 01')
    expect(out).not.toContain('{{proxies}}')
  })

  it('renderClashPreview 站点标题为空 → ControlHub', () => {
    expect(renderClashPreview('name: {{app_name}}', '')).toContain('name: ControlHub')
  })
})

describe('占位符常量与后端一致', () => {
  it('sing-box 占位符带引号', () => {
    expect(SINGBOX_ALL_SLOT).toBe('"__ALL__"')
    expect(SINGBOX_TAGS_SLOT).toBe('"__TAGS__"')
  })
})
