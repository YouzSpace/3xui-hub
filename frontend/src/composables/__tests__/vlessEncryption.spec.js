import { describe, it, expect } from 'vitest'
import {
  VLESS_ENC_OPTIONS,
  normalizeVlessEncValue,
  isVlessEncEnabled,
  detectVlessEncAuthKind,
  pickVlessEncAuth,
} from '@/composables/vlessEncryption'

const KEY_32 = 'A'.repeat(43) // 32 字节 base64url
const KEY_64 = 'A'.repeat(86) // 64 字节 base64url（ML-KEM-768 种子）
const KEY_1184 = 'A'.repeat(1579) // 1184 字节 base64url（ML-KEM-768 公钥）

const encOf = (mode, ttl, key) => `mlkem768x25519plus.${mode}.${ttl}.${key}`

describe('VLESS Encryption — 选项与归一化', () => {
  it('提供六种算法选项，id 与后端 auth 对齐', () => {
    expect(VLESS_ENC_OPTIONS.map((o) => o.value)).toEqual([
      'x25519',
      'x25519_xorpub',
      'x25519_random',
      'mlkem768',
      'mlkem768_xorpub',
      'mlkem768_random',
    ])
    expect(VLESS_ENC_OPTIONS.every((o) => o.label)).toBe(true)
  })

  it('空值、空白、none 都归一成 none', () => {
    expect(normalizeVlessEncValue('')).toBe('none')
    expect(normalizeVlessEncValue('   ')).toBe('none')
    expect(normalizeVlessEncValue(null)).toBe('none')
    expect(normalizeVlessEncValue(undefined)).toBe('none')
    expect(normalizeVlessEncValue('none')).toBe('none')
    expect(normalizeVlessEncValue(' none ')).toBe('none')
    expect(normalizeVlessEncValue('  abc  ')).toBe('abc')
  })

  it('服务端或客户端任一非 none 即视为已启用', () => {
    expect(isVlessEncEnabled('none', 'none')).toBe(false)
    expect(isVlessEncEnabled('', '   ')).toBe(false)
    expect(isVlessEncEnabled(encOf('native', '600s', KEY_32), 'none')).toBe(true)
    expect(isVlessEncEnabled('none', encOf('native', '0rtt', KEY_32))).toBe(true)
  })
})

describe('VLESS Encryption — 算法识别', () => {
  it('识别 X25519 的三种模式', () => {
    expect(detectVlessEncAuthKind(encOf('native', '0rtt', KEY_32))).toBe('x25519')
    expect(detectVlessEncAuthKind(encOf('xorpub', '600s', KEY_32))).toBe('x25519_xorpub')
    expect(detectVlessEncAuthKind(encOf('random', '0rtt', KEY_32))).toBe('x25519_random')
  })

  it('识别 ML-KEM-768 的三种模式（种子与公钥长度都认）', () => {
    expect(detectVlessEncAuthKind(encOf('native', '600s', KEY_64))).toBe('mlkem768')
    expect(detectVlessEncAuthKind(encOf('xorpub', '0rtt', KEY_1184))).toBe('mlkem768_xorpub')
    expect(detectVlessEncAuthKind(encOf('random', '600s', KEY_64))).toBe('mlkem768_random')
  })

  it('none / 空值回落 x25519', () => {
    expect(detectVlessEncAuthKind('none')).toBe('x25519')
    expect(detectVlessEncAuthKind('')).toBe('x25519')
    expect(detectVlessEncAuthKind(undefined)).toBe('x25519')
  })
})

describe('VLESS Encryption — 生成结果选择', () => {
  const auths = [
    { id: 'x25519', decryption: ' d1 ', encryption: ' e1 ' },
    { id: 'mlkem768', decryption: 'd2', encryption: 'e2' },
  ]

  it('按 id 选中对应 auth 并去除首尾空白', () => {
    expect(pickVlessEncAuth(auths, 'mlkem768')).toEqual({
      id: 'mlkem768',
      decryption: 'd2',
      encryption: 'e2',
    })
    expect(pickVlessEncAuth(auths, 'x25519')).toEqual({
      id: 'x25519',
      decryption: 'd1',
      encryption: 'e1',
    })
  })

  it('未知 id 回落第一组；空列表 / 全 none 返回 null', () => {
    expect(pickVlessEncAuth(auths, 'nope')).toEqual({
      id: 'x25519',
      decryption: 'd1',
      encryption: 'e1',
    })
    expect(pickVlessEncAuth([], 'x25519')).toBeNull()
    expect(pickVlessEncAuth(null, 'x25519')).toBeNull()
    expect(pickVlessEncAuth([{ id: 'x', decryption: 'none', encryption: 'none' }], 'x')).toBeNull()
  })
})
