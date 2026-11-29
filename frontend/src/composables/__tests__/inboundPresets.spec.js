import { describe, it, expect } from 'vitest'
import {
  INBOUND_PRESETS,
  applyInboundPreset,
  isPresetActive,
  presetByKey,
} from '@/composables/inboundPresets'
import { REALITY_NETWORKS } from '@/composables/inboundFormModel'
import { DISPATCHABLE_PROTOCOLS, protocolSecurities } from '@/composables/clientMatrix'

/**
 * 入站表单的常用模板（对齐 FLYX 的 presets.ts）。
 *
 * 模板只是「预填几个字段」，但要是填出后端口后提交被后端 422 打回，那就比没有更糟。
 * 所以这里按后端协议注册表的规则逐条锁死：Reality 只能 vless + tcp/xhttp/grpc，
 * SS 固定 none + tcp，HY2 固定 hysteria + tls。
 */

describe('INBOUND_PRESETS 的合法性', () => {
  it('每套模板的协议都在可下发集合里', () => {
    for (const p of INBOUND_PRESETS) {
      expect(DISPATCHABLE_PROTOCOLS, `${p.key} 的协议 ${p.protocol}`).toContain(p.protocol)
    }
  })

  it('安全层必须是该协议本身允许的（与后端协议注册表同口径）', () => {
    for (const p of INBOUND_PRESETS) {
      expect(protocolSecurities(p.protocol), `${p.key} 的协议 ${p.protocol}`).toContain(p.security)
    }
  })

  it('Reality 只能是 vless，且传输落在 tcp / xhttp / grpc', () => {
    for (const p of INBOUND_PRESETS.filter((x) => x.security === 'reality')) {
      expect(p.protocol, `${p.key}`).toBe('vless')
      expect(REALITY_NETWORKS, `${p.key} 的传输 ${p.network}`).toContain(p.network)
    }
  })

  it('Shadowsocks 固定 tcp + none，Hysteria 固定 hysteria + tls', () => {
    for (const p of INBOUND_PRESETS.filter((x) => x.protocol === 'shadowsocks')) {
      expect(p.network).toBe('tcp')
      expect(p.security).toBe('none')
    }
    for (const p of INBOUND_PRESETS.filter((x) => x.protocol === 'hysteria')) {
      expect(p.network).toBe('hysteria')
      expect(p.security).toBe('tls')
    }
  })

  it('key 唯一', () => {
    const keys = INBOUND_PRESETS.map((p) => p.key)
    expect(new Set(keys).size).toBe(keys.length)
  })

  it('包含任务要求的四套基础组合', () => {
    const combos = INBOUND_PRESETS.map((p) => `${p.protocol}/${p.network}/${p.security}`)
    expect(combos).toEqual(
      expect.arrayContaining([
        'vless/tcp/reality',
        'vless/ws/tls',
        'trojan/tcp/tls',
        'shadowsocks/tcp/none',
      ]),
    )
  })
})

describe('presetByKey', () => {
  it('命中返回预设，未知 key 返回 null', () => {
    expect(presetByKey('trojan-tls').protocol).toBe('trojan')
    expect(presetByKey('nope')).toBeNull()
  })
})

describe('applyInboundPreset', () => {
  const base = () => ({
    protocol: 'vmess',
    network: 'ws',
    security: 'none',
    port: 8443,
    tag: 'my-tag',
    remark: '备注',
    client_host: 'cdn.example.com',
    ws_path: '/custom',
    tls_cert_id: 7,
    private_key: 'secret',
  })

  it('只改协议/传输/安全层 + 预设显式给的传输默认值', () => {
    const form = base()
    applyInboundPreset(form, presetByKey('vless-ws-tls'))

    expect(form.protocol).toBe('vless')
    expect(form.network).toBe('ws')
    expect(form.security).toBe('tls')
    expect(form.ws_path).toBe('/') // 预设 defaults 覆盖
    // 属于「这条入站自己的」字段一个都不动
    expect(form.port).toBe(8443)
    expect(form.tag).toBe('my-tag')
    expect(form.remark).toBe('备注')
    expect(form.client_host).toBe('cdn.example.com')
    expect(form.tls_cert_id).toBe(7)
    expect(form.private_key).toBe('secret')
  })

  it('预设没给的传输细节保留用户当前值', () => {
    const form = base()
    applyInboundPreset(form, presetByKey('vless-reality-vision'))
    expect(form.ws_path).toBe('/custom')
  })

  it('原地修改并返回同一个对象；空入参不炸', () => {
    const form = base()
    expect(applyInboundPreset(form, presetByKey('ss2022'))).toBe(form)
    expect(applyInboundPreset(null, presetByKey('ss2022'))).toBeNull()
    expect(applyInboundPreset(form, null)).toBe(form)
  })
})

describe('isPresetActive', () => {
  it('只比协议/传输/安全层三件套', () => {
    const preset = presetByKey('trojan-tls')
    expect(isPresetActive({ protocol: 'trojan', network: 'tcp', security: 'tls' }, preset)).toBe(true)
    expect(
      isPresetActive({ protocol: 'trojan', network: 'tcp', security: 'tls', ws_path: '/x' }, preset),
    ).toBe(true)
    expect(isPresetActive({ protocol: 'trojan', network: 'ws', security: 'tls' }, preset)).toBe(false)
    expect(isPresetActive(null, preset)).toBe(false)
  })
})
