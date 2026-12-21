/**
 * 客户端兼容矩阵（issue #152）的前端侧单测。
 *
 * 这些函数决定「入站表单里能选出什么」：算错了管理员就会配出连不上的节点，
 * 或者反过来被藏掉了本来能用的选项。所以每条规则两侧都要钉死。
 *
 * 最后一组（fixture 一致性）是**前后端防分叉锁**：后端把能力表与判定结果导出到
 * server/internal/clientmatrix/testdata/clientmatrix.json，这里逐项比对镜像，
 * 任何一侧单独改动都会红。
 */
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, it, expect } from 'vitest'
import {
  CLIENT_CAPABILITIES,
  CLIENT_OPTIONS,
  DISPATCHABLE_PROTOCOLS,
  DISPATCHABLE_SECURITIES,
  MLKEM_MIN_VERSION,
  allowsClient,
  isPublicGroup,
  normalizeTargets,
  protocolSecurities,
  protocolsFor,
  realityVerdict,
  securitiesFor,
  supports,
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
    expect(normalizeTargets(['xray', 'clash', 'singbox', 'surge'])).toEqual([])
  })

  it('去空白、转小写、去重并按固定顺序', () => {
    expect(normalizeTargets([' SINGBOX ', 'xray', 'singbox'])).toEqual(['xray', 'singbox'])
  })

  it('丢弃非法值；全是非法值 → 公共组', () => {
    expect(normalizeTargets(['quantumult', 'clash'])).toEqual(['clash'])
    expect(normalizeTargets(['quantumult'])).toEqual([])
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
    expect(transportAllowed('quantumult', 'vless', 'xhttp')).toBe(true)
  })

  it('Surge 与 Clash 的传输例外分开维护', () => {
    expect(transportAllowed('surge', 'vless', 'xhttp')).toBe(true)
    expect(transportAllowed('surge', 'vmess', 'xhttp')).toBe(true)
    expect(transportAllowed('surge', 'vmess', 'tcp')).toBe(true)
  })
})

