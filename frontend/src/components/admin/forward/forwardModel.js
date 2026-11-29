/**
 * 转发规则的纯逻辑：地址/端口校验、表单 → 接口载荷、导入导出格式。
 *
 * 为什么把这些从组件里拆出来：
 *  - 「host:port 合法性」「同节点端口查重」是后端会 400 的硬约束，必须在发请求前
 *    有一份可单测的实现（见 relay_domain.go 的 validateRelayForward）；
 *  - 导入格式对齐 FLYX 的 pages/forward/import-format.ts（dest / listen_port /
 *    name + 常见别名），解析逻辑独立后，页面只负责循环建规则。
 *
 * 后端契约（server/internal/handler/admin/relay_models.go）：
 *  - remote_addr 必须是单个 host:port（net.SplitHostPort 口径，IPv6 需 [addr]:port）；
 *  - ports 数组在 PUT 时是**整体替换**（不是增量）；
 *  - 同一节点同一端口不允许重复（后端 400），前端提交前先挡。
 */

export const STRATEGY_OPTIONS = [
  { label: '主备（自上而下）', value: 'fifo' },
  { label: '轮询（依次轮换）', value: 'round' },
]

export const STRATEGY_LABELS = {
  fifo: '主备',
  round: '轮询',
}

export const STATUS_OPTIONS = [
  { label: '全部状态', value: 'all' },
  { label: '启用', value: 'enabled' },
  { label: '停用', value: 'disabled' },
]

/** 规则状态：后端只有 0 / 1 两种。 */
export function statusOf(forward) {
  return forward?.status === 1
    ? { key: 'enabled', label: '启用' }
    : { key: 'disabled', label: '停用' }
}

/** "443" / 443 / "" → 整数端口；非法返回 null。 */
export function toPort(raw) {
  const s = String(raw ?? '').trim()
  if (!/^\d+$/.test(s)) return null
  const n = Number(s)
  return n >= 1 && n <= 65535 ? n : null
}

/** "0" / "" → 0（0 = 不限）；非法（负数 / 小数）返回 NaN，交给校验拦。 */
export function toLimit(raw) {
  const s = String(raw ?? '').trim()
  if (!s) return 0
  if (!/^\d+$/.test(s)) return NaN
  return Number(s)
}

/**
 * 拆分 host:port。host 允许 域名 / IPv4 / [IPv6]。
 * 返回 { host, port } 或 { error }（错误文案直接给用户看）。
 */
export function parseHostPort(raw) {
  const s = String(raw ?? '').trim()
  if (!s) return { error: '落地地址不能为空' }

  let host
  let portStr
  if (s.startsWith('[')) {
    const end = s.indexOf(']')
    if (end < 0) return { error: '落地地址格式应为 host:port（IPv6 请写成 [地址]:端口）' }
    host = s.slice(1, end)
    const rest = s.slice(end + 1)
    if (!rest.startsWith(':')) return { error: '落地地址格式应为 host:port' }
    portStr = rest.slice(1)
  } else {
    const idx = s.lastIndexOf(':')
    if (idx <= 0) return { error: '落地地址格式应为 host:port' }
    host = s.slice(0, idx)
    portStr = s.slice(idx + 1)
    // 裸 IPv6（多个冒号）会被 net.SplitHostPort 判错，这里提前给出可执行提示
    if (host.includes(':')) return { error: 'IPv6 地址请写成 [地址]:端口' }
  }

  if (!host.trim()) return { error: '落地地址缺少主机' }
  if (/[\s/]/.test(host)) return { error: '落地地址主机不合法' }
  if (!/^\d+$/.test(portStr)) return { error: '落地端口必须是数字' }
  const port = Number(portStr)
  if (port < 1 || port > 65535) return { error: '落地端口必须在 1-65535' }
  return { host, port }
}

/** 合法返回 ''，否则返回错误文案。 */
export const validateRemoteAddr = (raw) => parseHostPort(raw).error || ''

/**
 * 校验入口端口行（前端侧，和后端 validateRelayForward 同口径）。
 * 行结构：{ node_id, port, in_ip }，port 允许是输入框里的字符串。
 */
