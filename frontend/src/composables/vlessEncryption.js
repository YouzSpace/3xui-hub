/**
 * VLESS Encryption 前端纯函数：密钥类型识别、选项、生成结果选择。
 *
 * 后端返回 6 组 auth（X25519 / ML-KEM-768 × native / xorpub / random），
 * 前端只负责把「当前值」映射回下拉选项，并在生成后取出选中的那一组。
 */

export const VLESS_ENC_OPTIONS = [
  { label: 'X25519 · 经典加密', value: 'x25519' },
  { label: 'X25519 · xorpub', value: 'x25519_xorpub' },
  { label: 'X25519 · random', value: 'x25519_random' },
  { label: 'ML-KEM-768 · 后量子', value: 'mlkem768' },
  { label: 'ML-KEM-768 · xorpub', value: 'mlkem768_xorpub' },
  { label: 'ML-KEM-768 · random', value: 'mlkem768_random' },
]

export const normalizeVlessEncValue = (value) => {
  const text = String(value ?? '').trim()
  return !text || text === 'none' ? 'none' : text
}

/** 服务端 decryption 或客户端 encryption 任一不是 none 即视为已启用。 */
export const isVlessEncEnabled = (decryption, encryption) =>
  normalizeVlessEncValue(decryption) !== 'none' ||
  normalizeVlessEncValue(encryption) !== 'none'

/**
 * 从已保存的值识别 auth 类型。
 *
 * 格式：mlkem768x25519plus.<mode>.<ttl>.<key>
 * X25519 key 为 32 字节（base64url 43 字符），ML-KEM 种子/公钥更长（>60）。
 */
export function detectVlessEncAuthKind(value) {
  const raw = normalizeVlessEncValue(value)
  if (raw === 'none') return 'x25519'

  let mode = 'native'
  let key = raw
  const parts = raw.split('.')
  if (parts.length >= 4 && parts[0] === 'mlkem768x25519plus') {
    mode = parts[1] || 'native'
    key = parts.slice(3).join('.')
  } else {
    const dot = raw.lastIndexOf('.')
    if (dot >= 0) key = raw.slice(dot + 1)
  }

  const family = key.length > 60 ? 'mlkem768' : 'x25519'
  const suffix = mode === 'xorpub' ? '_xorpub' : mode === 'random' ? '_random' : ''
  return family + suffix
}

/** 按 id 取生成结果；后端异常时回退到第一组可用密钥。 */
export function pickVlessEncAuth(auths, kind) {
  const list = Array.isArray(auths) ? auths : []
  if (!list.length) return null
  const wanted = String(kind || 'x25519')
  const hit = list.find((item) => item && item.id === wanted) || list[0]
  if (!hit) return null
  const decryption = normalizeVlessEncValue(hit.decryption)
  const encryption = normalizeVlessEncValue(hit.encryption)
  if (decryption === 'none' && encryption === 'none') return null
  return { id: hit.id || wanted, decryption, encryption }
}
