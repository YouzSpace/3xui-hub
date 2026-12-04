import { describe, it, expect } from 'vitest'
import {
  emptyForm,
  formFromInbound,
  splitList,
} from '@/composables/inboundFormModel'
import { buildInboundPayload } from '@/composables/inboundPayload'

/**
 * REALITY 备用目标（target_spares，issue #174-A）：
 *   ① 表单默认与编辑回填形状是 [{dest, server_name}]；
 *   ② 提交时剔除空 dest、最多 3 条；
 *   ③ 非 reality 入站不提交 target_spares。
 */

const realityFlags = {
  isReality: { value: true },
  isWs: { value: false },
  isXhttp: { value: false },
  isHttpupgrade: { value: false },
  isTls: { value: false },
  isSs: { value: false },
  isProxyProto: { value: false },
  isTunnel: { value: false },
  isWg: { value: false },
  isHy: { value: false },
}

describe('REALITY 备用目标 target_spares', () => {
  it('emptyForm 默认是空数组', () => {
    expect(emptyForm().target_spares).toEqual([])
  })

  it('formFromInbound 回填对象数组；缺失时为空数组', () => {
    const filled = formFromInbound({
      protocol: 'vless',
      security: 'reality',
      target_spares: [{ dest: 's1.com:443', server_name: 's1.com' }, { dest: 's2.com:443' }],
    })
    expect(filled.target_spares).toEqual([
      { dest: 's1.com:443', server_name: 's1.com' },
      { dest: 's2.com:443', server_name: '' },
    ])
    const bare = formFromInbound({ protocol: 'vless', security: 'reality' })
    expect(bare.target_spares).toEqual([])
  })

  it('提交时剔除空 dest、trim、最多 3 条', () => {
    const form = {
      value: {
        ...emptyForm(),
        protocol: 'vless',
        security: 'reality',
        dest: 'main.com:443',
        target_spares: [
          { dest: ' s1.com:443 ', server_name: ' s1.com ' },
          { dest: '', server_name: 'ignored' },
          { dest: 's2.com:443', server_name: '' },
          { dest: 's3.com:443', server_name: '' },
          { dest: 's4.com:443', server_name: '' },
        ],
      },
    }
    const payload = buildInboundPayload(form, realityFlags)
    expect(payload.target_spares).toEqual([
      { dest: 's1.com:443', server_name: 's1.com' },
      { dest: 's2.com:443', server_name: '' },
      { dest: 's3.com:443', server_name: '' },
    ])
  })

  it('非 reality 入站不带 target_spares', () => {
    const form = {
      value: {
        ...emptyForm(),
        protocol: 'vless',
        security: 'tls',
        target_spares: [{ dest: 's1.com:443' }],
      },
    }
    const payload = buildInboundPayload(
      form,
      { ...realityFlags, isReality: { value: false }, isTls: { value: true } },
      { pemCertId: { value: 9 } },
    )
    expect(payload.target_spares).toBeUndefined()
  })

  it('splitList 仍按逗号/空白拆分（回归保护）', () => {
    expect(splitList('a.com, b.com，c.com')).toEqual(['a.com', 'b.com', 'c.com'])
  })
})
