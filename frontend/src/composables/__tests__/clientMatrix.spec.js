/**
 * 客户端兼容矩阵（issue #152）的前端侧单测。
 *
 * 这些函数决定「入站表单里能选出什么」：算错了管理员就会配出连不上的节点，
 * 或者反过来被藏掉了本来能用的选项。所以每条规则两侧都要钉死。
 */
import { describe, it, expect } from 'vitest'
import {
  CLIENT_CAPABILITIES,
  CLIENT_OPTIONS,
  DISPATCHABLE_PROTOCOLS,
  MLKEM_MIN_VERSION,
  allowsClient,
  isPublicGroup,
  normalizeTargets,
  protocolsFor,
  realityVerdict,
  securitiesFor,
  targetsLabel,
  transportAllowed,
  transportsFor,
  versionAtLeast,
} from '@/composables/clientMatrix'

describe('normalizeTargets', () => {
  it('空 / 空数组 → 公共组（空数组）', () => {
    expect(normalizeTargets()).toEqual([])
    expect(normalizeTargets(null)).toEqual([])
    expect(normalizeTargets([])).toEqual([])
  })

  it('全选等价于公共组（库里只存一种写法）', () => {
    expect(normalizeTargets(['xray', 'clash', 'singbox'])).toEqual([])
  })

  it('去空白、转小写、去重并按固定顺序', () => {
    expect(normalizeTargets([' SINGBOX ', 'xray', 'singbox'])).toEqual(['xray', 'singbox'])
  })

  it('丢弃非法值；全是非法值 → 公共组', () => {
    expect(normalizeTargets(['surge', 'clash'])).toEqual(['clash'])
    expect(normalizeTargets(['surge'])).toEqual([])
  })
})

describe('allowsClient', () => {
  it('空目标 = 公共组 = 都允许', () => {
    for (const opt of CLIENT_OPTIONS) {
      expect(allowsClient([], opt.value)).toBe(true)
    }
  })

  it('只允许列出的客户端', () => {
    expect(allowsClient(['clash'], 'clash')).toBe(true)
    expect(allowsClient(['clash'], 'xray')).toBe(false)
  })
})

describe('transportAllowed', () => {
  it('sing-box 任何协议都没有 xhttp', () => {
    expect(transportAllowed('singbox', 'vless', 'xhttp')).toBe(false)
    expect(transportAllowed('singbox', 'vmess', 'xhttp')).toBe(false)
  })

  it('mihomo 的 xhttp 只给 vless', () => {
    expect(transportAllowed('clash', 'vless', 'xhttp')).toBe(true)
    expect(transportAllowed('clash', 'trojan', 'xhttp')).toBe(false)
    expect(transportAllowed('clash', 'vmess', 'xhttp')).toBe(false)
  })

  it('xray 裸内核 xhttp 全协议可用', () => {
    expect(transportAllowed('xray', 'vless', 'xhttp')).toBe(true)
    expect(transportAllowed('xray', 'vmess', 'xhttp')).toBe(true)
  })

  it('未知客户端不拦（宁可放行也不静默藏掉选项）', () => {
    expect(transportAllowed('surge', 'vless', 'xhttp')).toBe(true)
  })
})

describe('transportsFor', () => {
  it('公共组 = 三家交集，没有 xhttp', () => {
    expect(transportsFor([], 'vless')).toEqual(['tcp', 'ws', 'grpc', 'httpupgrade'])
  })

  it('只选 sing-box → 没有 xhttp', () => {
    expect(transportsFor(['singbox'], 'vless')).toEqual(['tcp', 'ws', 'grpc', 'httpupgrade'])
  })

  it('xray + clash 且 vless → 有 xhttp', () => {
    expect(transportsFor(['xray', 'clash'], 'vless')).toEqual(['tcp', 'ws', 'grpc', 'httpupgrade', 'xhttp'])
  })

  it('xray + clash 且 trojan → 没有 xhttp（mihomo 不支持 trojan+xhttp）', () => {
    expect(transportsFor(['xray', 'clash'], 'trojan')).toEqual(['tcp', 'ws', 'grpc', 'httpupgrade'])
  })

  it('非可下发协议返回 null（不裁剪，由调用方保持原样）', () => {
    for (const p of ['socks', 'http', 'tunnel', 'wireguard']) {
      expect(transportsFor(['singbox'], p)).toBeNull()
    }
  })

  it('hy2 没有可选传输层（不参与客户端裁剪）', () => {
    // hysteria 不在 DISPATCHABLE 之外的传输列表里，但它是可下发协议；
    // 传输层固定 hysteria，客户端维度不影响它 —— 返回空数组表示「交集里没有常规传输」。
    expect(transportsFor(['singbox'], 'hysteria')).toEqual([])
  })
})

