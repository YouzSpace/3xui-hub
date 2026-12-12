import { describe, it, expect } from 'vitest'
import { emptyForm, formFromInbound } from '@/composables/inboundFormModel'
import { buildInboundPayload } from '@/composables/inboundPayload'

/**
 * TLS 入站参数（对齐 3x-ui TlsStreamSettingsSchema）的提交口径。
 *
 * 要钉死三条：
 *  ① 新建入站、什么都没填 → payload 里不出现任何 tls_* 可选键（后端不落键，内核默认）；
 *  ② 编辑老入站、表单原样保存 → 同样一个可选键都不出现（任务硬指标：不自动写入
 *     minVersion / maxVersion / alpn）；
 *  ③ 显式填了 → 只提交填了的那些；回显的非空值原样带回。
 */

const tlsFlags = () => ({
  isReality: { value: false },
  isWs: { value: false },
  isXhttp: { value: false },
  isHttpupgrade: { value: false },
  isTls: { value: true },
  isSs: { value: false },
  isProxyProto: { value: false },
  isTunnel: { value: false },
  isWg: { value: false },
  isHy: { value: false },
})

const formOf = (patch) => ({ value: { ...emptyForm(), ...patch } })

// buildInboundPayload 的第三个参数（选项）；isTls 分支会读 pemCertId.value。
const opts = () => ({ pemCertId: { value: null } })

const OPTIONAL_KEYS = [
  'tls_min_version',
  'tls_max_version',
  'tls_alpn',
  'tls_reject_unknown_sni',
  'tls_disable_system_root',
  'tls_session_resumption',
  'tls_cipher_suites',
  'tls_ech_server_keys',
  'tls_ech_config_list',
  'tls_master_key_log',
  'tls_curve_preferences',
  'tls_fingerprint',
  'tls_pinned_peer_cert_sha256',
  'tls_verify_peer_cert_by_name',
]

const expectNoOptionalKeys = (payload) => {
  for (const key of OPTIONAL_KEYS) expect(payload).not.toHaveProperty(key)
}

describe('TLS 参数 — 新建时不凭空落键', () => {
  it('空表单（默认 = 跟随内核默认）不提交任何可选 tls_* 键', () => {
    const payload = buildInboundPayload(formOf({ protocol: 'vless', security: 'tls' }), tlsFlags(), opts())
    expectNoOptionalKeys(payload)
    expect(payload.tls_server_name).toBe('')
  })
})

describe('TLS 参数 — 编辑老入站不改配置', () => {
  it('老入站（库里只有 serverName）原样保存 → 不提交可选键', () => {
    const form = formOf(formFromInbound({ protocol: 'vless', security: 'tls', tls_server_name: 'a.example.com' }))
    const payload = buildInboundPayload(form, tlsFlags(), opts())
    expect(payload.tls_server_name).toBe('a.example.com')
    expectNoOptionalKeys(payload)
  })

  it('回显的 alpn 为空数组（库里没这个键）→ touched=false，不提交 alpn', () => {
    const filled = formFromInbound({ protocol: 'vless', security: 'tls', tls_alpn: [] })
    expect(filled.tls_alpn_touched).toBe(false)
    expectNoOptionalKeys(buildInboundPayload({ value: { ...emptyForm(), ...filled } }, tlsFlags(), opts()))
  })
})

describe('TLS 参数 — 显式值按请求提交', () => {
  it('版本 / alpn / 开关 / 高级项都填了 → 全部落到 payload', () => {
    const payload = buildInboundPayload(
      formOf({
        protocol: 'vless',
        security: 'tls',
        tls_min_version: '1.2',
        tls_max_version: '1.3',
        tls_alpn: ['h2'],
        tls_reject_unknown_sni: true,
        tls_cipher_suites: 'TLS_AES_128_GCM_SHA256',
        tls_fingerprint: 'chrome',
        tls_pinned_peer_cert_sha256: 'ab'.repeat(32),
        tls_verify_peer_cert_by_name: 'a.example.com',
      }),
      tlsFlags(),
      opts(),
    )
    expect(payload.tls_min_version).toBe('1.2')
    expect(payload.tls_max_version).toBe('1.3')
    expect(payload.tls_alpn).toEqual(['h2'])
    expect(payload.tls_reject_unknown_sni).toBe(true)
    expect(payload.tls_cipher_suites).toBe('TLS_AES_128_GCM_SHA256')
    expect(payload.tls_fingerprint).toBe('chrome')
    expect(payload.tls_pinned_peer_cert_sha256).toBe('ab'.repeat(32))
    expect(payload.tls_verify_peer_cert_by_name).toBe('a.example.com')
    // 没勾/没填的仍不出现
    expect(payload).not.toHaveProperty('tls_disable_system_root')
    expect(payload).not.toHaveProperty('tls_curve_preferences')
  })

  it('库里原本有 true 的开关，取消勾选后提交 false（真的能关掉）', () => {
    const form = formOf(
      formFromInbound({
        protocol: 'vless',
        security: 'tls',
        tls_reject_unknown_sni: true,
        tls_session_resumption: false,
      }),
    )
    expect(form.value.tls_bools_had_true).toBe(true)
    form.value.tls_reject_unknown_sni = false
    const payload = buildInboundPayload(form, tlsFlags(), opts())
    expect(payload.tls_reject_unknown_sni).toBe(false)
    expect(payload.tls_session_resumption).toBe(false)
  })
})