export function validatePortRows(rows) {
  const list = Array.isArray(rows) ? rows : []
  const seen = new Map()
  for (let i = 0; i < list.length; i++) {
    const row = list[i] || {}
    const nodeId = Number(row.node_id)
    if (!Number.isInteger(nodeId) || nodeId <= 0) return `第 ${i + 1} 行：请选择入口节点`
    const port = toPort(row.port)
    if (port === null) return `第 ${i + 1} 行：端口必须是 1-65535 的数字`
    const key = `${nodeId}:${port}`
    if (seen.has(key)) {
      return `同一节点上的端口 ${port} 重复（第 ${seen.get(key) + 1} 行与第 ${i + 1} 行）`
    }
    seen.set(key, i)
  }
  return ''
}

/** 端口行 → 接口载荷（数字化、去空白）。 */
export function normalizePortRows(rows) {
  return (Array.isArray(rows) ? rows : [])
    .map((row) => ({
      node_id: Number(row?.node_id) || 0,
      port: toPort(row?.port) ?? 0,
      in_ip: String(row?.in_ip ?? '').trim(),
    }))
    .filter((row) => row.node_id > 0 && row.port > 0)
}

/**
 * 表单校验。返回 { 字段: 文案 }；空对象 = 通过。
 * 名称 / 线路 / 落地地址必填；限速档位暂由后端提供（见页面说明），不在表单里。
 */
export function validateForwardForm(form) {
  const errors = {}
  const f = form || {}

  const name = String(f.name ?? '').trim()
  if (!name) errors.name = '规则名称不能为空'
  else if ([...name].length > 100) errors.name = '规则名称最长 100 字'

  if (!f.tunnel_id) errors.tunnel_id = '请选择所属线路'

  if (!String(f.remote_addr ?? '').trim()) errors.remote_addr = '落地地址不能为空'
  else {
    const msg = validateRemoteAddr(f.remote_addr)
    if (msg) errors.remote_addr = msg
  }

  if (!STRATEGY_LABELS[f.strategy]) errors.strategy = '策略只能是主备或轮询'

  for (const [key, label] of [['max_conn', '总连接数'], ['ip_max_conn', '单 IP 连接数']]) {
    const v = toLimit(f[key])
    if (Number.isNaN(v)) errors[key] = `${label}必须是非负整数`
  }

  const portMsg = validatePortRows(f.ports)
  if (portMsg) errors.ports = portMsg

  return errors
}

/** 表单 → 新建/更新接口载荷（ports 始终整体提交）。 */
export function buildForwardPayload(form) {
  const f = form || {}
  const total = toLimit(f.max_conn)
  const perIp = toLimit(f.ip_max_conn)
  return {
    tunnel_id: Number(f.tunnel_id) || 0,
    name: String(f.name ?? '').trim(),
    remote_addr: String(f.remote_addr ?? '').trim(),
    strategy: f.strategy || 'fifo',
    max_conn: Number.isNaN(total) ? 0 : total,
    ip_max_conn: Number.isNaN(perIp) ? 0 : perIp,
    proxy_protocol: Number(f.proxy_protocol) === 1 ? 1 : 0,
    proxy_protocol_receive: Number(f.proxy_protocol_receive) === 1 ? 1 : 0,
    proxy_protocol_send: Number(f.proxy_protocol_send) === 1 ? 1 : 0,
    status: f.status === 0 ? 0 : 1,
    ports: normalizePortRows(f.ports),
  }
}

/** 搜索：名称 / 落地地址 / 端口（含入口端口号）。 */
export function matchesForwardQuery(forward, keyword) {
  const kw = String(keyword ?? '').trim().toLowerCase()
  if (!kw) return true
  const parts = [forward?.name, forward?.remote_addr]
  for (const p of forward?.ports || []) parts.push(String(p?.port ?? ''))
  return parts.filter(Boolean).join(' ').toLowerCase().includes(kw)
}

/**
 * 导出条目（与导入格式同构，导出后能原样导回）：
 * dest = [remote_addr]，listen_port = 第一个入口端口，ports 带上节点便于原样还原。
 */
