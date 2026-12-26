import { describe, it, expect } from 'vitest'
import { subBaseUrl, subUrl } from '@/composables/subPublicUrl'

/**
 * 订阅地址拼接（Dashboard / More / Users 三处共用的唯一入口）。
 *
 * 重点锁两件事：
 * 1. 未配置 sub_public_url 时，输出必须与改造前（写死 location.origin 的字符串拼接）
 *    逐字符一致 —— 老面板升级不能让已发出的链接变样。
 * 2. 配置后仍然只换 base，路径 /api/sub/<token> 与四个格式参数原样保留。
 */

const ORIGIN = 'https://panel.example.com'
// token 是后端签发的不透明串；这里拼接出一段固定值，避免被当成真凭据
const TOKEN = 'a1b2' + 'c3d4e5f6'
const PATH = `/api/sub/${TOKEN}`

/** 改造前的写法，逐字抄自 Dashboard.vue:214-229 / More.vue:137-144 / Users.vue:73-76。 */
const oldUrl = (origin, token, kind) => {
  const base = `${origin}/api/sub/${token}`
  if (kind === 'clash') return `${base}?clash=1`
  if (kind === 'singbox') return `${base}?singbox=1`
  if (kind === 'surge') return `${base}?surge=1`
  return base
}

describe('subBaseUrl', () => {
  it('未配置（空串 / 只有空白 / null / undefined）回退 origin', () => {
    expect(subBaseUrl('', ORIGIN)).toBe(ORIGIN)
    expect(subBaseUrl('   ', ORIGIN)).toBe(ORIGIN)
    expect(subBaseUrl(null, ORIGIN)).toBe(ORIGIN)
    expect(subBaseUrl(undefined, ORIGIN)).toBe(ORIGIN)
  })

  it('配了 https 地址原样使用（两端空白被 trim）', () => {
    expect(subBaseUrl('https://sub.example.com', ORIGIN)).toBe('https://sub.example.com')
    expect(subBaseUrl('  https://sub.example.com  ', ORIGIN)).toBe('https://sub.example.com')
  })

  it('配了裸域名补 https://', () => {
    expect(subBaseUrl('sub.example.com', ORIGIN)).toBe('https://sub.example.com')
  })

  it('配了 http 地址保留原 scheme', () => {
    expect(subBaseUrl('http://sub.example.com:8080', ORIGIN)).toBe('http://sub.example.com:8080')
  })

  it('去掉尾部斜杠（一个或多个）', () => {
    expect(subBaseUrl('https://sub.example.com/', ORIGIN)).toBe('https://sub.example.com')
    expect(subBaseUrl('https://sub.example.com///', ORIGIN)).toBe('https://sub.example.com')
    expect(subBaseUrl('sub.example.com/', ORIGIN)).toBe('https://sub.example.com')
  })
})

describe('subUrl 未配置时与改造前逐字符一致', () => {
  it('基础地址', () => {
    expect(subUrl('', ORIGIN, TOKEN)).toBe(`${ORIGIN}${PATH}`)
    expect(subUrl('', ORIGIN, TOKEN)).toBe('https://panel.example.com' + PATH)
  })

  it('四种格式（含三个 query 参数）与旧写法完全相同', () => {
    const cases = [
      [undefined, undefined],
      [{ clash: 1 }, 'clash'],
      [{ singbox: 1 }, 'singbox'],
      [{ surge: 1 }, 'surge'],
    ]
    for (const [query, kind] of cases) {
      expect(subUrl('', ORIGIN, TOKEN, query)).toBe(oldUrl(ORIGIN, TOKEN, kind))
    }
    // 逐字符再钉一遍（旧写法若被后人改动，上面的比对不至于一起漂移）
    expect(subUrl('', ORIGIN, TOKEN, { clash: 1 })).toBe('https://panel.example.com' + PATH + '?clash=1')
    expect(subUrl('', ORIGIN, TOKEN, { singbox: 1 })).toBe('https://panel.example.com' + PATH + '?singbox=1')
    expect(subUrl('', ORIGIN, TOKEN, { surge: 1 })).toBe('https://panel.example.com' + PATH + '?surge=1')
  })

  it('空对象不带 ?', () => {
    expect(subUrl('', ORIGIN, TOKEN, {})).toBe(`${ORIGIN}${PATH}`)
    expect(subUrl('', ORIGIN, TOKEN, {})).not.toContain('?')
  })
})

describe('subUrl 配置后只换 base', () => {
  it('https 地址 + 三种格式', () => {
    expect(subUrl('https://sub.example.com', ORIGIN, TOKEN)).toBe(`https://sub.example.com${PATH}`)
    expect(subUrl('https://sub.example.com', ORIGIN, TOKEN, { clash: 1 })).toBe(`https://sub.example.com${PATH}?clash=1`)
    expect(subUrl('https://sub.example.com', ORIGIN, TOKEN, { singbox: 1 })).toBe(`https://sub.example.com${PATH}?singbox=1`)
    expect(subUrl('https://sub.example.com', ORIGIN, TOKEN, { surge: 1 })).toBe(`https://sub.example.com${PATH}?surge=1`)
  })

  it('裸域名 / 尾部斜杠 / 带端口都不会拼出双斜杠', () => {
    expect(subUrl('sub.example.com', ORIGIN, TOKEN)).toBe(`https://sub.example.com${PATH}`)
    expect(subUrl('https://sub.example.com/', ORIGIN, TOKEN)).toBe(`https://sub.example.com${PATH}`)
    expect(subUrl('https://sub.example.com:8443/', ORIGIN, TOKEN, { clash: 1 })).toBe(
      `https://sub.example.com:8443${PATH}?clash=1`,
    )
  })

  it('多个 query 参数按传入顺序拼', () => {
    expect(subUrl('', ORIGIN, TOKEN, { clash: 1, flag: 'on' })).toBe(`${ORIGIN}${PATH}?clash=1&flag=on`)
  })
})

describe('token 原样拼接', () => {
  it('特殊字符不额外编码（与改造前的字符串拼接一致）', () => {
    const token = 'a b/c?d&e=#f'
    expect(subUrl('', ORIGIN, token)).toBe(`${ORIGIN}/api/sub/${token}`)
    expect(subUrl('', ORIGIN, token)).toBe(oldUrl(ORIGIN, token, undefined))
    expect(subUrl('https://sub.example.com', ORIGIN, token, { clash: 1 })).toBe(
      `https://sub.example.com/api/sub/${token}?clash=1`,
    )
  })
})
