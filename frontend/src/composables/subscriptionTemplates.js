/**
 * 订阅模板（Clash / sing-box）的前端侧纯函数。
 *
 * 后端才是权威：保存时 `updateSubscriptionSettings` 会再校验一次，写坏的模板
 * 直接 400 打回。这里的校验只负责「编辑期马上指出哪里错」，口径逐条对齐后端：
 *   - Clash：server/internal/subscription/clash_template.go（ValidateClashTemplate）
 *   - sing-box：server/internal/subscription/singbox_template.go（ValidateSingboxTemplate）
 *
 * Xray（base64）是纯链接列表，没有模板概念 —— 这里刻意不提供任何模板入口。
 *
 * 校验函数统一返回 { ok, message, line, lineText }：
 *   - ok=true 时其余字段为空/0；
 *   - line 是 1 起的行号（拿得到才给），lineText 是该行原文（截断到 160 字符），
 *     面板直接把它展示在错误下方，比只给一句英文报错好定位。
 */

/** sing-box 节点出站占位符（带引号，替换时连同引号一起换掉）。 */
export const SINGBOX_ALL_SLOT = '"__ALL__"'
/** sing-box 节点 tag 占位符（给 selector 用）。 */
export const SINGBOX_TAGS_SLOT = '"__TAGS__"'

/** Clash 节点列表占位符；{{app_name}} 是站点标题（可选）。 */
export const CLASH_PROXIES_SLOT = '{{proxies}}'
export const CLASH_APP_NAME_SLOT = '{{app_name}}'

/** Clash 模板体积上限，与后端 maxClashTemplateBytes（512 KiB）一致。 */
export const CLASH_TEMPLATE_MAX_BYTES = 512 * 1024

const OK = Object.freeze({ ok: true, message: '', line: null, lineText: '' })

/** 组装失败结果，顺带把出错行原文带出来。 */
function fail(src, message, line = null) {
  const lines = String(src || '').split('\n')
  const idx = line && line >= 1 ? line - 1 : -1
  const lineText = idx >= 0 && lines[idx] != null ? lines[idx].trim().slice(0, 160) : ''
  return { ok: false, message, line: line || null, lineText }
}

/** 1 起行号：position 是 0 起的字符偏移。 */
function lineOfPosition(src, position) {
  return String(src).slice(0, position).split('\n').length
}

/** 把 JSON.parse 的英文报错压成一句中文，并尽量带出行号。 */
function describeJsonError(e, original, probe) {
  const src = String(original || '')
  const raw = String((e && e.message) || '')
  const pm = raw.match(/at position (\d+)/)

  // 报错位置后面没有实质内容 = 文档被截断（Node 对缺收尾括号报的是
  // "Expected ',' or '}'" 而不是 "end of input"，只能按位置判断）。
  // 行号按「原文」算，别用探测串（__ALL__ → {} 会让位置对不上）。
  if (pm && String(probe || '').slice(Number(pm[1])).trim() === '') {
    return fail(src, 'JSON 不完整：少了收尾的 } 或 ]')
  }

  let line = null
  const lm = raw.match(/line (\d+) column (\d+)/)
  if (lm) {
    line = Number(lm[1])
  } else if (pm) {
    line = lineOfPosition(src, Number(pm[1]))
  }

  let message
  if (/end of json input/i.test(raw)) {
    message = 'JSON 不完整：少了收尾的 } 或 ]'
    if (line == null) line = String(src).split('\n').length
  } else if (/Expected double-quoted property name/i.test(raw)) {
    message = '属性名必须用双引号'
  } else if (/Expected ':' after property name/i.test(raw)) {
    message = '属性名后缺少冒号'
  } else if (/Expected ',' or '}'/i.test(raw)) {
    message = '缺少逗号，或对象括号不匹配'
  } else if (/Expected ',' or ']'/i.test(raw)) {
    message = '缺少逗号，或数组括号不匹配'
  } else if (/Unexpected non-whitespace character/i.test(raw)) {
    message = '多了字符（常见于漏写或多写逗号）'
  } else {
    const tm = raw.match(/Unexpected token '(.+?)'/)
    message = tm ? `多余的 ${tm[1]}` : 'JSON 语法错误'
  }
  return fail(src, message, line)
}

/**
 * 校验 sing-box 模板。留空 = 用内置默认（合法）。
 *
 * 对齐后端两条硬要求：至少一个（带引号的）占位符；替换占位符后必须是 JSON 对象。
 */
