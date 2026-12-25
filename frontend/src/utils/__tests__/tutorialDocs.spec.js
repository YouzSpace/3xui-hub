import { describe, it, expect } from 'vitest'
import {
  docIconAttrs,
  excerptFromMarkdown,
  groupTutorials,
  normalizeCategory,
  renderTutorialMarkdown,
  searchTutorials,
  slugifyHeading,
} from '@/utils/tutorialDocs'

describe('tutorialDocs', () => {
  it('空分类归入默认分类', () => {
    expect(normalizeCategory('')).toBe('默认')
    expect(normalizeCategory('   ')).toBe('默认')
    expect(normalizeCategory(' 安卓 ')).toBe('安卓')
  })

  it('保持组内 sort/id 与组间 minSort 的既有排序口径', () => {
    const groups = groupTutorials([
      { id: 6, title: 'B2', category: 'B', sort: 210 },
      { id: 2, title: 'A2', category: 'A', sort: 20 },
      { id: 3, title: 'A1', category: 'A', sort: 10 },
      { id: 4, title: 'A3', category: 'A', sort: 10 },
      { id: 5, title: 'B1', category: 'B', sort: 110 },
      { id: 1, title: 'D1', category: '', sort: 5 },
    ])

    expect(groups.map((group) => group.label)).toEqual(['默认', 'A', 'B'])
    expect(groups[1].items.map((item) => item.id)).toEqual([3, 4, 2])
    expect(groups[2].items.map((item) => item.id)).toEqual([5, 6])
  })

  it('公开列表缺 sort 时保留分组首次出现顺序，组内按 id 稳定排列', () => {
    const groups = groupTutorials([
      { id: 9, title: 'B1', category: 'B' },
      { id: 7, title: 'A1', category: 'A' },
      { id: 8, title: 'A2', category: 'A' },
      { id: 6, title: 'B2', category: 'B' },
    ])

    expect(groups.map((group) => group.label)).toEqual(['B', 'A'])
    expect(groups[0].items.map((item) => item.id)).toEqual([6, 9])
    expect(groups[1].items.map((item) => item.id)).toEqual([7, 8])
  })

  it('Markdown 渲染生成唯一标题锚点并清理危险标签', () => {
    const result = renderTutorialMarkdown(
      '# 总览\n\n## 安装\n\n## 安装\n\n<script>alert(1)</script>\n\n### 配置',
    )

    expect(result.html).not.toContain('<script')
    expect(result.html).toContain('id="安装"')
    expect(result.html).toContain('id="安装-1"')
    expect(result.html).toContain('class="doc-heading-anchor"')
    expect(result.headings.map((item) => item.id)).toEqual(['安装', '安装-1', '配置'])
  })

  it('正文首个一级标题与页面标题相同时不重复渲染', () => {
    const result = renderTutorialMarkdown('# 安装教程\n\n## 开始', { omitLeadingTitle: '安装教程' })
    expect(result.html).not.toContain('<h1')
    expect(result.html).toContain('id="开始"')
  })

  it('独占段落的图片转为图文 figure，并保留深浅色双图与懒加载', () => {
    const result = renderTutorialMarkdown([
      '## 截图',
      '',
      '![浅色界面](/storage/light.webp)',
      '',
      '<img class="doc-img-light" src="/storage/light.webp" alt="浅色" />',
      '<img class="doc-img-dark" src="/storage/dark.webp" alt="深色" />',
    ].join('\n'))

    expect(result.html).toContain('<figure class="doc-figure">')
    expect(result.html).toContain('loading="lazy"')
    expect(result.html).toContain('decoding="async"')
    expect(result.html).toContain('class="doc-img-light"')
    expect(result.html).toContain('class="doc-img-dark"')
    expect(result.html).not.toContain('<p><img')
  })

  it('行内图片保持段落结构，不误转 figure', () => {
    const result = renderTutorialMarkdown('图标 <img src="/storage/icon.svg" alt="" /> 说明')
    expect(result.html).not.toContain('doc-figure')
    expect(result.html).toContain('loading="lazy"')
  })

  it('搜索结果优先标题命中，并支持多关键词', () => {
    const docs = [
      { id: 1, title: '节点说明', category: '基础', content: '这里提到 Windows 安装', sort: 10 },
      { id: 2, title: 'Windows 安装教程', category: '客户端', content: '节点导入方式', sort: 20 },
    ]

    expect(searchTutorials(docs, 'Windows')[0].id).toBe(2)
    expect(searchTutorials(docs, 'Windows 节点').map((item) => item.id)).toEqual([1, 2])
    expect(searchTutorials(docs, '不存在')).toEqual([])
  })

  it('摘要去掉常见 Markdown 标记并截断', () => {
    const text = excerptFromMarkdown('# 标题\n\n- [链接](https://example.com) 和 `代码`', 8)
    expect(text).toBe('链接 和 代码')
    expect(slugifyHeading('  安装 / 配置!  ')).toBe('安装-配置')
  })

  it('文档图标支持内置名与图片链接，留空时自动匹配', () => {
    expect(docIconAttrs({ title: 'Windows 安装' })).toEqual({ name: 'monitor', src: '' })
    expect(docIconAttrs({ title: '任意标题', icon: 'bookOpen' })).toEqual({ name: 'bookOpen', src: '' })
    expect(docIconAttrs({ title: '任意标题', icon: '/storage/icon.svg' })).toEqual({
      name: '',
      src: '/storage/icon.svg',
    })
    expect(docIconAttrs({ title: '任意标题', icon: 'https://cdn.example.com/a.webp?v=1' })).toEqual({
      name: '',
      src: 'https://cdn.example.com/a.webp?v=1',
    })
  })
})
