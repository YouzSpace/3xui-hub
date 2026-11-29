/**
 * 中转页（Relay.vue）的纯逻辑：把「线路 + 转发规则」拼成链路行，
 * 再做三视角需要的分组、搜索、排序、异常判定。
 *
 * 单独成模块的原因：这些口径（谁算异常、入口/落地怎么分组、搜索命中哪些字段）
 * 是这一页的核心行为，抽出来才能直接单测，不用挂整个页面。
 *
 * 数据口径（后端 relay_domain.go）：
 *   - tunnel（线路）：自带 entry_nodes / entry_names（该线路下所有入口端口去重后的节点）
 *   - forward（规则）：带 tunnel_id / remote_addr(host:port) / ports[{node_id,port,in_ip}]
 *     —— 真正的入口是规则上的 ports，不是线路的 entry_nodes：
 *     同一条线路上不同规则可以开在不同机器上。
 *   - 落地 = forward.remote_addr（host:port），即最终把流量转到的目标。
 *
 * 延迟探测：后端还没有，链路行不带延迟字段；排序里的「延迟最低」在没有数据时
 * 保持原顺序（不编造数字）。
 */

/** 链路行的异常判定：线路停用、规则停用、或规则一个入口端口都没有。 */
export const lineIssue = (line) => {
  if (!line) return true
  if (Number(line.tunnel?.status) !== 1) return true
  if (Number(line.forward?.status) !== 1) return true
  return !(line.entryPorts?.length > 0)
}

/**
 * 规则里的入口端口 → [{ nodeId, nodeName, port, host }]。
 * 节点名按 node_id 从节点列表反查；查不到就只显示 id（不编名字）。
 * host 优先用端口上的 in_ip（指定监听地址），否则用节点 host。
 */
export const entryPortsOf = (forward, nodeById) => {
  const ports = Array.isArray(forward?.ports) ? forward.ports : []
  return ports.map((p) => {
    const node = nodeById?.get?.(p.node_id) || null
    return {
      nodeId: p.node_id,
      nodeName: node?.name || `节点 #${p.node_id}`,
      nodeHost: node?.host || '',
      port: p.port,
      host: p.in_ip || node?.host || '',
      inIp: p.in_ip || '',
    }
  })
}

/** 入口端口的展示串：host:port（没有 host 时只显示 :port）。 */
export const endpointOf = (ep) => {
  if (!ep) return '—'
  return ep.host ? `${ep.host}:${ep.port}` : `:${ep.port}`
}

/**
 * 把线路 + 规则拼成链路行。
 *
 * @param {Array} tunnels  线路列表（relayApi.listTunnels）
 * @param {Array} forwards 规则列表（relayApi.listForwards，全量）
 * @param {Map}   nodeById node_id → 节点
 * @returns {Array<{key,tunnel,forward,entryPorts,landingHost,landingPort,entryLabel,landingLabel,issue}>}
 *
 * 规则所属线路找不到时仍然成行（forward.tunnel_name 兜底），不然页面上会凭空少数据。
 */
export const buildRelayLines = (tunnels, forwards, nodeById) => {
  const tunnelById = new Map((tunnels || []).map((t) => [t.id, t]))
  const out = []
  for (const forward of forwards || []) {
    const tunnel = tunnelById.get(forward.tunnel_id) || null
    const entryPorts = entryPortsOf(forward, nodeById)
    const remote = String(forward.remote_addr || '')
    const cut = remote.lastIndexOf(':')
    // IPv6 字面量的落地地址形如 [::1]:443，host 里带冒号，不能用第一个冒号切
    const landingHost = cut > 0 ? remote.slice(0, cut) : remote
    const landingPort = cut > 0 ? remote.slice(cut + 1) : ''
    const line = {
      key: `f${forward.id}`,
      tunnel,
      forward,
      entryPorts,
      landingHost,
      landingPort,
      entryLabel:
        entryPorts.length > 0
          ? [...new Set(entryPorts.map((p) => p.nodeName))].join(' / ')
          : '未配置入口',
      landingLabel: forward.name || landingHost || `规则 #${forward.id}`,
    }
    line.issue = lineIssue(line)
    out.push(line)
  }
  return out
}