describe('protocolsFor', () => {
  it('三家协议一致 → 任何子集都是全量可下发协议', () => {
    expect(protocolsFor([])).toEqual(DISPATCHABLE_PROTOCOLS)
    expect(protocolsFor(['singbox'])).toEqual(DISPATCHABLE_PROTOCOLS)
    expect(protocolsFor(['xray', 'clash'])).toEqual(DISPATCHABLE_PROTOCOLS)
  })

  it('HY2 必须在每一行的协议列表里（三家全支持，不得排除）', () => {
    for (const opt of CLIENT_OPTIONS) {
      expect(CLIENT_CAPABILITIES[opt.value].protocols).toContain('hysteria')
    }
  })
})

describe('targetsLabel / isPublicGroup', () => {
  it('空 = 公共组', () => {
    expect(targetsLabel([])).toBe('公共组')
    expect(isPublicGroup([])).toBe(true)
    expect(isPublicGroup(['xray', 'clash', 'singbox'])).toBe(true)
  })

  it('指定客户端用短名拼接', () => {
    expect(targetsLabel(['clash', 'singbox'])).toBe('Clash / sing-box')
    expect(isPublicGroup(['clash'])).toBe(false)
  })
})

describe('versionAtLeast', () => {
  it('正常比较', () => {
    expect(versionAtLeast('26.9.8', '26.9.8')).toBe(true)
    expect(versionAtLeast('26.9.9', '26.9.8')).toBe(true)
    expect(versionAtLeast('26.10.0', '26.9.8')).toBe(true)
    expect(versionAtLeast('26.9.7', '26.9.8')).toBe(false)
  })

  it('v 前缀与后缀噪声', () => {
    expect(versionAtLeast('v26.9.8', '26.9.8')).toBe(true)
    expect(versionAtLeast('26.9.8-rc1', '26.9.8')).toBe(true)
  })

  it('缺段按 0 补', () => {
    expect(versionAtLeast('26.9', '26.9.0')).toBe(true)
  })

  it('解析不了按老内核处理（返回 false）', () => {
    expect(versionAtLeast('', '26.9.8')).toBe(false)
    expect(versionAtLeast('bad', '26.9.8')).toBe(false)
    expect(versionAtLeast(null, '26.9.8')).toBe(false)
  })
})

describe('realityVerdict', () => {
  it('老内核三家都能连', () => {
    for (const opt of CLIENT_OPTIONS) {
      expect(realityVerdict(opt.value, '26.7.28').ok).toBe(true)
    }
  })

  it('缺省版本按老内核处理，不误伤', () => {
    expect(realityVerdict('singbox', '').ok).toBe(true)
  })

  it('≥26.9.8 时 sing-box 连不上', () => {
    const v = realityVerdict('singbox', '26.9.8')
    expect(v.ok).toBe(false)
    expect(v.reason).toBe('singbox-reality-mlkem')
  })

  it('≥26.9.8 时 Xray / Clash 仍能连（可显式开 ML-KEM）', () => {
    expect(realityVerdict('xray', '26.9.8').ok).toBe(true)
    expect(realityVerdict('clash', '26.9.8').ok).toBe(true)
  })

  it('边界：26.9.7 仍是老内核', () => {
    expect(realityVerdict('singbox', '26.9.7').ok).toBe(true)
  })

  it('门槛常量与后端一致', () => {
    expect(MLKEM_MIN_VERSION).toBe('26.9.8')
  })
})

describe('securitiesFor', () => {
  it('三家都支持 none/tls/reality → 任何子集都是全量', () => {
    const want = ['none', 'tls', 'reality']
    expect(securitiesFor([])).toEqual(want)
    expect(securitiesFor(['singbox'])).toEqual(want)
    expect(securitiesFor(['xray', 'clash'])).toEqual(want)
  })

  it('能力表三家都带 securities 且含 reality', () => {
    for (const opt of CLIENT_OPTIONS) {
      const cap = CLIENT_CAPABILITIES[opt.value]
      expect(cap.securities).toBeTruthy()
      // reality 不能从 sing-box 行里删掉：老内核的节点它是能连的
      expect(cap.securities).toContain('reality')
    }
  })
})
