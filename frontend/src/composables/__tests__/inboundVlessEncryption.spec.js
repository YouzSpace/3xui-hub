import { describe, it, expect } from 'vitest'
import { emptyForm, formFromInbound } from '@/composables/inboundFormModel'
import { buildInboundPayload } from '@/composables/inboundPayload'

const DEC = 'mlkem768x25519plus.native.600s.server-seed'
const ENC = 'mlkem768x25519plus.native.0rtt.client-public'

const flags = () => ({
  isReality: { value: false },
  isWs: { value: false },
  isXhttp: { value: false },
  isHttpupgrade: { value: false },
  isTls: { value: false },
  isSs: { value: false },
  isProxyProto: { value: false },
  isTunnel: { value: false },
  isWg: { value: false },
  isHy: { value: false },
})

const formOf = (patch) => ({ value: { ...emptyForm(), ...patch } })

describe('VLESS Encryption — 表单默认值与回填', () => {
  it('新建默认 decryption / encryption 都是 none', () => {
    const form = emptyForm()
    expect(form.vless_decryption).toBe('none')
    expect(form.vless_encryption).toBe('none')
  })

  it('编辑回填接口返回的两个字段', () => {
    const form = formFromInbound({
      protocol: 'vless',
      vless_decryption: DEC,
      vless_encryption: ENC,
    })
    expect(form.vless_decryption).toBe(DEC)
    expect(form.vless_encryption).toBe(ENC)
  })

  it('老数据缺字段时回填 none', () => {
    const form = formFromInbound({ protocol: 'vless' })
    expect(form.vless_decryption).toBe('none')
    expect(form.vless_encryption).toBe('none')
  })
})

describe('VLESS Encryption — 提交 payload', () => {
  it('VLESS 提交 decryption 与 encryption（并归一化空白）', () => {
    const payload = buildInboundPayload(
      formOf({ protocol: 'vless', vless_decryption: ` ${DEC} `, vless_encryption: ENC }),
      flags(),
    )
    expect(payload.decryption).toBe(DEC)
    expect(payload.encryption).toBe(ENC)
  })

  it('VLESS 留空 / none 提交 none', () => {
    const payload = buildInboundPayload(
      formOf({ protocol: 'vless', vless_decryption: '', vless_encryption: 'none' }),
      flags(),
    )
    expect(payload.decryption).toBe('none')
    expect(payload.encryption).toBe('none')
  })

  it('非 VLESS 不提交 decryption / encryption', () => {
    for (const protocol of ['vmess', 'trojan', 'shadowsocks']) {
      const payload = buildInboundPayload(formOf({ protocol }), flags())
      expect('decryption' in payload).toBe(false)
      expect('encryption' in payload).toBe(false)
    }
  })
})
