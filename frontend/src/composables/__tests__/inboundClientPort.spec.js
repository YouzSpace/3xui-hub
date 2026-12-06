import { describe, it, expect } from 'vitest'
import { emptyForm, formFromInbound } from '@/composables/inboundFormModel'
import { buildInboundPayload } from '@/composables/inboundPayload'
import { shareInfoOf, sharePortOf } from '@/composables/inboundShare'

/**
 * 入站「对外端口」client_port（入口网关 / CDN 前置端口）。
 *
 * 要钉死三条：
 *  1. 留空 = null 提交 = 沿用入站 port（老数据、老表单行为逐字节不变）；
 *  2. 填了 = 订阅/分享下发该端口，入站自己的 port 原样保留；
 *  3. 回填时 null 与缺省都当「没设」，不出现 0 这种会污染 payload 的值。
 *
 * 口径与后端 server/internal/subscription/xrayuri.go 的 subscriptionPort 一致。
 */

const NODE = { id: 1, name: '香港-01', host: 'hk.example.com' }

// 与 useInboundForm 传进去的 flags 同形（都是 ref 形态：.value）。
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

describe('client_port — 表单默认值与回填', () => {
  it('emptyForm 默认是空串（= 没设）', () => {
    expect(emptyForm().client_port).toBe('')
  })

  it('formFromInbound 回填有值的入站', () => {
    expect(formFromInbound({ protocol: 'vless', client_port: 30001 }).client_port).toBe(30001)
  })

  it('老数据（client_port 为 null / 缺字段）回填成空串，不是 0', () => {
    expect(formFromInbound({ protocol: 'vless', client_port: null }).client_port).toBe('')
    expect(formFromInbound({ protocol: 'vless' }).client_port).toBe('')
  })
})

describe('client_port — 提交 payload', () => {
  it('留空提交 null（后端据此沿用入站 port）', () => {
    const payload = buildInboundPayload(formOf({ client_port: '' }), flags())
    expect(payload.client_port).toBeNull()
  })

  it('填了数字就提交数字，入站 port 不受影响', () => {
    const payload = buildInboundPayload(formOf({ port: 443, client_port: 30001 }), flags())
    expect(payload.port).toBe(443)
    expect(payload.client_port).toBe(30001)
  })

  it('字符串数字也能提交成数字（输入框可能给字符串）', () => {
    const payload = buildInboundPayload(formOf({ client_port: '30002' }), flags())
    expect(payload.client_port).toBe(30002)
  })

  it('清空 = 真的落空（提交 null，不是沿用旧值）', () => {
    const payload = buildInboundPayload(formOf({ client_port: 30001 }), flags())
    expect(payload.client_port).toBe(30001)
    const cleared = buildInboundPayload(formOf({ client_port: '' }), flags())
    expect(cleared.client_port).toBeNull()
  })
})

describe('sharePortOf — 与订阅链接同口径', () => {
  it('没设对外端口 → 用入站 port', () => {
    expect(sharePortOf({ port: 443 })).toBe(443)
    expect(sharePortOf({ port: 443, client_port: null })).toBe(443)
    expect(sharePortOf({ port: 443, client_port: 0 })).toBe(443)
  })

  it('设了对外端口 → 用它，入站 port 不参与', () => {
    expect(sharePortOf({ port: 443, client_port: 30001 })).toBe(30001)
  })

  it('超出 1..65535 的脏值按没设处理（绝不产出非法链接）', () => {
    expect(sharePortOf({ port: 443, client_port: 70000 })).toBe(443)
    expect(sharePortOf({ port: 443, client_port: -1 })).toBe(443)
  })

  it('shareInfoOf 的 port 走同一口径，地址仍按 client_host 回落', () => {
    const info = shareInfoOf(
      { protocol: 'vless', port: 443, client_host: 'gw.example.com', client_port: 30001, network: 'tcp', security: 'tls' },
      NODE,
    )
    expect(info.host).toBe('gw.example.com')
    expect(info.port).toBe(30001)
  })

  it('老入站（没 client_port）分享出来的端口与改前一致', () => {
    const info = shareInfoOf({ protocol: 'vless', port: 8443, network: 'tcp', security: 'tls' }, NODE)
    expect(info.port).toBe(8443)
  })
})
