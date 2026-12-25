/**
 * 客户端兼容矩阵（issue #152）的前端侧常量与纯函数。
 *
 * 后端 `internal/clientmatrix` 是唯一真源；这里只是它的镜像，用于：
 *   - 入站表单「先选下发客户端」的 chip 与下拉联动；
 *   - 入站列表 / 订阅配置页的分组可视化。
 *
 * 为什么不在前端算能力：算两套必然分叉。前端的职责只是「按后端给的规则收窄下拉」，
 * 真正的拦截在后端（直接调 API 绕不过去）。
 */

/** 四个客户端，顺序 = 后端 AllClients，也是面板展示顺序。 */
export const CLIENT_OPTIONS = [
  { value: 'xray', label: 'Xray / v2rayN', short: 'Xray' },
  { value: 'clash', label: 'Clash / mihomo', short: 'Clash' },
  { value: 'singbox', label: 'sing-box', short: 'sing-box' },
  { value: 'surge', label: 'Surge', short: 'Surge' },
]

/** 订阅格式 → 客户端（与后端 ClientForFormat 一一对应）。 */
export const FORMAT_CLIENT = { base64: 'xray', clash: 'clash', singbox: 'singbox', surge: 'surge' }

/**
 * 客户端能力表（后端 clientmatrix.capabilities 的镜像）。
 *
 * 只列「会进订阅链接」的协议与传输：socks / http / tunnel / wireguard 这类入站
 * 本来就不产出链接，列进来会让管理员以为选了就能下发。
 */
export const CLIENT_CAPABILITIES = {
  xray: {
    protocols: ['vless', 'vmess', 'trojan', 'shadowsocks', 'hysteria'],
    transports: ['tcp', 'ws', 'grpc', 'httpupgrade', 'xhttp'],
    securities: ['none', 'tls', 'reality'],
  },
  clash: {
    protocols: ['vless', 'vmess', 'trojan', 'shadowsocks', 'hysteria'],
    transports: ['tcp', 'ws', 'grpc', 'httpupgrade', 'xhttp'],
    securities: ['none', 'tls', 'reality'],
  },
  singbox: {
    protocols: ['vless', 'vmess', 'trojan', 'shadowsocks', 'hysteria'],
    // 没有 xhttp：sing-box 内核从来没有这个传输（官方 V2Ray Transport 只有
    // HTTP / WebSocket / QUIC / gRPC / HTTPUpgrade），升级也不会支持。
    transports: ['tcp', 'ws', 'grpc', 'httpupgrade'],
    // reality 静态上支持，但服务端内核 ≥26.9.8 时连不上（见 realityVerdict）。
    securities: ['none', 'tls', 'reality'],
  },
  surge: {
    protocols: ['vless', 'vmess', 'trojan', 'shadowsocks', 'hysteria'],
    transports: ['tcp', 'ws', 'grpc', 'httpupgrade', 'xhttp'],
    securities: ['none', 'tls', 'reality'],
  },
}

/** 安全层的固定顺序（与后端 dispatchableSecurities 一致）。 */
export const DISPATCHABLE_SECURITIES = ['none', 'tls', 'reality']

/**
 * REALITY 强制 X25519MLKEM768 的内核版本门槛（与后端 MLKEMMinVersion 同值）。
 */
export const MLKEM_MIN_VERSION = '26.9.8'

/**
 * 判定「该客户端能否连上这个内核版本上的 REALITY 节点」。
 *
 * 这是安全层唯一真正需要版本判定的地方：服务端内核 ≥26.9.8 时 ClientHello 必须带
 * X25519MLKEM768 key share，而官方 sing-box 的 chrome uTLS 指纹发不出它 ——
 * 对这类节点基本无解。老内核三家都能连。
 *
 * 返回 { ok, reason }，reason 与后端跳过原因同一套字符串。
 */
export function realityVerdict(client, serverVersion) {
  if (!versionAtLeast(serverVersion, MLKEM_MIN_VERSION)) return { ok: true, reason: '' }
  if (client === 'singbox') return { ok: false, reason: 'singbox-reality-mlkem' }
  return { ok: true, reason: '' }
}

/** 版本比较（点分数字，允许 v 前缀与 -rc 之类后缀）。解析不了按「老内核」处理。 */
export function versionAtLeast(a, b) {
  const parse = (s) => {
    const m = String(s || '').trim().replace(/^v/i, '').match(/^\d+(\.\d+)*/)
    return m ? m[0].split('.').map(Number) : null
  }
  const av = parse(a)
  const bv = parse(b)
  if (!av || !bv) return false
  const n = Math.max(av.length, bv.length)
  for (let i = 0; i < n; i += 1) {
    const x = av[i] ?? 0
    const y = bv[i] ?? 0
    if (x !== y) return x > y
  }
  return true
}