describe('transportsFor', () => {
  it('公共组 = 四端交集，没有 xhttp', () => {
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
  it('四端协议一致 → 任何子集都是全量可下发协议', () => {
    expect(protocolsFor([])).toEqual(DISPATCHABLE_PROTOCOLS)
    expect(protocolsFor(['singbox'])).toEqual(DISPATCHABLE_PROTOCOLS)
    expect(protocolsFor(['xray', 'clash'])).toEqual(DISPATCHABLE_PROTOCOLS)
  })

  it('HY2 必须在每一行的协议列表里（四端全支持，不得排除）', () => {
    for (const opt of CLIENT_OPTIONS) {
      expect(CLIENT_CAPABILITIES[opt.value].protocols).toContain('hysteria')
    }
  })
})

describe('targetsLabel / isPublicGroup', () => {
  it('空 = 公共组', () => {
    expect(targetsLabel([])).toBe('公共组')
    expect(isPublicGroup([])).toBe(true)
    expect(isPublicGroup(['xray', 'clash', 'singbox', 'surge'])).toBe(true)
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
  it('四端都支持 none/tls/reality → 任何子集都是全量', () => {
    const want = ['none', 'tls', 'reality']
    expect(securitiesFor([])).toEqual(want)
    expect(securitiesFor(['singbox'])).toEqual(want)
    expect(securitiesFor(['xray', 'clash'])).toEqual(want)
  })

  it('能力表四端都带 securities 且含 reality', () => {
    for (const opt of CLIENT_OPTIONS) {
      const cap = CLIENT_CAPABILITIES[opt.value]
      expect(cap.securities).toBeTruthy()
      // reality 不能从 sing-box 行里删掉：老内核的节点它是能连的
      expect(cap.securities).toContain('reality')
    }
  })
})

// ─────────────────────────────────────────────────────────────
// 前后端防分叉锁：对着后端导出的 fixture 逐项比对
//
// fixture 由后端生成（真源）：
//   cd server && go test ./internal/clientmatrix/ -update-clientmatrix
// 这里比的是镜像是否还与真源一致。红了先看报错说哪一项，再去改
// src/composables/clientMatrix.js（不要改 fixture 来迁就前端）。
// ─────────────────────────────────────────────────────────────

const FIXTURE_PATH = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  '../../../../server/internal/clientmatrix/testdata/clientmatrix.json',
)

const fixture = JSON.parse(fs.readFileSync(FIXTURE_PATH, 'utf8'))

describe('与后端 fixture 一致（防分叉）', () => {
  it('客户端清单与顺序一致', () => {
    expect(fixture.clients.map((c) => c.client)).toEqual(CLIENT_OPTIONS.map((o) => o.value))
  })

  it('每个客户端的协议 / 传输 / 安全层逐项一致', () => {
    for (const row of fixture.clients) {
      const cap = CLIENT_CAPABILITIES[row.client]
      expect(cap, `前端缺 ${row.client} 这一行`).toBeTruthy()
      expect(cap.protocols, `${row.client}.protocols`).toEqual(row.protocols)
      expect(cap.transports, `${row.client}.transports`).toEqual(row.transports)
      expect(cap.securities, `${row.client}.securities`).toEqual(row.securities)
    }
    // 反向：前端不能有后端没有的客户端
    expect(Object.keys(CLIENT_CAPABILITIES).sort()).toEqual(
      fixture.clients.map((c) => c.client).sort(),
    )
  })

  it('label 一致（面板文案同源）', () => {
    for (const row of fixture.clients) {
      const opt = CLIENT_OPTIONS.find((o) => o.value === row.client)
      expect(opt.label).toBe(row.label)
    }
  })

  it('可下发协议 / 安全层的基准顺序一致', () => {
    expect(DISPATCHABLE_PROTOCOLS).toEqual(fixture.dispatchableProtocols)
    expect(DISPATCHABLE_SECURITIES).toEqual(fixture.dispatchableSecurities)
  })

  it('ML-KEM 版本门槛一致', () => {
    expect(MLKEM_MIN_VERSION).toBe(fixture.mlkemMinVersion)
  })

  it('协议级安全层约束逐协议一致', () => {
    for (const [proto, list] of Object.entries(fixture.protocolSecurities)) {
      expect(protocolSecurities(proto), `protocolSecurities(${proto})`).toEqual(list)
    }
    // 反向：前端不能给后端没定义的协议编造约束（返回 null 表示不裁剪）
    for (const proto of Object.keys(fixture.protocolSecurities)) {
      expect(protocolSecurities(proto)).not.toBeNull()
    }
  })

  it('REALITY 版本判定逐取样点一致', () => {
    // fixture 只记「不支持的例外」（键 "client@version" → 原因），
    // 不在清单里就是支持。两侧都按这个约定展开，所以文件能保持很小。
    const exceptions = fixture.realityVerdicts
    expect(Object.keys(exceptions).length).toBeGreaterThan(0)

    // 1) 例外必须真的被判成不支持，且原因一致
    for (const [key, reason] of Object.entries(exceptions)) {
      const at = key.lastIndexOf('@')
      const client = key.slice(0, at)
      const version = key.slice(at + 1)
      const got = realityVerdict(client, version)
      expect(got.ok, `realityVerdict(${client}, ${version || '空'}).ok`).toBe(false)
      expect(got.reason, `realityVerdict(${client}, ${version || '空'}).reason`).toBe(reason)
    }

    // 2) 除例外外都必须判成支持（抽样：老内核 + 坏输入 + 门槛前一位）
    const supported = ['', 'bad', '26.7.28', '26.9.7']
    for (const client of CLIENT_OPTIONS.map((o) => o.value)) {
      for (const version of supported) {
        if (`${client}@${version}` in exceptions) continue
        expect(realityVerdict(client, version).ok, `${client}@${version || '空'} 应支持`).toBe(true)
      }
    }
  })

  it('Supports 判定网格逐格一致（含例外规则）', () => {
    // fixture 给坐标轴 + 例外清单；不在例外里 = 支持。
    const { protocols, transports, headers } = fixture.grid
    const exceptions = fixture.supportExceptions
    expect(Object.keys(exceptions).length).toBeGreaterThan(0)

    let checked = 0
    for (const client of CLIENT_OPTIONS.map((o) => o.value)) {
      for (const protocol of protocols) {
        for (const transport of transports) {
          for (const headerType of headers) {
            const key = `${client}|${protocol}|${transport}|${headerType}`
            const wantReason = exceptions[key]
            const got = supports(client, { protocol, transport, headerType })
            const where = `${client} ${protocol}+${transport || '空'} header=${headerType || '空'}`

            if (wantReason === undefined) {
              // 不在例外清单里 → 必须支持；前端多拦了（把能用的藏掉）会在这里红
              expect(got.ok, `${where}：后端支持，前端却拦了`).toBe(true)
            } else {
              expect(got.ok, `${where}：后端不支持，前端却放行`).toBe(false)
              expect(got.reason, `${where} reason`).toBe(wantReason)
            }
            checked += 1
          }
        }
      }
    }
    // 网格必须真的展开到位（防止 fixture 坐标轴被写成空数组而「全过」）
    expect(checked).toBe(protocols.length * transports.length * headers.length * 4)
  })
})
