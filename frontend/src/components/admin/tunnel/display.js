/**
 * 隧道页的展示口径（无状态，列表 / 表单 / 展开区共用一份）。
 *
 * 字段来源见 server/internal/handler/admin/relay_models.go：
 *   protocol        tls | ws | mtls
 *   engine          ""（agent 内置转发器） | realm | builtin
 *   ip_preference   ""（跟随节点） | v4 | v6
 * 页面文案面向普通用户：只说「用什么引擎转发」，不展开部署细节。
 */

/** 协议：值 → 下拉选项里的文案。后端只认这三个值。 */
export const PROTOCOL_OPTIONS = [
  { value: 'tls', label: 'TLS', desc: 'TLS 加密，通用性最好，推荐默认使用' },
  { value: 'ws', label: 'WS', desc: 'WebSocket 伪装，适合容易被识别的网络环境' },
  { value: 'mtls', label: 'MTLS', desc: '双向 TLS，入口与落地互相校验，最严格' },
]

/**
 * 引擎：空值 = agent 内置转发器。
 * 注意下拉的第一项 value 必须是空字符串（后端默认值也是空字符串），
 * 不能用 null —— Select 的 selected 是按 value 严格比较的。
 */
export const ENGINE_OPTIONS = [
  { value: '', label: '面板内置（默认）' },
  { value: 'realm', label: 'realm' },
  { value: 'builtin', label: 'builtin' },
]

/** IP 偏好：空 = 跟随节点。 */
export const IP_PREFERENCE_OPTIONS = [
  { value: '', label: '跟随节点（不强制）' },
  { value: 'v4', label: '优先 IPv4' },
  { value: 'v6', label: '优先 IPv6' },
]

export const PROTOCOL_LABEL = { tls: 'TLS', ws: 'WS', mtls: 'MTLS' }

/** 协议展示名：未知值原样显示（后端将来扩协议时页面不崩）。 */
export const protocolLabel = (v) => PROTOCOL_LABEL[v] || v || 'TLS'

/** 引擎展示名：空值 = 面板内置。 */
export const engineLabel = (v) => {
  if (v === 'realm') return 'realm'
  if (v === 'builtin') return 'builtin'
  return '面板内置'
}

/** IP 偏好展示名：空值 = 跟随节点。 */
export const ipPreferenceLabel = (v) => {
  if (v === 'v4') return 'IPv4'
  if (v === 'v6') return 'IPv6'
  return '跟随节点'
}

/** 协议徽标配色类（复用 Icon 之外的非 emoji 视觉差异）。 */
export const protocolClass = (v) => `tn-proto--${PROTOCOL_LABEL[v] ? v : 'tls'}`

/** 流量倍率：后端是 float，缺省按 1（后端创建时的默认值）。 */
export const ratioText = (v) => {
  const n = typeof v === 'number' && Number.isFinite(v) ? v : 1
  return `${n}×`
}

/**
 * 探测目标：host + port。两者都空 = 跟随节点默认（界面显示占位）。
 * 只填 port 没有意义，所以有 host 才拼端口；host 里有冒号（IPv6 字面量）时补方括号。
 */
export const probeTargetText = (host, port) => {
  const h = (host || '').trim()
  if (!h) return ''
  const withBrackets = h.includes(':') && !h.startsWith('[') ? `[${h}]` : h
  const p = Number(port) || 0
  return p > 0 ? `${withBrackets}:${p}` : withBrackets
}

/** 入口节点展示：名称优先，取不到名称时退回 #id，不谎报「无入口」。 */
export const entryNodesText = (names, ids) => {
  const list = Array.isArray(names) && names.length ? names : []
  if (list.length) return list.join('、')
  const idList = Array.isArray(ids) ? ids : []
  if (idList.length) return idList.map((id) => `#${id}`).join('、')
  return ''
}

/**
 * 线路表单 → 后端入参（RelayTunnelInput，指针字段即可选字段）。
 * 数字一律转成 number：Input 组件的 v-model 是字符串，直接传会让后端
 * ShouldBindJSON 把 "1.5" 当字符串塞进 float 字段而报参数错误。
 */
export const buildTunnelPayload = (form) => ({
  name: String(form.name || '').trim(),
  protocol: form.protocol || 'tls',
  engine: form.engine || '',
  ip_preference: form.ip_preference || '',
  probe_target_host: String(form.probe_target_host || '').trim(),
  probe_target_port: Number(form.probe_target_port) || 0,
  traffic_ratio: Number(form.traffic_ratio) || 0,
  status: Number(form.status) === 0 ? 0 : 1,
  sort: Number(form.sort) || 0,
})

/**
 * 前端校验（后端仍会再校验一遍，这里只负责「不发无意义的请求」）。
 * 返回 { 字段: 错误文案 }，空对象 = 通过。
 */
export const validateTunnelForm = (form) => {
  const errors = {}
  const name = String(form.name || '').trim()
  if (!name) {
    errors.name = '请填写线路名称'
  } else if (name.length > 100) {
    errors.name = '名称最长 100 字'
  }

  const port = Number(form.probe_target_port)
  if (form.probe_target_port !== '' && form.probe_target_port != null && port !== 0) {
    if (!Number.isInteger(port) || port < 1 || port > 65535) {
      errors.probe_target_port = '端口必须在 1-65535'
    }
  }

  const ratio = Number(form.traffic_ratio)
  if (form.traffic_ratio === '' || form.traffic_ratio == null || Number.isNaN(ratio)) {
    errors.traffic_ratio = '请填写流量倍率（0-1000）'
  } else if (ratio < 0 || ratio > 1000) {
    errors.traffic_ratio = '流量倍率必须在 0-1000'
  }

  const sort = Number(form.sort)
  if (form.sort !== '' && form.sort != null && !Number.isInteger(sort)) {
    errors.sort = '排序值必须是整数'
  }

  return errors
}