export function buildExportItems(list, { tunnelNameOf, nodeNameOf } = {}) {
  return (Array.isArray(list) ? list : []).map((f) => {
    const ports = (f.ports || []).map((p) => ({
      node_id: Number(p.node_id) || 0,
      node_name: nodeNameOf ? nodeNameOf(p.node_id) : '',
      port: Number(p.port) || 0,
      in_ip: p.in_ip || '',
    }))
    return {
      name: f.name,
      dest: [f.remote_addr],
      listen_port: ports.length ? ports[0].port : null,
      tunnel_id: f.tunnel_id,
      tunnel_name: tunnelNameOf ? tunnelNameOf(f.tunnel_id) : '',
      strategy: f.strategy || 'fifo',
      status: f.status === 0 ? 0 : 1,
      max_conn: Number(f.max_conn) || 0,
      ip_max_conn: Number(f.ip_max_conn) || 0,
      proxy_protocol: Number(f.proxy_protocol) || 0,
      proxy_protocol_receive: Number(f.proxy_protocol_receive) || 0,
      proxy_protocol_send: Number(f.proxy_protocol_send) || 0,
      ports,
    }
  })
}

/* ── 导入（对齐 FLYX import-format.ts）───────────────────────── */

const pickField = (obj, names) => {
  for (const name of names) {
    if (Object.prototype.hasOwnProperty.call(obj, name)) return obj[name]
  }
  return undefined
}

const normalizeDestList = (value) => {
  if (Array.isArray(value)) {
    const list = value.map((v) => (typeof v === 'string' ? v.trim() : ''))
    return list.length && list.every(Boolean) ? list : null
  }
  if (typeof value === 'string') {
    const list = value.split(',').map((v) => v.trim()).filter(Boolean)
    return list.length ? list : null
  }
  return null
}

const normalizeListenPort = (value) => {
  if (value === undefined || value === null || value === '') return null
  if (typeof value === 'number') return Number.isInteger(value) ? value : undefined
  if (typeof value === 'string') {
    const s = value.trim()
    if (!s) return null
    if (!/^\d+$/.test(s)) return undefined
    return Number.parseInt(s, 10)
  }
  return undefined
}

const normalizeImportPorts = (value) => {
  if (value == null) return null
  if (!Array.isArray(value)) return undefined
  const out = []
  for (const p of value) {
    const nodeId = Number(p?.node_id ?? p?.nodeId)
    const port = Number(p?.port)
    if (!Number.isInteger(nodeId) || nodeId <= 0) return undefined
    if (!Number.isInteger(port) || port < 1 || port > 65535) return undefined
    out.push({
      node_id: nodeId,
      port,
      in_ip: typeof p?.in_ip === 'string' ? p.in_ip.trim() : '',
    })
  }
  return out
}

/** 校验单个导入对象，返回 { data } 或 { error }。 */
export function validateImportItem(value) {
  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    return { error: 'JSON 结构错误（应为对象）' }
  }
  const item = value

  const dest = normalizeDestList(pickField(item, ['dest', 'dst', 'target', 'targets']))
  if (!dest) return { error: 'dest 数组为空或格式错误' }
  for (const addr of dest) {
    const msg = validateRemoteAddr(addr)
    if (msg) return { error: `目标地址格式错误：${addr}（${msg}）` }
  }
  if (dest.length > 1) {
    return { error: `落地地址只支持单个 host:port（当前 ${dest.length} 个）` }
  }

  const name = pickField(item, ['name', 'forward_name', 'forwardName'])
  if (typeof name !== 'string' || !name.trim()) return { error: 'name 不能为空' }
  if ([...name.trim()].length > 100) return { error: 'name 最长 100 字' }

  const listenPort = normalizeListenPort(
    pickField(item, ['listen_port', 'listenPort', 'port', 'in_port', 'inPort']),
  )
  if (listenPort === undefined) return { error: 'listen_port 格式错误，应为 1-65535 的数字' }
  if (listenPort !== null && (listenPort < 1 || listenPort > 65535)) {
    return { error: 'listen_port 必须为 1-65535' }
  }

  const ports = normalizeImportPorts(item.ports)
  if (ports === undefined) return { error: 'ports 格式错误（需 [{node_id, port}]）' }

  const strategy = pickField(item, ['strategy'])
  if (strategy != null && !STRATEGY_LABELS[strategy]) return { error: 'strategy 只能是 fifo / round' }

  const tunnelIdRaw = pickField(item, ['tunnel_id', 'tunnelId'])
  const tunnelId = Number(tunnelIdRaw)
  if (tunnelIdRaw != null && (!Number.isInteger(tunnelId) || tunnelId <= 0)) {
    return { error: 'tunnel_id 不合法' }
  }

  const status = pickField(item, ['status'])
  if (status != null && status !== 0 && status !== 1) return { error: 'status 只能是 0 / 1' }

  const numField = (names, label) => {
    const raw = pickField(item, names)
    if (raw == null || raw === '') return { value: 0 }
    const n = Number(raw)
    if (!Number.isInteger(n) || n < 0) return { error: `${label}必须是非负整数` }
    return { value: n }
  }
  const maxConn = numField(['max_conn', 'maxConn'], 'max_conn')
  if (maxConn.error) return { error: maxConn.error }
  const ipMaxConn = numField(['ip_max_conn', 'ipMaxConn'], 'ip_max_conn')
  if (ipMaxConn.error) return { error: ipMaxConn.error }

  return {
    data: {
      name: name.trim(),
      dest,
      listen_port: listenPort,
      tunnel_id: tunnelIdRaw != null ? tunnelId : null,
      strategy: strategy || 'fifo',
      status: status == null ? 1 : status,
      max_conn: maxConn.value,
      ip_max_conn: ipMaxConn.value,
      ports: ports && ports.length ? ports : null,
    },
  }
}

