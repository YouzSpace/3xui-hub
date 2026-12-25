/**
 * 入站表单的全部状态：默认值、协议/传输/安全层联动、编辑回填、校验与提交。
 *
 * 只负责「表单」这一件事：列表加载、勾选、弹窗开关在页面容器，
 * 证书库在 useInboundCerts，Reality 目标检测在 useInboundScan。
 */
import { ref, computed, watch } from 'vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'
import {
  NETWORK_ALL,
  REALITY_NETWORKS,
  emptyForm,
  formFromInbound,
  protocolOptions,
} from '@/composables/inboundFormModel'
import {
  CLIENT_OPTIONS,
  DISPATCHABLE_PROTOCOLS,
  MLKEM_MIN_VERSION,
  isPublicGroup,
  normalizeTargets,
  protocolSecurities,
  protocolsFor,
  realityVerdict,
  securitiesFor,
  targetsLabel,
  transportsFor,
} from '@/composables/clientMatrix'
import { buildInboundPayload, validateInboundForm } from '@/composables/inboundPayload'
import { pickVlessEncAuth } from '@/composables/vlessEncryption'
import { useInboundCerts } from '@/composables/useInboundCerts'

/**
 * @param {{
 *   nodeId: import('vue').Ref,
 *   onSaved: () => Promise<void>,
 * }} deps  onSaved 在提交成功后调用（页面据此刷新列表）
 */
