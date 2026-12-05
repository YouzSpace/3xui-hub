/**
 * 单条入站的客户端连接参数推导（分享弹窗用）。
 *
 * 背景：后端没有「单个入站 → 分享链接」的只读接口（订阅接口 /api/sub/:token
 * 面向最终用户、按 token 生成整份订阅）。管理端要在节点页看清「这条入站
 * 客户端该怎么连」，这里按与订阅同一套结构字段推导出连接参数，
 * 再由 Share 弹窗渲染成链接文本 / 二维码 / JSON。
 *
 * 只读入站列表已经返回的字段（protocol / port / network / security / client_host /
 * ws_path / ws_host / server_names / public_key / short_ids / ss_method …），
 * 不需要额外请求，也不碰后端。
 *
 * 推导口径与后端 subscription/xrayuri.go 保持一致（同样的查询参数名、同样的
 * 回落顺序：client_host → 节点 host；security=tls 时 SNI 回落 host）。
 */

/** 本面板的入站列表里，哪些协议能产出客户端连接参数。 */
export const SHAREABLE_PROTOCOLS = ['vless', 'vmess', 'trojan', 'hysteria', 'shadowsocks']

/** 该入站是否支持「分享」（能给出客户端连接参数）。 */
export const isShareable = (ib) => SHAREABLE_PROTOCOLS.includes(ib?.protocol)

/**
 * 客户端实际连接的地址：入站填了「客户端连接地址」就用它，否则用节点地址。
 * 两者都没有时返回空串（弹窗据此提示「未填节点地址」）。
 */
export function shareHostOf(ib, node) {
  const custom = String(ib?.client_host || '').trim()
  if (custom) return custom
  return String(node?.host || '').trim()
}

/**
 * 客户端实际连接的端口：入站填了「对外端口」就用它，否则用入站自己的端口。
 * 与后端 subscription/xrayuri.go 的 subscriptionPort 同口径（0 / 空 = 回落）。
 */
export function sharePortOf(ib) {
  const custom = Number(ib?.client_port) || 0
  if (custom > 0 && custom <= 65535) return custom
  return Number(ib?.port) || 0
}

/** 安全层的展示值：reality / tls / none。 */
export const shareSecurityOf = (ib) => ib?.security || 'none'

/**
 * 单条入站的分享信息。
 *
 * @typedef {{
 *   supported: boolean, reason: string, protocol: string, host: string, port: number,
 *   serverName: string, security: string, network: string,
 *   transport: Object<string, string>, reality: Object<string, string>,
 *   ssMethod: string, name: string,
 * }} ShareInfo
 */
/**
 * @param {Object<string, any>} ib 入站行（节点页聚合出来的那条，带 __nodeName 等）
 * @param {{ host?: string }|null} node 它所在服务器（取 host）
 * @returns {ShareInfo}
 */
export function shareInfoOf(ib, node) {
  const protocol = String(ib?.protocol || '')
  const host = shareHostOf(ib, node)
  const port = sharePortOf(ib)
  const security = shareSecurityOf(ib)
  const network = String(ib?.network || 'tcp')
  const name = [ib?.__nodeName || node?.name, ib?.remark || ib?.tag].filter(Boolean).join('-')

  const info = {
    supported: isShareable(ib),
    reason: '',
    protocol,
    host,
    port,
    serverName: '',
    security,
    network,
    transport: {},
    reality: {},
    ssMethod: String(ib?.ss_method || ''),
    name,
  }

  if (!info.supported) {
    info.reason = '这类入站（SOCKS / HTTP / Tunnel / WireGuard）不产出订阅链接，无需分享。'
    return info
  }
  if (!host) {
    info.reason = '这条入站所在服务器没有填地址（host），无法生成客户端连接地址。'
    return info
  }

  // TLS / Reality 的 SNI：入站没填时回落连接地址（与订阅链接同口径）。
  if (security === 'tls') {
    info.serverName = String(ib?.tls_server_name || '').trim() || host
  }
  if (security === 'reality') {
    const names = Array.isArray(ib?.server_names) ? ib.server_names.filter(Boolean) : []
    info.serverName = String(names[0] || '').trim() || String(ib?.dest || '').split(':')[0] || host
    info.reality = {
      publicKey: String(ib?.public_key || ''),
      shortId: String((Array.isArray(ib?.short_ids) && ib.short_ids[0]) || ''),
      fingerprint: String(ib?.fingerprint || 'chrome'),
      serverName: info.serverName,
    }
  }

  // 传输层参数（与订阅链接的 &path= / &host= 同源）。
  if (network === 'ws') {
    info.transport = {
      path: String(ib?.ws_path || '/'),
      host: String(ib?.ws_host || ''),
    }
  } else if (network === 'httpupgrade') {
    info.transport = {
      path: String(ib?.httpupgrade_path || '/'),
      host: String(ib?.httpupgrade_host || ''),
    }
  } else if (network === 'xhttp') {
    info.transport = {
      path: String(ib?.xhttp_path || '/'),
      host: String(ib?.xhttp_host || ''),
      mode: String(ib?.xhttp_mode || 'auto'),
    }
  } else if (network === 'tcp' && ib?.tcp_header_type === 'http') {
    info.transport = {
      headerType: 'http',
      path: String(ib?.tcp_header_path || '/'),
      host: String(ib?.tcp_header_host || ''),
    }
  }

  return info
}

/** 把「连接参数」写成人类可读的一行摘要（不含凭据）。 */
export function shareSummary(info) {
  if (!info) return ''
  const parts = [`${info.protocol.toUpperCase()}  ${info.host}:${info.port}`]
  if (info.network && info.network !== 'tcp') parts.push(info.network)
  if (info.security && info.security !== 'none') parts.push(info.security)
  return parts.join(' · ')
}

/**
 * 客户端 JSON 片段（Xray / v2rayN 的 outbound 结构），供人工核对参数。
 * 不含用户凭据（uuid / password 属于用户，不在这里）。
 */
export function shareJsonSnippet(info) {
  if (!info || !info.supported || !info.host) return ''
  const stream = { network: info.network, security: info.security }
  if (info.network === 'ws' || info.network === 'httpupgrade' || info.network === 'xhttp') {
    stream[`${info.network}Settings`] = { ...info.transport }
  }
  if (info.security === 'tls') {
    stream.tlsSettings = { serverName: info.serverName }
  }
  if (info.security === 'reality') {
    stream.realitySettings = {
      serverName: info.reality.serverName,
      fingerprint: info.reality.fingerprint,
      publicKey: info.reality.publicKey,
      shortId: info.reality.shortId,
    }
  }
  return JSON.stringify(
    {
      protocol: info.protocol,
      address: info.host,
      port: info.port,
      streamSettings: stream,
    },
    null,
    2,
  )
}