/**
 * 「未中转节点」：节点列表里没有任何转发规则入口端口的机器。
 * 只看规则上的 ports（不拿线路的 entry_nodes），才是「这台机器真正在承接入口」的口径。
 */
export const unrelayedNodes = (nodes, forwards) => {
  const relayed = new Set()
  for (const f of forwards || []) {
    for (const p of f.ports || []) relayed.add(p.node_id)
  }
  return (nodes || []).filter((n) => !relayed.has(n.id))
}

/** 搜索：入口（节点名 / host / :port）、线路名、规则名、落地（host:port）。 */
export const lineMatches = (line, query) => {
  const q = String(query || '').trim().toLowerCase()
  if (!q) return true
  const hay = [
    line.entryLabel,
    ...line.entryPorts.flatMap((p) => [p.nodeName, p.host, `:${p.port}`]),
    line.tunnel?.name,
    line.forward?.name,
    line.forward?.tunnel_name,
    line.forward?.remote_addr,
    line.landingHost,
    line.landingLabel,
  ]
    .filter(Boolean)
    .join(' ')
    .toLowerCase()
  return hay.includes(q)
}

/**
 * 按入口 / 按落地分组。
 *
 * 按入口：一条规则可能在多台入口机上都开了端口，会同时出现在每个入口组里
 *   —— 这正是「这台机器承接了哪些转发」的视角。
 * 按落地：一条规则只有一个落地地址，组内不会重复。
 *
 * @returns {Array<{key,title,host,items}>} 按组名排序（中文按拼音）
 */
export const groupLines = (lines, mode) => {
  const map = new Map()
  for (const line of lines) {
    if (mode === 'byEntry') {
      const seen = new Set()
      for (const p of line.entryPorts) {
        if (seen.has(p.nodeId)) continue
        seen.add(p.nodeId)
        const key = `n${p.nodeId}`
        if (!map.has(key)) {
          map.set(key, { key, title: p.nodeName, host: p.nodeHost, nodeId: p.nodeId, items: [] })
        }
        map.get(key).items.push(line)
      }
      if (line.entryPorts.length === 0) {
        // 没有入口端口的规则按「未配置入口」归组，不藏起来
        const key = 'none'
        if (!map.has(key)) map.set(key, { key, title: '未配置入口', host: '', items: [] })
        map.get(key).items.push(line)
      }
      continue
    }
    const key = line.landingHost || 'unknown'
    if (!map.has(key)) map.set(key, { key, title: line.landingHost || '未知落地', host: '', items: [] })
    map.get(key).items.push(line)
  }
  return [...map.values()].sort((a, b) => a.title.localeCompare(b.title, 'zh-CN'))
}

/**
 * 排序。default 保持后端顺序（线路 sort + 规则 id）；
 * name_asc 按落地（规则名）；latency_asc 在没有延迟数据时保持原顺序，
 * 一旦行上带了 latencyMs（将来后端补上），无效值排最后。
 */
export const sortLines = (lines, mode) => {
  if (mode === 'name_asc') {
    return [...lines].sort((a, b) =>
      String(a.landingLabel).localeCompare(String(b.landingLabel), 'zh-CN'),
    )
  }
  if (mode === 'latency_asc') {
    const rank = (l) => (Number.isFinite(l.latencyMs) ? l.latencyMs : Number.POSITIVE_INFINITY)
    return [...lines].sort((a, b) => rank(a) - rank(b))
  }
  return lines
}

/** 汇总：总链路数 / 正常数 / 异常数 / 已中转节点数 / 未中转节点数。 */
export const summarize = (lines, unrelayed) => {
  let ok = 0
  let bad = 0
  const covered = new Set()
  for (const line of lines) {
    if (line.issue) bad += 1
    else ok += 1
    for (const p of line.entryPorts) covered.add(p.nodeId)
  }
  return {
    total: lines.length,
    ok,
    broken: bad,
    coveredNodes: covered.size,
    unrelayed: (unrelayed || []).length,
  }
}