export function validateSingboxTemplate(text) {
  const src = String(text || '')
  if (src.trim() === '') return { ...OK }

  const hasAll = src.includes(SINGBOX_ALL_SLOT)
  const hasTags = src.includes(SINGBOX_TAGS_SLOT)
  if (!hasAll && !hasTags) {
    if (/__ALL__|__TAGS__/.test(src)) {
      return fail(src, '占位符必须带引号：写成 "__ALL__" 或 "__TAGS__"')
    }
    return fail(src, '缺少占位符：模板里至少要有 "__ALL__" 或 "__TAGS__"，节点会替换到这里')
  }

  // 与后端同一套探测替换：占位符是数组元素位置，__ALL__ → {}、__TAGS__ → ""。
  const probe = src.split(SINGBOX_ALL_SLOT).join('{}').split(SINGBOX_TAGS_SLOT).join('""')
  let value
  try {
    value = JSON.parse(probe)
  } catch (e) {
    return describeJsonError(e, src, probe)
  }
  if (value === null || typeof value !== 'object' || Array.isArray(value)) {
    return fail(src, '模板必须是一个 JSON 对象（不能是数组或标量），检查最外层是不是 { }')
  }
  return { ...OK }
}

/**
 * 校验 Clash 模板的「结构前提」。留空 = 用内置默认（合法）。
 *
 * 前端不做 YAML 解析（没引依赖，也不该为了一句提示引），只查后端同样会拦的两条：
 * 体积上限、{{proxies}} 占位符。YAML 语法错误交给保存时的后端 400。
 */
export function validateClashTemplate(text) {
  const src = String(text || '')
  if (src.trim() === '') return { ...OK }

  // 按 UTF-8 字节算，和 Go 的 len(string) 一致（中文模板别被字符数骗了）。
  const bytes = new TextEncoder().encode(src).length
  if (bytes > CLASH_TEMPLATE_MAX_BYTES) {
    return fail(src, `模板超过 ${CLASH_TEMPLATE_MAX_BYTES >> 10} KB 上限`)
  }
  if (!src.includes(CLASH_PROXIES_SLOT)) {
    return fail(src, '缺少 {{proxies}} 占位符：节点不会出现在订阅里')
  }
  return { ...OK }
}

/** 统计模板里出现的占位符（编辑器状态行展示用）。 */
export function singboxSlotsIn(text) {
  const src = String(text || '')
  return {
    all: src.includes(SINGBOX_ALL_SLOT),
    tags: src.includes(SINGBOX_TAGS_SLOT),
  }
}

/**
 * 在光标处插入一段文本（替换选区）。
 *
 * 快捷按钮「插入 __ALL__」用它：模板结构千差万别，只有光标位置是确定的。
 */
export function insertAtCursor(text, start, end, snippet) {
  const src = String(text || '')
  // 没给光标（测试 / 非 textarea 场景）= 追加到末尾。
  const from = start == null
    ? src.length
    : Math.max(0, Math.min(Number(start) || 0, src.length))
  const to = Math.max(from, Math.min(end == null ? from : Number(end) || from, src.length))
  const next = src.slice(0, from) + snippet + src.slice(to)
  return { text: next, cursor: from + snippet.length }
}

/** 预览用的示例节点段：只演示渲染效果，真订阅里是用户的真实节点。 */
export const CLASH_SAMPLE_PROXIES =
  'proxies:\n' +
  '  - {name: "香港 01", type: vless, server: hk1.example.com, port: 443, uuid: 00000000-0000-0000-0000-000000000001, tls: true, servername: hk1.example.com, network: ws}\n' +
  '  - {name: "日本 01", type: trojan, server: jp1.example.com, port: 443, password: example, sni: jp1.example.com, network: grpc}\n'

/**
 * 把 Clash 模板渲染成预览文本。
 *
 * 只做模板的两处替换（{{proxies}} / {{app_name}}），不展开 regex 代理组 —— 那一步
 * 依赖真实节点名，预览里没有，展开反而会误导。预览的意义是让管理员看清
 * 「我写的结构 + 节点会落在哪一段」。
 */
export function renderClashPreview(templateText, appName = '') {
  const name = String(appName || '').trim() || 'ControlHub'
  return String(templateText || '')
    .split(CLASH_PROXIES_SLOT).join(CLASH_SAMPLE_PROXIES)
    .split(CLASH_APP_NAME_SLOT).join(name)
}