export function useInboundForm({ nodeId, onSaved, nodeVersion }) {
  const toast = useToast()
  const modalOpen = ref(false)
  const editing = ref(null)
  const saving = ref(false)
  const saved = ref(false)
  const generating = ref(false)
  const generatingVlessEnc = ref(false)

  const form = ref(emptyForm())
  // 高级参数折叠面板（新建/编辑时不打扰）
  const advOpen = ref(false)

  // ── 归属分组（#入站级分组）──────────────────────────────────────
  // 地区字典很小（id 小、数量少），打开表单时拉一次即可；拉不到就只留「跟随节点」
  // 一项 —— 归属地区是可选功能，地区接口不可用不该挡住建/改入站。
  //
  // 组级下发模型：**单个入站只能归进严格组**。默认组是「按整台均衡、每人 1 台」的，
  // 把一个端口单独塞进去会让「这台机器算不算他的一台」说不清，所以这里只列严格组，
  // 后端也会拦（422）。想用端口粒度，先去「地区」页把那个组设为严格组。
  const regionOptions = ref([])
  const strictRegions = computed(() => regionOptions.value.filter((r) => !!r.strict))
  const regionChoices = computed(() => [
    { label: '跟随节点（默认）', value: null },
    ...strictRegions.value.map((r) => ({ label: r.name, value: r.id })),
  ])

  // 当前入站已归到的分组如果是默认组（历史数据 / 别人设的），下拉里选不出来：
  // 单独把这一项补进去，让管理员看得见现状，同时明确提示它不合规、保存会被拒。
  const staleRegionChoice = computed(() => {
    const id = form.value.region_id
    if (!id) return null
    const r = regionOptions.value.find((x) => x.id === id)
    if (!r || r.strict) return null
    return r
  })

  const loadRegions = async () => {
    try {
      const res = await adminApi.listRegions()
      regionOptions.value = Array.isArray(res) ? res : (res?.regions || [])
    } catch (e) {
      regionOptions.value = []
    }
  }

  // ── 下发客户端（issue #152）──────────────────────────────────────
  //
  // 顺序是刻意的：**先定客户端，再在交集里挑协议/传输**。管理员不再需要记住
  // 「sing-box 没有 xhttp」这类知识 —— 选完客户端，非法选项根本不出现在下拉里。
  //
  // 空数组 = 公共组 = 三个客户端都发（新建默认、老数据回填都是这个值）。
  const clientTargets = computed({
    get: () => form.value.client_targets || [],
    set: (v) => { form.value.client_targets = normalizeTargets(v) },
  })

  // 客户端选择变化时给出提示（只在实际收窄了可选项时提示，避免无谓打扰）。
  const clientTargetsHint = ref('')

  /** 该客户端集合下可选的协议（交集）。 */
  const allowedProtocols = computed(() => protocolsFor(clientTargets.value))

  /** 该协议下可选的传输（交集）；null = 该协议不受客户端约束（socks/http/tunnel/wireguard）。 */
  const allowedTransports = computed(() =>
    transportsFor(clientTargets.value, form.value.protocol),
  )

  /** 该客户端集合下可选的安全层（交集）。 */
  const allowedSecurities = computed(() => securitiesFor(clientTargets.value))

  /**
   * REALITY 的版本警告（issue #152 闸门 B）。
   *
   * sing-box 在服务端内核 ≥26.9.8 的 REALITY 节点上连不上（发不出 ML-KEM key share）。
   * 这里**不禁止**选 reality —— 老内核的节点 sing-box 是能连的，禁掉会误伤；
   * 但必须让管理员看见，否则他配完以为三家都能用，实际 sing-box 用户全挂。
   *
   * nodeVersion 由页面容器传进来（节点当前内核版本）；拿不到时按老内核处理，不警告。
   */
  const realityWarning = computed(() => {
    if (!isReality.value) return ''
    const version = String(nodeVersion?.value || '')
    const hits = clientTargets.value.filter((c) => !realityVerdict(c, version).ok)
    if (hits.length === 0) return ''
    const names = hits.map((c) => CLIENT_OPTIONS.find((o) => o.value === c)?.short || c).join(' / ')
    return `${names} 在服务端内核 ≥ ${MLKEM_MIN_VERSION} 时连不上 REALITY（发不出 ML-X25519 密钥交换）；当前节点内核 ${version || '未知'}。`
  })

  /** 协议下拉：按交集收窄；非可下发协议（ss/socks/…）仍按原来的全量列表走。 */
  const protocolOptionsFiltered = computed(() => {
    const allowed = allowedProtocols.value
    // 不在可下发集合里的协议（socks / http / tunnel / wireguard）不进订阅，
    // 客户端维度对它们没有意义 —— 保持原样，不因为选了 sing-box 就把它们藏掉。
    return protocolOptions.filter((o) => !DISPATCHABLE_PROTOCOLS.includes(o.value) || allowed.includes(o.value))
  })

  /**
   * 归一化目标集合：空 = 公共组（三家都发）。
   *
   * 公共组在传输层必须取三家交集：一条「公共」入站如果用 xhttp，
   * 到 sing-box 用户手里就是一条静默消失的节点 —— 那不叫公共。
   */
  const targetLabel = computed(() => targetsLabel(clientTargets.value))
  const isPublicGroupMode = computed(() => isPublicGroup(clientTargets.value))

  // 切换客户端后，若当前 协议/传输 已不在交集内 → 自动回落到交集内第一个合法组合，
  // 并把「改成了什么」告诉管理员（否则值被悄悄改掉，人会以为是自己点错了）。
  watch(
    () => clientTargets.value.join(','),
    () => {
      const allowed = allowedProtocols.value
      const changes = []
      if (DISPATCHABLE_PROTOCOLS.includes(form.value.protocol) && !allowed.includes(form.value.protocol)) {
        const fallback = allowed[0]
        if (fallback) {
          changes.push(`协议 ${form.value.protocol} → ${fallback}`)
          form.value.protocol = fallback
        }
      }
      const nets = allowedTransports.value
      if (nets && nets.length > 0 && !nets.includes(form.value.network)) {
        changes.push(`传输 ${form.value.network} → ${nets[0]}`)
        form.value.network = nets[0]
      }
      clientTargetsHint.value = changes.length
        ? `已按所选客户端调整：${changes.join('、')}`
        : ''
    },
  )

  // 换协议后传输也要重新收窄（例：trojan 下 mihomo 不支持 xhttp）。
  watch(
    () => form.value.protocol,
    () => {
      const nets = allowedTransports.value
      if (nets && nets.length > 0 && !nets.includes(form.value.network)) {
        form.value.network = nets[0]
      }
    },
  )

  const isReality = computed(() => form.value.protocol === 'vless' && form.value.security === 'reality')

  // ── 地址族（issue #88）─────────────────────────────────────────
  // listen 一直是字段（后端 schema 里就有），但以前前端固定传 0.0.0.0，用户无从选择：
  // 一台机器有 v6 时入站只能绑 v4，v6 用户拿不到入口。这里把它暴露成「地址族」下拉。
  //
  // 老数据兼容：listen 是这两个值之外的内容（历史手工值 / 具体 IP / unix socket）
  // 时，额外给一个「保留原值」选项 —— 未动的老入站提交后仍是原值，不会被悄悄改写成 0.0.0.0。
  const ADDRESS_FAMILIES = [
    { label: 'IPv4（0.0.0.0，默认）', value: '0.0.0.0' },
    { label: 'IPv6（::，同时接受 IPv4-mapped）', value: '::' },
  ]
  const listenOptions = computed(() => {
    const cur = form.value.listen
    const known = ADDRESS_FAMILIES.some((o) => o.value === cur)
    const base = known || !cur ? ADDRESS_FAMILIES : [...ADDRESS_FAMILIES, { label: `保留原值（${cur}）`, value: cur }]
    // 「自定义」= 绑定地址不动，单独指定订阅链接里给客户端用的地址（CDN 域名 / 另一个 IP）。
    return [...base, { label: '自定义（客户端连接地址，如 CDN 域名）', value: 'custom' }]
  })
  // 「自定义客户端连接地址」是一个独立的编辑态：选了就显示输入框，值存在 form.client_host。
  // 不能用 client_host 是否为空反推 —— 选了但还没填时会立刻弹回原选项，输入框根本出不来。
  const customAddress = ref(false)
  const listenFamily = computed({
    get: () => (customAddress.value ? 'custom' : form.value.listen),
    set: (v) => {
      if (v === 'custom') {
        customAddress.value = true // 绑定地址保持不变，只打开下面的自定义地址输入
        return
      }
      customAddress.value = false
      form.value.client_host = ''
      form.value.listen = v
    },
  })

  const isTls = computed(() => form.value.security === 'tls')
  const isWs = computed(() => form.value.network === 'ws')
  const isXhttp = computed(() => form.value.network === 'xhttp')
  const isHttpupgrade = computed(() => form.value.network === 'httpupgrade')
  const isSs = computed(() => form.value.protocol === 'shadowsocks')
  // SS-2022（2022-blake3-aes-*）：服务端密钥必须是 base64 固定长度（aes-256 32 字节 /
  // aes-128 16 字节），留空或长度不对后端会自动生成一把合法的。所以这一档用明文展示：
  // 它本来就明文出现在每个用户的订阅链接里（ss://method:服务端PSK:用户PSK），
  // 生成后的值管理员要能看到/复制，否则没法核对。
  const ssIs2022 = computed(() => String(form.value.ss_method || '').startsWith('2022-blake3-'))
  // 传统代理（socks / http）：单组账号密码，没有用户概念
  const isSocks = computed(() => form.value.protocol === 'socks')
  const isHttp = computed(() => form.value.protocol === 'http')
  const isProxyProto = computed(() => isSocks.value || isHttp.value)
  // tunnel（dokodemo-door）：把流量原样转给固定目标，L4 网络在 settings.network
  const isTunnel = computed(() => form.value.protocol === 'tunnel')
  // wireguard：UDP 监听、自带加密，服务端私钥由面板生成
  const isWg = computed(() => form.value.protocol === 'wireguard')
  // 传输下拉：wireguard / tunnel 没有可选的传输层（wireguard 固定 UDP，tunnel 走 L4 直转）
  const hideTransport = computed(() => isWg.value || isTunnel.value)
  // 安全层下拉：上面两种 + 传统代理都是「无附加安全层」
  const hideSecurity = computed(() => hideTransport.value || isProxyProto.value)
  // hysteria2：QUIC 传输，强制 TLS（跳过了 TLS 就没有加密层），证书走证书库引用
  const isHy = computed(() => form.value.protocol === 'hysteria')

  // brutal 带宽只在这两种拥塞算法下有意义（后端同样只在这两种下写入 quicParams）
  const isHyBrutal = computed(
    () => isHy.value && ['brutal', 'force-brutal'].includes(form.value.hy_congestion),
  )

  // 传输选项：Reality 下仅保留受支持项（tcp/xhttp/grpc）；hy2 固定 hysteria（QUIC）。
  // 再按「下发客户端交集」收窄（issue #152）：只选 sing-box 时 xhttp 不出现在下拉里。
  const networkOptions = computed(() => {
    if (isHy.value) return [{ label: 'Hysteria（QUIC）', value: 'hysteria' }]
    const base = isReality.value
      ? NETWORK_ALL.filter((o) => REALITY_NETWORKS.includes(o.value))
      : NETWORK_ALL
    const allowed = allowedTransports.value
    // allowed 为 null（非可下发协议）时不裁剪：这些协议不进订阅，客户端维度不适用。
    if (!allowed) return base
    return base.filter((o) => allowed.includes(o.value))
  })

  // 安全层选项随协议变化（reality 仅 vless；ss 固定无；hy2 固定 tls），
  // 再按「下发客户端交集」收窄（issue #152）。
  const securityOptions = computed(() => {
    if (isHy.value) return [{ label: 'TLS（HY2 强制）', value: 'tls' }]
    if (isSs.value) return [{ label: '无（SS 自带加密）', value: 'none' }]
    const base = form.value.protocol === 'vless'
      ? [
          { label: 'Reality（推荐）', value: 'reality' },
          { label: 'TLS', value: 'tls' },
          { label: '无', value: 'none' },
        ]
      : [
          { label: 'TLS', value: 'tls' },
          { label: '无', value: 'none' },
        ]
    // 先按「协议本身允许哪些安全层」裁剪（真源是后端的协议注册表）：
    // vmess / trojan 没有 reality，SS 只有 none，HY2 只有 tls。
    const protoAllowed = protocolSecurities(form.value.protocol)
    const byProtocol = protoAllowed ? base.filter((o) => protoAllowed.includes(o.value)) : base
    // 再按「下发客户端交集」裁剪。
    const byClient = allowedSecurities.value
    if (!byClient || byClient.length === 0) return byProtocol
    const out = byProtocol.filter((o) => byClient.includes(o.value))
    // 交集为空（理论上不会发生）时退回协议层结果，绝不给出空下拉。
    return out.length > 0 ? out : byProtocol
  })

  /** 该协议是否真的有可选安全层（SS / HY2 / WG 是固定的，不给下拉）。 */
  const hasSecurityChoice = computed(() => securityOptions.value.length > 1)

  /** 安全层下拉是否显示：协议有得选、且不是「无附加安全层」的协议。 */
  const showSecuritySelect = computed(() => !hideSecurity.value && hasSecurityChoice.value)

  /**
   * 安全层固定时的说明文案（不给下拉，但要说清为什么）。
   *
   * 管理员看到「安全层这块没了」会以为功能丢了，必须给一句话解释。
   */
  const securityFixedNote = computed(() => {
    if (hideSecurity.value) return ''
    if (hasSecurityChoice.value) return ''
    const p = form.value.protocol
    if (p === 'hysteria') return 'HY2 是 QUIC 协议，强制 TLS（证书在下面「证书」区选择），没有其它安全层可选。'
    if (p === 'shadowsocks') return 'Shadowsocks 自带加密，没有附加安全层（固定为「无」）。'
    if (p === 'wireguard') return 'WireGuard 自带加密、固定 UDP 监听，没有安全层可选。'
    return ''
  })

  // Reality 仅 tcp/xhttp/grpc；ss 固定 tcp+none；hy2 固定 hysteria+tls；
  // socks/http/tunnel/wireguard 没有安全层也没有用户 —— 切换协议/安全时自动收敛，
  // 避免残留非法组合被后端打回
  watch(
    () => [form.value.protocol, form.value.security],
    () => {
      if (isReality.value && !REALITY_NETWORKS.includes(form.value.network)) form.value.network = 'tcp'
      if (isSs.value) {
        form.value.network = 'tcp'
        form.value.security = 'none'
      }
      if (isHy.value) {
        form.value.network = 'hysteria'
        form.value.security = 'tls'
      }
      if (isWg.value || isTunnel.value) {
        form.value.network = 'tcp'
        form.value.security = 'none'
      }
      if (isProxyProto.value) form.value.security = 'none'
    },
  )

  // 证书库（引用下拉 / PEM 回填 / 远程签发）
  const certs = useInboundCerts({ nodeId, form, isHy })
  const {
    loadCertificates,
    pemCertId,
    bestPemCert,
  } = certs

  const openCreate = () => {
    editing.value = null
    form.value = emptyForm()
    customAddress.value = false
    advOpen.value = false
    loadCertificates().then(() => {
      pemCertId.value = bestPemCert()?.id ?? null
    })
    loadRegions()
    modalOpen.value = true
  }

  const openEdit = (ib) => {
    editing.value = ib
    customAddress.value = !!String(ib.client_host || '').trim()
    form.value = formFromInbound(ib)
    advOpen.value = false
    loadCertificates().then(() => {
      // 编辑已有入站：优先回显它引用的那张（续签就是按这个 id 找节点的）；
      // 没引用（老的内联 PEM 用法）才按域名挑一张。
      pemCertId.value = form.value.tls_cert_id ?? bestPemCert()?.id ?? null
    })
    loadRegions()
    modalOpen.value = true
  }

  /* ── 从其他服务器导入（多选批量建）────────────────────────────
   * 均衡组要求组内配置一致：新建时把源服务器的入站原样搬过来。
   * per-node 字段（client_host / client_port = 对外地址/CDN 域名、对外端口）不复制，
   * 由新服务器自己填；其余（端口/SNI/Reality 密钥/QUIC/跳跃区间/客户端目标）原样。
   * 逐条走「回填表单 → 校验 → buildInboundPayload → create」同一套管线，
   * 单条失败不中断整批，最后汇总报告。
   */
  const importOpen = ref(false)
  const importNodes = ref([])
  const importNodeId = ref('')
  const importSourceRows = ref([])
  const importSelectedIds = ref([])
  const importLoading = ref(false)
  const importBusy = ref(false)

  const importNodeOptions = computed(() => [
    { label: '选择源服务器…', value: '' },
    ...importNodes.value.map((n) => ({ label: n.name, value: n.id })),
  ])
  const importInboundOptions = computed(() =>
    importSourceRows.value.map((r) => ({
      label: `${r.tag} · ${r.protocol}:${r.port}${r.remark ? ` · ${r.remark}` : ''}`,
      value: r.id,
    })))

  const toggleImport = async () => {
    importOpen.value = !importOpen.value
    if (importOpen.value && !importNodes.value.length) {
      try {
        const res = await adminApi.listNodes({ all: 1 })
        importNodes.value = Array.isArray(res) ? res : []
      } catch {
        /* 拉不到节点列表时面板照常打开，仅没有源可选 */
      }
    }
  }

  watch(importNodeId, async (id) => {
    importSourceRows.value = []
    importSelectedIds.value = []
    if (!id) return
    importLoading.value = true
    try {
      const res = await adminApi.listXrayInbounds(id)
      importSourceRows.value = (Array.isArray(res) ? res : res?.inbounds || []).slice()
    } catch (e) {
      toast.error(e.message || '读取源服务器入站失败')
    } finally {
      importLoading.value = false
    }
  })

  const importFrom = async () => {
    const picked = importSourceRows.value.filter((r) => importSelectedIds.value.includes(r.id))
    if (!picked.length) {
      toast.error('先勾选要导入的入站')
      return
    }
    importBusy.value = true
    let ok = 0
    const fails = []
    try {
      await loadCertificates()
      for (const src of picked) {
        try {
          // 与「编辑回填」同一套管线：联动 computed 会随 form.value 同步重算
          form.value = formFromInbound(src)
          // per-node 字段不搬：对外地址（CDN / IPv6 域名）与对外端口按新服务器自己填
          form.value.client_host = ''
          form.value.client_port = ''
          customAddress.value = false
          pemCertId.value = form.value.tls_cert_id ?? bestPemCert()?.id ?? null
          const invalid = validateInboundForm(form, {
            customAddress: customAddress.value,
            isTls: isTls.value,
            isHy: isHy.value,
            isReality: isReality.value,
            pemCertId: pemCertId.value,
          })
          if (invalid) {
            fails.push(`${src.tag}：${invalid.error}`)
            continue
          }
          const payload = buildInboundPayload(
            form,
            {
              isReality, isWs, isXhttp, isHttpupgrade, isTls, isSs,
              isProxyProto, isTunnel, isWg, isHy,
            },
            { forceServerNames: false, pemCertId },
          )
          await adminApi.createXrayInbound(nodeId.value, payload)
          ok += 1
        } catch (e) {
          fails.push(`${src.tag}：${e.message || '创建失败'}`)
        }
      }
    } finally {
      importBusy.value = false
    }
    if (ok > 0) {
      toast.success(`已导入 ${ok} 条${fails.length ? `，${fails.length} 条失败` : ''}（节点将秒级生效）`)
      importOpen.value = false
      importSelectedIds.value = []
      saved.value = true
      setTimeout(() => {
        saved.value = false
        modalOpen.value = false
      }, 900)
      await onSaved()
    } else {
      form.value = emptyForm()
      advOpen.value = false
    }
    if (fails.length) toast.error(fails.join('；'))
  }

  const generateReality = async () => {
    generating.value = true
    try {
      const res = await adminApi.generateRealityKeypair(nodeId.value)
      form.value.private_key = res.private_key
      form.value.public_key = res.public_key
      form.value.short_ids = res.short_id
      form.value.dest = res.dest
      form.value.server_names = res.server_name
      toast.success('已生成新的 Reality 密钥对')
    } catch (e) {
      toast.error(e.message || '生成失败')
    } finally {
      generating.value = false
    }
  }

  /**
   * 生成并回填 VLESS Encryption 的一对密钥（服务端 decryption + 客户端 encryption）。
   * @param {string} authKind x25519 / x25519_xorpub / mlkem768 / ...
   */
  const generateVlessEncryption = async (authKind) => {
    generatingVlessEnc.value = true
    try {
      const res = await adminApi.generateVlessEncryption(nodeId.value)
      const picked = pickVlessEncAuth(res?.auths, authKind)
      if (!picked) {
        toast.error('未返回可用的 VLESS Encryption 密钥')
        return
      }
      form.value.vless_decryption = picked.decryption
      form.value.vless_encryption = picked.encryption
      toast.success('已生成新的 VLESS Encryption 密钥')
    } catch (e) {
      toast.error(e.message || '生成失败')
    } finally {
      generatingVlessEnc.value = false
    }
  }

  const clearVlessEncryption = () => {
    form.value.vless_decryption = 'none'
    form.value.vless_encryption = 'none'
  }

  const save = async (forceServerNames = false) => {
    if (!nodeId.value) return
    const invalid = validateInboundForm(form, {
      customAddress: customAddress.value,
      isTls: isTls.value,
      isHy: isHy.value,
      isReality: isReality.value,
      pemCertId: pemCertId.value,
    })
    if (invalid) {
      toast.error(invalid.error)
      if (invalid.openAdvanced) advOpen.value = true
      return
    }
    saving.value = true
    try {
      const payload = buildInboundPayload(
        form,
        // 这里传的是 computed 本身（不是 .value）：buildInboundPayload 内部按 ref 读
        // （flags.isHy.value ...），传布尔会让所有分层字段整块消失（只剩基础字段）。
        {
          isReality,
          isWs,
          isXhttp,
          isHttpupgrade,
          isTls,
          isSs,
          isProxyProto,
          isTunnel,
          isWg,
          isHy,
        },
        { forceServerNames, pemCertId },
      )

      let res
      if (editing.value) {
        res = await adminApi.updateXrayInbound(nodeId.value, editing.value.id, payload)
        toast.success('入站已更新（节点将秒级生效）')
      } else {
        res = await adminApi.createXrayInbound(nodeId.value, payload)
        toast.success('入站已创建（节点将秒级生效）')
      }
      // REALITY 备用目标：保存成功但拨测没通过的条目会被丢弃，必须让管理员看见原因
      const rejected = res && res.reality_spares_rejected
      if (Array.isArray(rejected) && rejected.length) {
        const detail = rejected.map((r) => `${r.dest}：${r.reason}`).join('；')
        toast.warning(`有 ${rejected.length} 个备用目标未保存（${detail}）`)
      }
      // 成功反馈：按钮短暂变对勾（Submit Morph 成功段），再关弹窗
      saved.value = true
      setTimeout(() => {
        saved.value = false
        modalOpen.value = false
      }, 900)
      await onSaved()
    } catch (e) {
      // issue #57：后端拦下「serverNames 与 dest 不是同一站点」的配置。
      // 少数场景是合理的（dest 是 CDN，一张证书覆盖多个域名），所以给确认通道，不写死拒绝。
      if (e.code === 422 && /serverNames/i.test(String(e.message || ''))) {
        if (confirm(`${e.message}\n\n确认这些域名确实由 dest 的同一张证书覆盖，继续保存？`)) {
          return save(true)
        }
        // 取消：把原因留在屏幕上，别静默什么都不发生
        toast.error(e.message)
        return
      }
      toast.error(e.message || '保存失败')
    } finally {
      saving.value = false
    }
  }

  return {
    ...certs,
    form,
    advOpen,
    regionChoices,
    staleRegionChoice,
    strictRegions,
    customAddress,
    modalOpen,
    editing,
    saving,
    saved,
    generating,
    generatingVlessEnc,
    // 下发客户端（issue #152）：表单顶部「先选客户端」那一段
    clientTargets,
    clientTargetsHint,
    targetLabel,
    isPublicGroupMode,
    allowedProtocols,
    allowedTransports,
    allowedSecurities,
    hasSecurityChoice,
    showSecuritySelect,
    securityFixedNote,
    realityWarning,
    protocolOptionsFiltered,
    isReality,
    listenOptions,
    listenFamily,
    isTls,
    isWs,
    isXhttp,
    isHttpupgrade,
    isSs,
    ssIs2022,
    isSocks,
    isHttp,
    isProxyProto,
    isTunnel,
    isWg,
    hideTransport,
    hideSecurity,
    isHy,
    isHyBrutal,
    networkOptions,
    securityOptions,
    openCreate,
    openEdit,
    generateReality,
    generateVlessEncryption,
    clearVlessEncryption,
    save,
    // 从其他服务器导入（多选批量建）
    importOpen,
    importNodeId,
    importSelectedIds,
    importNodeOptions,
    importInboundOptions,
    importLoading,
    importBusy,
    toggleImport,
    importFrom,
  }
}
