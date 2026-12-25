import DOMPurify from 'dompurify'
import { marked } from 'marked'

const LINK_ICON = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M9 17H7A5 5 0 0 1 7 7h2m6 0h2a5 5 0 1 1 0 10h-2m-7-5h8"/></svg>'

const CATEGORY_ICON_RULES = [
  [/常见|问题|FAQ|排查|故障|错误/i, 'helpCircle'],
  [/账号|账户|安全|订阅|套餐|续费|支付|订单|隐私/i, 'shieldCheck'],
  [/节点|网络|IP|IPv6|DNS|线路|地区|地区/i, 'globe'],
  [/客户端|软件|下载|安装|平台|Windows|macOS|Android|iOS|手机|电脑/i, 'layers'],
  [/快速|入门|开始|首页|基础/i, 'compass'],
  [/服务|运维|公告|条款|退款/i, 'server'],
  [/使用|教程|指南|文档/i, 'bookOpen'],
]

const DOC_ICON_RULES = [
  [/Windows|电脑|PC/i, 'monitor'],
  [/mac/i, 'laptop'],
  [/Android|安卓/i, 'smartphone'],
  [/iOS|iPhone|苹果|手机/i, 'smartphone'],
  [/Clash|FlClash|Mihomo/i, 'layers'],
  [/V2ray|Sing-?box|Shadowrocket|Surge|NekoBox/i, 'terminal'],
  [/常见|问题|FAQ|排查|故障/i, 'helpCircle'],
  [/节点|IPv6|网络|DNS|线路|延迟|IP/i, 'globe'],
  [/安全|2FA|密码|账户|账号/i, 'shieldCheck'],
  [/支付|订单|续费|套餐|购买/i, 'shieldCheck'],
  [/教程|指南|使用|文档/i, 'bookOpen'],
]

export function normalizeCategory(category) {
  return String(category || '').trim() || '默认'
}

/**
 * 与既有用户端/管理端保持完全一致的分组和排序口径：
 * 组内 sort 升序 + id 兜底；组间按组内最小 sort 升序。
 */
export function groupTutorials(list) {
  const map = new Map()
  for (const tutorial of list || []) {
    const category = normalizeCategory(tutorial.category)
    if (!map.has(category)) map.set(category, [])
    map.get(category).push(tutorial)
  }
  return Array.from(map.entries())
    .map(([label, items]) => {
      const sorted = items.slice().sort((a, b) => (a.sort ?? 0) - (b.sort ?? 0) || (a.id ?? 0) - (b.id ?? 0))
      return {
        label,
        category: label,
        items: sorted,
        minSort: sorted.length ? (sorted[0].sort ?? 0) : 0,
      }
    })
    .sort((a, b) => a.minSort - b.minSort)
}

export function flattenTutorialGroups(groups) {
  return (groups || []).flatMap((group) => group.items)
}

export function categoryIconName(category) {
  const text = normalizeCategory(category)
  const matched = CATEGORY_ICON_RULES.find(([pattern]) => pattern.test(text))
  return matched ? matched[1] : 'folder'
}

export function docIconName(title, category = '') {
  const text = `${title || ''} ${category || ''}`
  const matched = DOC_ICON_RULES.find(([pattern]) => pattern.test(text))
  return matched ? matched[1] : categoryIconName(category)
}