/** 一组客户端共同支持的安全层（交集）；空目标 = 三家都算。 */
export function securitiesFor(targets) {
  const clients = effectiveClients(targets)
  return DISPATCHABLE_SECURITIES.filter((s) =>
    clients.every((c) => (CLIENT_CAPABILITIES[c]?.securities || []).includes(s)),
  )
}

/**
 * 协议本身允许哪些安全层（与客户端无关的那一半约束）。
 *
 * 真源是后端 handler/admin/protocol_registry.go 的 inboundProtocolTable，这里镜像一份。
 * 这是管理员最容易配错的地方：
 *   - shadowsocks **没有安全层**（自带加密），只能 none；
 *   - hysteria 是 QUIC，强制 tls，且是唯一合法值；
 *   - reality 只有 vless 有；
 *   - socks / http / tunnel / wireguard 不进订阅，返回 null（不裁剪）。
 */
const PROTOCOL_SECURITIES = {
  vless: ['none', 'tls', 'reality'],
  vmess: ['none', 'tls'],
  trojan: ['none', 'tls'],
  shadowsocks: ['none'],
  hysteria: ['tls'],
}

/** 返回该协议允许的安全层；协议不在可下发集合里返回 null（表示「不裁剪」）。 */
export function protocolSecurities(protocol) {
  const p = String(protocol || '').trim().toLowerCase()
  return PROTOCOL_SECURITIES[p] ? [...PROTOCOL_SECURITIES[p]] : null
}

/**
 * 该协议是否真的有可选的安全层。
 *
 * 用来决定「安全层下拉该不该出现」：SS / WG 自带加密、HY2 强制 TLS，
 * 给它们一个只有一项的下拉是纯噪声。
 */
export function protocolHasSecurityLayer(protocol) {
  const p = String(protocol || '').trim().toLowerCase()
  if (['shadowsocks', 'wireguard', 'hysteria'].includes(p)) return false
  const list = PROTOCOL_SECURITIES[p]
  return list ? list.length > 1 : true
}

/** 会进订阅链接的协议（顺序固定，交集计算以它为准）。 */
export const DISPATCHABLE_PROTOCOLS = ['vless', 'vmess', 'trojan', 'shadowsocks', 'hysteria']

/**
 * 归一化目标集合：去空白、转小写、去重、按固定顺序排、丢非法值。
 * 空数组 = 公共组（不限制）。全选同样归一成空数组（语义等价，库里只存一种写法）。
 */
export function normalizeTargets(targets) {
  const list = Array.isArray(targets) ? targets : []
  const valid = new Set(
    list.map((t) => String(t || '').trim().toLowerCase()).filter((t) => CLIENT_CAPABILITIES[t]),
  )
  if (valid.size === 0 || valid.size === CLIENT_OPTIONS.length) return []
  return CLIENT_OPTIONS.map((o) => o.value).filter((v) => valid.has(v))
}

/** 目标集合是否包含某个客户端；空集合 = 公共组 = 都包含。 */
export function allowsClient(targets, client) {
  const list = Array.isArray(targets) ? targets : []
  if (list.length === 0) return true
  return list.map((t) => String(t || '').trim().toLowerCase()).includes(client)
}

/** 一组客户端共同支持的协议（交集）；空目标 = 三家都算。 */
export function protocolsFor(targets) {
  const clients = effectiveClients(targets)
  return DISPATCHABLE_PROTOCOLS.filter((p) => clients.every((c) => CLIENT_CAPABILITIES[c].protocols.includes(p)))
}

/**
 * 一组客户端在给定协议下共同支持的传输（交集）。
 *
 * protocol 不是可下发协议（socks / http / tunnel / wireguard）时返回 null：
 * 这些协议不进订阅，传输层不受客户端约束，调用方应保持原样不裁剪。
 */
