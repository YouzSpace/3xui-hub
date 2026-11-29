/**
 * 入站表单的常用预设（对齐 FLYX 的 presets.ts）。
 *
 * 预设只做一件事：把「协议 / 传输 / 安全层 + 视觉/传输细节的默认值」写进现有表单。
 * 表单本身不重写 —— 预设是 InboundFormFields 上方的一排 chip，点一下 = 改几个字段，
 * 剩下的（证书、Reality 密钥、端口、tag）仍由表单原有逻辑处理。
 *
 * 纯数据 + 纯函数（无 Vue 依赖），方便单测锁定每个预设都是「后端认可的合法组合」：
 *   - Reality 仅 vless，且仅 tcp / xhttp / grpc；
 *   - shadowsocks 固定 none；hysteria 固定 hysteria + tls。
 *
 * 注意：表单本身没有「下发哪些客户端」之外的协议约束，预设只提供组合起点；
 * 若用户先勾了 sing-box，选 xhttp 模板后表单的联动会把传输收窄回 ws ——
 * 这是表单原有的正确行为，预设不绕过它。
 */

/**
 * @typedef {{
 *   key: string,
 *   label: string,
 *   description: string,
 *   protocol: string,
 *   network: string,
 *   security: string,
 *   port?: number,
 *   needsCert?: boolean,
 *   defaults?: Record<string, unknown>,
 * }} InboundPreset
 */

/** @type {InboundPreset[]} */
export const INBOUND_PRESETS = [
  {
    key: 'vless-reality-vision',
    label: 'VLESS + Reality + Vision',
    description: '推荐：无需域名和证书，抗探测。密钥由面板生成。',
    protocol: 'vless',
    network: 'tcp',
    security: 'reality',
  },
  {
    key: 'vless-ws-tls',
    label: 'VLESS + WS + TLS',
    description: 'WebSocket 传输，适合套 CDN；保存前需选一张 TLS 证书。',
    protocol: 'vless',
    network: 'ws',
    security: 'tls',
    needsCert: true,
    defaults: { ws_path: '/' },
  },
  {
    key: 'vless-xhttp-reality',
    label: 'VLESS + XHTTP + Reality',
    description: 'XHTTP 传输 + Reality，适合中转场景；sing-box 客户端不支持 xhttp。',
    protocol: 'vless',
    network: 'xhttp',
    security: 'reality',
    defaults: { xhttp_path: '/', xhttp_mode: 'auto' },
  },
  {
    key: 'vmess-ws-tls',
    label: 'VMess + WS + TLS',
    description: '兼容老客户端；保存前需选一张 TLS 证书。',
    protocol: 'vmess',
    network: 'ws',
    security: 'tls',
    needsCert: true,
    defaults: { ws_path: '/' },
  },
  {
    key: 'trojan-tls',
    label: 'Trojan + TCP + TLS',
    description: '经典 Trojan；保存前需选一张 TLS 证书。',
    protocol: 'trojan',
    network: 'tcp',
    security: 'tls',
    needsCert: true,
  },
  {
    key: 'ss2022',
    label: 'Shadowsocks 2022',
    description: '轻量、客户端支持广泛；自带加密，没有附加安全层。',
    protocol: 'shadowsocks',
    network: 'tcp',
    security: 'none',
    defaults: { ss_method: '2022-blake3-aes-256-gcm' },
  },
  {
    key: 'hysteria2',
    label: 'Hysteria2',
    description: '基于 QUIC，弱网表现好；保存前需选一张 TLS 证书。',
    protocol: 'hysteria',
    network: 'hysteria',
    security: 'tls',
    needsCert: true,
  },
]

/** 按 key 取预设；未知 key 返回 null。 */
export function presetByKey(key) {
  return INBOUND_PRESETS.find((p) => p.key === key) || null
}

/**
 * 表单当前状态是否正是这套预设（用来给 chip 打高亮）。
 *
 * 只比三件套：协议 / 传输 / 安全层 —— 与 FLYX 的 isActive 同口径。
 * 细节（路径、模式、密钥）不参与比较：用户改了 ws_path 仍算「这条预设」，
 * 否则高亮会因为一个路径框被点一下就整排不亮。
 *
 * @param {Record<string, any>} form
 * @param {InboundPreset} preset
 */
export function isPresetActive(form, preset) {
  if (!form || !preset) return false
  return (
    form.protocol === preset.protocol &&
    form.network === preset.network &&
    form.security === preset.security
  )
}

/**
 * 把预设套到一份表单对象上（原地改，返回同一个对象）。
 *
 * 刻意不动：端口 / tag / 备注 / 证书 / Reality 密钥 / 下发客户端 ——
 * 这些是「这条入站自己的信息」，重选预设不该把它们清掉。
 *
 * 传输细节（ws_path / xhttp_path …）只在预设显式给了 defaults 时才写；
 * 其余保留用户当前值，避免「点两次预设把已填的路径抹掉」。
 *
 * @param {Record<string, any>} form
 * @param {InboundPreset} preset
 * @returns {Record<string, any>}
 */
export function applyInboundPreset(form, preset) {
  if (!form || !preset) return form
  form.protocol = preset.protocol
  form.network = preset.network
  form.security = preset.security
  if (preset.port) form.port = preset.port
  if (preset.defaults) Object.assign(form, preset.defaults)
  return form
}