const ICON_URL_RE = /^(?:https?:\/\/|\/\/|\/|data:image\/)/i
const ICON_FILE_RE = /\.(?:svg|png|webp|jpe?g|gif|avif)(?:[?#].*)?$/i

/**
 * 单篇文档可自定义图标：既支持 DocIcon 内置名称，也支持图片链接。
 * 留空时沿用原来的标题/分类自动匹配，旧数据行为不变。
 */
export function docIconAttrs(doc) {
  const raw = String(doc?.icon || '').trim()
  if (!raw) return { name: docIconName(doc?.title, doc?.category), src: '' }
  if (ICON_URL_RE.test(raw) || ICON_FILE_RE.test(raw)) return { name: '', src: raw }
  return { name: raw, src: '' }
}

export function slugifyHeading(text) {
  return String(text || '')
    .trim()
    .toLowerCase()
    .replace(/[`~!@#$%^&*()_|+\-=?;:'",.<>{}[\]\\/]/g, '')
    .replace(/\s+/g, '-')
    .replace(/-+/g, '-')
    .replace(/^-|-$/g, '')
}

export function renderTutorialMarkdown(content, options = {}) {
  const parsed = marked.parse(content || '', { gfm: true, breaks: false })
  const safe = DOMPurify.sanitize(typeof parsed === 'string' ? parsed : String(parsed))
  if (typeof document === 'undefined') return { html: safe, headings: [] }

  const template = document.createElement('template')
  template.innerHTML = safe
  const omittedTitle = String(options.omitLeadingTitle || '').trim()
  const firstHeading = template.content.querySelector('h1')
  if (
    omittedTitle
    && firstHeading
    && template.content.firstElementChild === firstHeading
    && (firstHeading.textContent || '').trim() === omittedTitle
  ) {
    firstHeading.remove()
  }
  const used = new Map()
  const headings = []

  template.content.querySelectorAll('h1, h2, h3, h4').forEach((heading, index) => {
    const text = (heading.textContent || '').trim()
    const base = slugifyHeading(text) || `section-${index + 1}`
    const count = used.get(base) || 0
    used.set(base, count + 1)
    const id = count ? `${base}-${count}` : base
    const level = Number(heading.tagName.slice(1))

    heading.id = id
    heading.classList.add('doc-heading')
    if (level >= 2 && level <= 4) headings.push({ id, text, level })

    const anchor = document.createElement('a')
    anchor.className = 'doc-heading-anchor'
    anchor.href = `#${id}`
    anchor.setAttribute('aria-label', '链接到本节')
    anchor.innerHTML = LINK_ICON
    heading.prepend(anchor)
  })

  // 图片统一懒加载；独占一段的图片提升为 figure，移动端才能按参考站做
  // 全宽、圆角、带边框的图文卡片，同时保留作者手写的 light/dark 双图结构。
  template.content.querySelectorAll('img').forEach((img) => {
    img.setAttribute('loading', 'lazy')
    img.setAttribute('decoding', 'async')
    if (!img.hasAttribute('alt')) img.setAttribute('alt', '')
  })
  template.content.querySelectorAll('p').forEach((paragraph) => {
    const nodes = Array.from(paragraph.childNodes)
    const images = nodes.filter((node) => node.nodeType === 1 && node.tagName === 'IMG')
    if (!images.length) return
    const onlyImages = nodes.every((node) => (
      node.nodeType === 3 ? !node.textContent.trim() : node.nodeType === 1 && node.tagName === 'IMG'
    ))
    if (!onlyImages) return

    const figure = document.createElement('figure')
    figure.className = 'doc-figure'
    for (const image of images) figure.appendChild(image)
    paragraph.replaceWith(figure)
  })

  return { html: template.innerHTML, headings }
}

export function excerptFromMarkdown(content, maxLength = 96) {
  const text = String(content || '')
    .replace(/```[\s\S]*?```/g, ' ')
    .replace(/`([^`]+)`/g, '$1')
    .replace(/!\[[^\]]*\]\([^)]*\)/g, ' ')
    .replace(/\[([^\]]+)\]\([^)]*\)/g, '$1')
    .replace(/^\s*#{1,6}\s+[^\n]*(?:\r?\n)+/, '')
    .replace(/^#{1,6}\s+/gm, '')
    .replace(/^\s*[-*+]\s+/gm, '')
    .replace(/^\s*\d+\.\s+/gm, '')
    .replace(/[>*_~|]/g, ' ')
    .replace(/<[^>]+>/g, ' ')
    .replace(/\s+/g, ' ')
    .trim()
  if (text.length <= maxLength) return text
  return `${text.slice(0, maxLength).trim()}…`
}

export function searchTutorials(list, query) {
  const q = String(query || '').trim().toLowerCase()
  if (!q) return []
  const terms = q.split(/\s+/).filter(Boolean)
  const results = []

  for (const tutorial of list || []) {
    const title = String(tutorial.title || '').toLowerCase()
    const category = normalizeCategory(tutorial.category).toLowerCase()
    const content = String(tutorial.content || '').toLowerCase()
    const haystack = `${title}\n${category}\n${content}`
    if (!terms.every((term) => haystack.includes(term))) continue

    let score = 0
    for (const term of terms) {
      if (title.includes(term)) score += 12
      if (category.includes(term)) score += 6
      if (content.includes(term)) score += 1
    }
    results.push({ tutorial, score })
  }

  return results
    .sort((a, b) => b.score - a.score || (a.tutorial.sort ?? 0) - (b.tutorial.sort ?? 0))
    .map(({ tutorial }) => ({
      ...tutorial,
      excerpt: excerptFromMarkdown(tutorial.content, 110),
    }))
}

export function formatTutorialDate(value) {
  if (!value) return ''
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ''
  return date.toLocaleDateString('zh-CN', { year: 'numeric', month: 'long', day: 'numeric' })
}