export function transportsFor(targets, protocol) {
  const proto = String(protocol || '').trim().toLowerCase()
  if (!DISPATCHABLE_PROTOCOLS.includes(proto)) return null
  // hysteria 是 QUIC，传输层固定它自己，没有「可选传输」这回事：
  // 返回空数组而不是常规列表，调用方（表单）据此直接固定成 hysteria。
  if (proto === 'hysteria') return []
  const clients = effectiveClients(targets)
  // 并集顺序 = 能力表顺序（tcp/ws/grpc/httpupgrade/xhttp），保证下拉顺序稳定。
  const union = ['tcp', 'ws', 'grpc', 'httpupgrade', 'xhttp']
  return union.filter((t) => clients.every((c) => transportAllowed(c, proto, t)))
}

/** sing-box 能忠实表达的传输（与后端 singboxTransports 逐项一致）。 */
const SINGBOX_TRANSPORTS = new Set(['tcp', 'none', 'ws', 'grpc', 'httpupgrade', 'hysteria'])

/** Surge 能忠实表达的传输（与后端 surgeTransports 逐项一致）。 */
const SURGE_TRANSPORTS = new Set(['tcp', 'none', 'ws', 'grpc', 'httpupgrade', 'xhttp', 'hysteria'])

/**
 * 客户端能否忠实表达「协议 + 传输 + 伪装头」这个组合（后端 `clientmatrix.Supports` 的镜像）。
 *
 * 与能力表是两层：能力表说「这类东西认不认」，这里说「这个**具体组合**行不行」。
 * 例外规则必须逐条对齐后端，否则面板上会出现「选得出来、保存被拒」的选项：
 *   - mihomo 的 xhttp 只给 vless；
 *   - mihomo 的 trojan 没有 HTTP 伪装；
 *   - sing-box 表达不了 tcp + HTTP 伪装，也没有 xhttp / 未知传输。
 *
 * 返回 `{ ok, reason }`，reason 与后端跳过统计同一套字符串。
 * 未知客户端一律放行（与后端同口径：宁可输出也不静默丢弃）。
 */
export function supports(client, { protocol, transport, headerType } = {}) {
  const proto = String(protocol || '').trim().toLowerCase()
  let t = String(transport || '').trim().toLowerCase()
  if (t === '') t = 'tcp' // 空传输按 tcp 处理（与后端一致）
  const header = String(headerType || '').trim().toLowerCase()

  if (client === 'clash') {
    if (t === 'xhttp' && proto !== 'vless') return { ok: false, reason: 'clash-xhttp' }
    if (proto === 'trojan' && t === 'tcp' && header === 'http') {
      return { ok: false, reason: 'clash-trojan-tcphttp' }
    }
    return { ok: true, reason: '' }
  }
  if (client === 'singbox') {
    if (t === 'tcp' && header === 'http') return { ok: false, reason: 'singbox-tcphttp' }
    if (!SINGBOX_TRANSPORTS.has(t)) {
      return { ok: false, reason: t === 'xhttp' ? 'xhttp' : 'singbox-transport' }
    }
    return { ok: true, reason: '' }
  }
  if (client === 'surge') {
    if (t === 'tcp' && header === 'http') return { ok: false, reason: 'surge-tcp-http' }
    if (!SURGE_TRANSPORTS.has(t)) {
      return { ok: false, reason: 'surge-transport' }
    }
    return { ok: true, reason: '' }
  }
  // Xray 裸内核与未知客户端：不拦
  return { ok: true, reason: '' }
}

/**
 * 单个客户端能否在给定协议下用某个传输（能力表 + 例外规则的合成判定）。
 *
 * 除能力表外还要看例外规则：mihomo 的 xhttp 只给 vless，
 * 所以「vless + xhttp + clash」成立，「trojan + xhttp + clash」不成立。
 */
export function transportAllowed(client, protocol, transport) {
  const cap = CLIENT_CAPABILITIES[client]
  if (!cap) return true
  const t = String(transport || '').trim().toLowerCase()
  if (!cap.transports.includes(t)) return false
  return supports(client, { protocol, transport }).ok
}

/** 空目标展开成三个客户端。 */
function effectiveClients(targets) {
  const normalized = normalizeTargets(targets)
  return normalized.length === 0 ? CLIENT_OPTIONS.map((o) => o.value) : normalized
}

/** 目标集合的展示文案：空 = 「公共组」，否则用短名拼起来。 */
export function targetsLabel(targets) {
  const normalized = normalizeTargets(targets)
  if (normalized.length === 0) return '公共组'
  return normalized
    .map((v) => CLIENT_OPTIONS.find((o) => o.value === v)?.short || v)
    .join(' / ')
}

/** 目标集合是否就是公共组（三家全发）。 */
export function isPublicGroup(targets) {
  return normalizeTargets(targets).length === 0
}