/** 把连续拼接的 JSON 对象拆开（FLYX 的 ny 数据常是 `{...}{...}`）。 */
export function splitConcatenatedJsonObjects(input) {
  const text = String(input ?? '')
  const result = []
  let depth = 0
  let start = -1
  let inString = false
  let escaping = false

  for (let i = 0; i < text.length; i++) {
    const ch = text[i]
    if (escaping) { escaping = false; continue }
    if (ch === '\\') { escaping = true; continue }
    if (ch === '"') { inString = !inString; continue }
    if (inString) continue
    if (ch === '{') {
      if (depth === 0) start = i
      depth += 1
      continue
    }
    if (ch === '}') {
      depth -= 1
      if (depth === 0 && start >= 0) {
        result.push(text.slice(start, i + 1))
        start = -1
      }
    }
  }
  return result
}

/**
 * 解析导入文本 → [{ line, data?, error? }]。
 * 接受三种写法：整段 JSON 数组 / 连续或换行分隔的 JSON 对象 / 上面导出得到的数组。
 */
export function parseImportData(input) {
  const text = String(input ?? '').trim()
  if (!text) return []

  // 1) 整段就是合法 JSON：数组或单个对象
  try {
    const parsed = JSON.parse(text)
    const items = Array.isArray(parsed) ? parsed : [parsed]
    return items.map((value) => {
      const checked = validateImportItem(value)
      const line = safeStringify(value)
      return checked.error ? { line, error: checked.error } : { line, data: checked.data }
    })
  } catch {
    /* 不是完整 JSON，继续按拼接对象 / 行解析 */
  }

  const chunks = splitConcatenatedJsonObjects(text)
  const lines = chunks.length
    ? chunks
    : text.split('\n').map((l) => l.trim()).filter(Boolean)

  return lines.map((line) => {
    try {
      const value = JSON.parse(line)
      const checked = validateImportItem(value)
      return checked.error ? { line, error: checked.error } : { line, data: checked.data }
    } catch {
      return { line, error: 'JSON 解析失败' }
    }
  })
}

const safeStringify = (value) => {
  try {
    return JSON.stringify(value)
  } catch {
    return String(value)
  }
}

/**
 * 导入条目 → 入口端口行。
 * 优先用条目里的 ports（导出数据的原样还原）；否则用 listen_port 在所选节点上开端口。
 */
export function buildPortsFromImport(data, nodeIds) {
  if (data?.ports && data.ports.length) return data.ports
  const port = data?.listen_port
  const nodes = Array.isArray(nodeIds) ? nodeIds : []
  if (!port || !nodes.length) return []
  return nodes.map((id) => ({ node_id: Number(id), port, in_ip: '' }))
}
