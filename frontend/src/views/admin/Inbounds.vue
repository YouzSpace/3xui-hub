<script setup>
/**
 * 节点（入站/协议）一级页面 —— 对齐 FLYX 的「节点」页。
 *
 * 与旧的 XrayInbounds.vue 的关系：那是挂在「Xray 高级配置」里的单节点入站页，
 * 这里把它提成一级页面，并加上 FLYX 的浏览能力（表单/校验/弹窗仍复用同一套）：
 *   - 三视图：卡片 / 表格 / 紧凑列表（选择记 localStorage；视图组件在 components/admin/inbound/）
 *   - 按服务器分组（卡片/列表视图下面包组，表格视图是平铺 + 服务器列）
 *   - 五维筛选：服务器 / 地区 / 协议 / 是否中转 / 运行状态
 *   - 排序：默认 / 名称 / 端口；搜索：名称（tag / 备注）/ 端口
 *   - 批量：全选、启用、停用、删除（启停是逐条改 enabled 的循环，后端没有批量启停接口）
 *
 * client_targets（PR #159）的分组口径在 composables/inboundGroups.js，表格视图直接
 * 复用 InboundTable.vue 的「按客户端 / 全部入站」两种模式 —— 分桶、表单联动、校验都不重写。
 */
import { ref, computed, watch, provide, onMounted } from 'vue'
import Card from '@/components/ui/Card.vue'
import Button from '@/components/ui/Button.vue'
import Icon from '@/components/ui/Icon.vue'
import Input from '@/components/ui/Input.vue'
import Select from '@/components/ui/Select.vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'
import { useInboundForm } from '@/composables/useInboundForm'
import { useInboundScan } from '@/composables/useInboundScan'
import { useInboundHop } from '@/composables/useInboundHop'
import { protocolOptions } from '@/composables/inboundFormModel'
import { sortByTargets, sortInbounds } from '@/composables/inboundGroups'
import { statusOf, protocolLabel } from '@/components/admin/inbound/inboundDisplay'
import { INBOUND_CTX } from '@/components/admin/inbound/formContext'
import InboundTable from '@/components/admin/inbound/InboundTable.vue'
import InboundCardView from '@/components/admin/inbound/InboundCardView.vue'
import InboundListView from '@/components/admin/inbound/InboundListView.vue'
import InboundFormModal from '@/components/admin/inbound/InboundFormModal.vue'
import InboundScanModal from '@/components/admin/inbound/InboundScanModal.vue'
import InboundHopModal from '@/components/admin/inbound/InboundHopModal.vue'
import InboundRelayModal from '@/components/admin/inbound/InboundRelayModal.vue'
import InboundShareModal from '@/components/admin/inbound/InboundShareModal.vue'

const toast = useToast()

/* ── 视图 / 排序的持久化（隐私模式下 localStorage 可能直接抛错，读不到就用默认值） ── */

const readPref = (key, allowed, fallback) => {
  try {
    const v = localStorage.getItem(key)
    return allowed.includes(v) ? v : fallback
  } catch {
    return fallback
  }
}
const writePref = (key, value) => {
  try {
    localStorage.setItem(key, value)
  } catch {
    /* 存不了不影响使用：只丢掉「记住上次选择」 */
  }
}

/* ── 视图 / 筛选 / 排序（FLYX 的三视图 + 五维筛选 + 排序） ────────── */

const VIEW_KEY = 'inbounds-view-mode'
const VIEW_MODES = ['cards', 'table', 'list']
const viewMode = ref(readPref(VIEW_KEY, VIEW_MODES, 'cards'))
watch(viewMode, (v) => writePref(VIEW_KEY, v))

const SORT_KEY = 'inbounds-sort-mode'
const SORT_MODES = ['default', 'name_asc', 'port_asc']
const sortMode = ref(readPref(SORT_KEY, SORT_MODES, 'default'))
watch(sortMode, (v) => writePref(SORT_KEY, v))

const search = ref('')
const serverFilter = ref('all')
const regionFilter = ref('all')
const protocolFilter = ref('all')
const relayFilter = ref('all') // all / relayed / direct
const statusFilter = ref('all') // all / running / issue / disabled

/* ── 数据：全部 xray 服务器 × 各自入站 ──────────────────────────── */

const nodes = ref([])
const loading = ref(true)
const loadError = ref('')
// 跨服务器聚合后的入站行：每条补上 __nodeId / __nodeName / __nodeOnline / __regionName
const rows = ref([])
// 同一节点上端口跳跃能力（agent ≥ 1.0.7）与当前节点正在跳的条目
const hopSupportedByNode = ref({})
const hopMinAgentVersion = ref('1.0.7')
// 「是否中转」来自出站：某个节点的某个入站被别的节点当日中转目标时，记在目标入站上
const relayTargets = ref(new Set()) // `${nodeId}:${inboundId}`

const isXrayNode = (n) => n?.driver_type === 'xray'

/** 把「是否被当中转落地」写到行上（视图组件直接读 ib.__relayed）。 */
const applyRelayFlags = () => {
  for (const ib of rows.value) {
    ib.__relayed = relayTargets.value.has(`${ib.__nodeId}:${ib.id}`)
  }
}

/** 拉一台服务器：失败只记下来，不拖垮整页。 */
const fetchNode = async (n) => {
  try {
    const [data, outboundData] = await Promise.all([
      adminApi.listXrayInbounds(n.id),
      adminApi.listXrayOutbounds(n.id).catch(() => null),
    ])
    return { node: n, data, outbounds: outboundData?.outbounds || [] }
  } catch (e) {
    return { node: n, error: e, outbounds: [] }
  }
}

const fetchAll = async () => {
  loading.value = true
  loadError.value = ''
  try {
    const res = await adminApi.listNodes({ all: 1 })
    const list = (Array.isArray(res) ? res : []).filter(isXrayNode)
    nodes.value = list

    const results = await Promise.all(list.map(fetchNode))

    const out = []
    const hopMap = {}
    const targets = new Set()
    const failed = []
    for (const r of results) {
      hopMap[r.node.id] = r.data?.hop_supported !== false
      if (r.data?.hop_min_agent_version) hopMinAgentVersion.value = r.data.hop_min_agent_version
      // 中转落地：出站里带 relay_target_* 的 (目标节点, 目标入站) 就是被中转的入站
      for (const ob of r.outbounds) {
        if (ob.relay_target_node_id != null && ob.relay_target_inbound_id != null) {
          targets.add(`${ob.relay_target_node_id}:${ob.relay_target_inbound_id}`)
        }
      }
      if (r.error) {
        failed.push(r.node.name)
        continue
      }
      for (const ib of r.data?.inbounds || []) {
        out.push({
          ...ib,
          __nodeId: r.node.id,
          __nodeName: r.node.name,
          __nodeOnline: r.node.status === 'online',
          __regionName: ib.region_name || '',
        })
      }
    }
    hopSupportedByNode.value = hopMap
    relayTargets.value = targets
    rows.value = out
    applyRelayFlags()
    // 勾选里已经不在的入站（被别处删掉）要清出去，否则批量操作会带上不存在的条目
    const alive = new Set(out.map((ib) => `${ib.__nodeId}:${ib.id}`))
    selectedKeys.value = selectedKeys.value.filter((k) => alive.has(k))
    if (failed.length) {
      loadError.value = `${failed.length} 台服务器的入站加载失败：${failed.join('、')}（其余已显示）`
    }
  } catch (e) {
    loadError.value = e.message || '加载失败'
    nodes.value = []
    rows.value = []
  } finally {
    loading.value = false
  }
}

const reload = async () => fetchAll()

onMounted(fetchAll)

/* ── 筛选选项 ──────────────────────────────────────────────────── */

const serverOptions = computed(() => [
  { label: '全部服务器', value: 'all' },
  ...nodes.value.map((n) => ({ label: n.name, value: n.id })),
])

const regionOptions = computed(() => {
  const names = new Set()
  for (const ib of rows.value) if (ib.__regionName) names.add(ib.__regionName)
  return [
    { label: '全部地区', value: 'all' },
    ...[...names].sort((a, b) => a.localeCompare(b, 'zh-CN')).map((n) => ({ label: n, value: n })),
  ]
})

const protocolOptionsAll = computed(() => {
  const seen = new Set(rows.value.map((ib) => ib.protocol))
  return [
    { label: '全部协议', value: 'all' },
    ...protocolOptions
      .filter((o) => seen.has(o.value))
      .map((o) => ({ label: protocolLabel(o.value), value: o.value })),
  ]
})

const relayOptions = [
  { label: '全部（中转 / 直连）', value: 'all' },
  { label: '仅已中转', value: 'relayed' },
  { label: '仅直连', value: 'direct' },
]

const sortOptions = [
  { label: '默认排序', value: 'default' },
  { label: '名称升序', value: 'name_asc' },
  { label: '端口升序', value: 'port_asc' },
]

const statusOptions = [
  { label: '全部状态', value: 'all' },
  { label: '运行中', value: 'running' },
  { label: '异常', value: 'issue' },
  { label: '已停用', value: 'disabled' },
]

const statusCounts = computed(() => {
  const c = { all: rows.value.length, running: 0, issue: 0, disabled: 0 }
  for (const ib of rows.value) c[statusOf(ib).key] += 1
  return c
})

/* ── 过滤 + 排序 ───────────────────────────────────────────────── */

const filtered = computed(() => {
  const kw = search.value.trim().toLowerCase()
  const matched = rows.value.filter((ib) => {
    if (serverFilter.value !== 'all' && ib.__nodeId !== serverFilter.value) return false
    if (regionFilter.value !== 'all' && (ib.__regionName || '') !== regionFilter.value) return false
    if (protocolFilter.value !== 'all' && ib.protocol !== protocolFilter.value) return false
    if (relayFilter.value === 'relayed' && !ib.__relayed) return false
    if (relayFilter.value === 'direct' && ib.__relayed) return false
    if (statusFilter.value !== 'all' && statusOf(ib).key !== statusFilter.value) return false
    if (kw) {
      const hay = [ib.tag, ib.remark, String(ib.port), protocolLabel(ib.protocol), ib.__nodeName]
        .filter(Boolean)
        .join(' ')
        .toLowerCase()
      if (!hay.includes(kw)) return false
    }
    return true
  })
  return sortInbounds(matched, sortMode.value)
})

// 表格视图的默认次序与旧表一致（按下发客户端），列表/卡片视图按服务器分组。
const tableRows = computed(() => sortByTargets(filtered.value, (ib) => `${ib.__nodeId}:${ib.id}`))

const groups = computed(() => {
  const byNode = new Map()
  for (const ib of filtered.value) {
    if (!byNode.has(ib.__nodeId)) byNode.set(ib.__nodeId, { node: ib.__nodeName, items: [] })
    byNode.get(ib.__nodeId).items.push(ib)
  }
  const out = [...byNode.entries()].map(([nodeId, g]) => ({ key: `node:${nodeId}`, nodeId, ...g }))
  // 默认次序：管理员习惯看到「公共组在前」，按服务器分组时服务器顺序按节点列表
  const order = new Map(nodes.value.map((n, i) => [n.id, i]))
  out.sort((a, b) => (order.get(a.nodeId) ?? 0) - (order.get(b.nodeId) ?? 0))
  return out
})

const hasFilters = computed(
  () =>
    !!search.value.trim() ||
    serverFilter.value !== 'all' ||
    regionFilter.value !== 'all' ||
    protocolFilter.value !== 'all' ||
    relayFilter.value !== 'all' ||
    statusFilter.value !== 'all',
)

const resetFilters = () => {
  search.value = ''
  serverFilter.value = 'all'
  regionFilter.value = 'all'
  protocolFilter.value = 'all'
  relayFilter.value = 'all'
  statusFilter.value = 'all'
}

/* ── 勾选 / 批量 ───────────────────────────────────────────────── */

// 勾选集合存「节点:入站」键 — 跨服务器的入站 id 会重复，单靠 id 会误删
const selectedKeys = ref([])

/** 跨服务器的唯一键：同一条入站 id 在不同节点上会重复。 */
const keyOf = (ib) => `${ib.__nodeId}:${ib.id}`

const selectedRows = computed(() =>
  rows.value.filter((ib) => selectedKeys.value.includes(keyOf(ib))),
)
const selectedCount = computed(() => selectedRows.value.length)

const toggleRow = (ib) => {
  const k = keyOf(ib)
  selectedKeys.value = selectedKeys.value.includes(k)
    ? selectedKeys.value.filter((x) => x !== k)
    : [...selectedKeys.value, k]
}

const allVisibleSelected = computed(
  () =>
    filtered.value.length > 0 &&
    filtered.value.every((ib) => selectedKeys.value.includes(keyOf(ib))),
)
const toggleSelectAll = () => {
  if (allVisibleSelected.value) {
    const visible = new Set(filtered.value.map(keyOf))
    selectedKeys.value = selectedKeys.value.filter((k) => !visible.has(k))
  } else {
    selectedKeys.value = [...new Set([...selectedKeys.value, ...filtered.value.map(keyOf)])]
  }
}

// 勾选后消失的行（被筛掉）不算数：只对当前可见集合做批量操作
const batchBusy = ref(false)
const togglingKey = ref('')

/** 单条启停：改 enabled 走同一个更新接口（全量提交 = 编辑回填 + enabled）。 */
const toggleEnabled = async (ib) => {
  const key = keyOf(ib)
  togglingKey.value = key
  try {
    await adminApi.updateXrayInbound(ib.__nodeId, ib.id, { enabled: !ib.enabled })
    ib.enabled = !ib.enabled
    toast.success(`已${ib.enabled ? '启用' : '停用'} ${ib.tag}`)
  } catch (e) {
    toast.error(e.message || '操作失败')
  } finally {
    togglingKey.value = ''
  }
}

const setEnabledSelected = async (enabled) => {
  if (!selectedCount.value) return
  batchBusy.value = true
  let done = 0
  let failed = 0
  for (const ib of selectedRows.value) {
    try {
      await adminApi.updateXrayInbound(ib.__nodeId, ib.id, { enabled })
      ib.enabled = enabled
      done += 1
    } catch {
      failed += 1
    }
  }
  batchBusy.value = false
  if (failed) toast.error(`已${enabled ? '启用' : '停用'} ${done} 个，${failed} 个失败`)
  else toast.success(`已${enabled ? '启用' : '停用'} ${done} 个入站`)
}

const removeSelected = async () => {
  const picked = selectedRows.value
  if (!picked.length) return
  const list = picked.map((ib) => `${ib.__nodeName} / ${ib.tag}（端口 ${ib.port}）`).join('\n')
  if (!confirm(`确定删除选中的 ${picked.length} 个入站？\n${list}\n删除后不可恢复。`)) return

  batchBusy.value = true
  // 批量删除接口按节点：按 __nodeId 分组分别调用
  const byNode = new Map()
  for (const ib of picked) {
    if (!byNode.has(ib.__nodeId)) byNode.set(ib.__nodeId, [])
    byNode.get(ib.__nodeId).push(ib)
  }
  let done = 0
  let failed = 0
  try {
    for (const [nodeId, items] of byNode) {
      const res = await adminApi.batchDeleteXrayInbounds(nodeId, items.map((ib) => ib.id))
      done += res?.deleted?.length || 0
      failed += res?.failed?.length || 0
    }
    if (failed) toast.error(`已删除 ${done} 个，${failed} 个失败（可能已被别处删除）`)
    else toast.success(`已删除 ${done} 个入站`)
    selectedKeys.value = []
    await reload()
  } catch (e) {
    toast.error(e.message || '批量删除失败')
  } finally {
    batchBusy.value = false
  }
}

const remove = async (ib) => {
  if (!confirm(`删除入站 ${ib.tag}（端口 ${ib.port}）？`)) return
  try {
    await adminApi.deleteXrayInbound(ib.__nodeId, ib.id)
    selectedKeys.value = selectedKeys.value.filter((k) => k !== keyOf(ib))
    toast.success('已删除')
    await reload()
  } catch (e) {
    toast.error(e.message || '删除失败')
  }
}

/* ── 表单 / 证书 / Reality 检测 / 端口跳跃（沿用单节点入站的同一套） ──
 *
 * 节点页跨服务器：表单绑定「当前选中的服务器」。新建时取筛选里的服务器，
 * 没有就用第一台；编辑某条入站时临时把表单节点指到它所在服务器。
 */
const formNodeId = ref(null)
const nodeVersionOf = (nodeId) => nodes.value.find((n) => n.id === nodeId)?.xray_version || ''
// 每台节点各自的端口跳跃能力：当前表单节点决定 hopSupported
const hopSupported = computed(() => hopSupportedByNode.value[formNodeId.value] !== false)

const formApi = useInboundForm({ nodeId: formNodeId, onSaved: reload, nodeVersion: computed(() => nodeVersionOf(formNodeId.value)) })
const scan = useInboundScan({ nodeId: formNodeId, form: formApi.form })
const hop = useInboundHop({ nodeId: formNodeId, hopSupported, reload })

const ctx = { ...formApi, ...scan, ...hop, nodeId: formNodeId, hopSupported, hopMinAgentVersion }
// provide 给字段组件与三个弹窗（与 XrayInbounds.vue 完全相同的契约）
provide(INBOUND_CTX, ctx)

const openCreate = () => {
  const fallback = serverFilter.value !== 'all' ? serverFilter.value : nodes.value[0]?.id || null
  formNodeId.value = fallback
  formApi.loadNodeHost?.()
  formApi.openCreate()
}


const openEdit = (ib) => {
  formNodeId.value = ib.__nodeId
  formApi.loadNodeHost?.()
  formApi.openEdit(ib)
}

const openHopFor = (ib) => {
  formNodeId.value = ib.__nodeId
  hop.openHop(ib)
}

/** 节点页的端口跳跃按钮是否可用：只看该行服务器是否够新。 */
const hopSupportedFor = (ib) => hopSupportedByNode.value[ib.__nodeId] !== false

/* ── 单条入站的中转 / 分享（对齐 FLYX 的 relay-modal / share.tsx） ──
 *
 * 两个弹窗都只拿「当前这条入站 + 它所在服务器」：中转弹窗据此预填落地地址
 * （节点 host + 入站端口），分享弹窗据此渲染客户端连接参数。
 *
 * 作用范围：节点页（本页）的入站行；Xray 高级配置里的单节点页（XrayInbounds.vue）
 * 本轮没有挂这两个入口 —— 任务范围内只改节点页，那边保持原样。 */
const relayTarget = ref(null)
const shareTarget = ref(null)
const relayOpen = ref(false)
const shareOpen = ref(false)

const nodeOf = (ib) => nodes.value.find((n) => n.id === ib.__nodeId) || null

const openRelayFor = (ib) => {
  relayTarget.value = ib
  relayOpen.value = true
}
const openShareFor = (ib) => {
  shareTarget.value = ib
  shareOpen.value = true
}

/** 中转规则增删后刷新列表：行上的「中转」标签来自出站聚合，规则变了要重新拉。 */
const onRelayChanged = () => fetchAll()

onMounted(() => {
  // 表单打开后回填节点 host（HY2 证书按它做域名匹配）
  formApi.loadNodeHost?.()
})

/* ── 视图辅助 ─────────────────────────────────────────────────── */

const canCreate = computed(() => nodes.value.length > 0)

// 与 InboundTable 同契约：节点页直接用它，只把勾选/事件接到跨服务器集合上
const selectedIdsForTable = computed({
  get: () => selectedKeys.value,
  set: (v) => { selectedKeys.value = v },
})
</script>

<template>
<div class="ib-page">
  <div class="an-head">
    <div>
      <h1 class="ch-page-title">节点</h1>
      <p class="ch-desc">
        客户端最终连上的入口：入站 = 协议 / 端口 / 传输 / 安全层。Reality 密钥由面板生成并随配置下发，节点零操作。
      </p>
    </div>
    <div class="ib-head-actions">
      <Button variant="ghost" size="sm" :loading="loading" @click="reload">
        <Icon name="refresh" :size="16" /> 刷新
      </Button>
      <Button variant="primary" size="sm" :disabled="!canCreate" @click="openCreate">
        <Icon name="plus" :size="16" /> 新建入站
      </Button>
    </div>
  </div>

  <p v-if="loadError" class="ib-warn">{{ loadError }}</p>

  <!-- ── 工具栏：搜索 / 五维筛选 / 排序 / 视图 ── -->
  <Card class="ib-toolbar-card">
    <div class="ib-toolbar">
      <div class="ib-search">
        <Icon name="search" :size="16" />
        <Input v-model="search" placeholder="搜索名称、备注、端口" size="sm" />
      </div>
      <div class="ib-filters">
        <Select v-model="serverFilter" :options="serverOptions" size="sm" wrapper-class="ib-filter" aria-label="按服务器筛选" />
        <Select v-model="regionFilter" :options="regionOptions" size="sm" wrapper-class="ib-filter" aria-label="按地区筛选" />
        <Select v-model="protocolFilter" :options="protocolOptionsAll" size="sm" wrapper-class="ib-filter" aria-label="按协议筛选" />
        <Select v-model="relayFilter" :options="relayOptions" size="sm" wrapper-class="ib-filter" aria-label="按是否中转筛选" />
        <Select v-model="statusFilter" :options="statusOptions" size="sm" wrapper-class="ib-filter" aria-label="按运行状态筛选" />
        <Select v-model="sortMode" :options="sortOptions" size="sm" wrapper-class="ib-filter" aria-label="排序方式" />
        <Button v-if="hasFilters" variant="ghost" size="sm" @click="resetFilters">清除筛选</Button>
      </div>
      <div class="ib-viewswitch" role="group" aria-label="视图模式">
        <button
          type="button"
          class="ib-vbtn"
          :class="{ active: viewMode === 'cards' }"
          title="卡片"
          @click="viewMode = 'cards'"
        >
          <Icon name="layers" :size="15" /> 卡片
        </button>
        <button
          type="button"
          class="ib-vbtn"
          :class="{ active: viewMode === 'table' }"
          title="表格"
          @click="viewMode = 'table'"
        >
          <Icon name="menu" :size="15" /> 表格
        </button>
        <button
          type="button"
          class="ib-vbtn"
          :class="{ active: viewMode === 'list' }"
          title="紧凑列表"
          @click="viewMode = 'list'"
        >
          <Icon name="inbox" :size="15" /> 列表
        </button>
      </div>
    </div>

    <!-- 状态计数（FLYX 用胶囊筛选条；这里用计数展示 + 状态下拉已在上方） -->
    <div class="ib-statusbar">
      <span class="an-summary-chip">全部 <strong>{{ statusCounts.all }}</strong></span>
      <span class="an-summary-chip">运行中 <strong>{{ statusCounts.running }}</strong></span>
      <span class="an-summary-chip" :class="{ 'an-summary-chip--zero': !statusCounts.issue }">
        异常 <strong>{{ statusCounts.issue }}</strong>
      </span>
      <span class="an-summary-chip" :class="{ 'an-summary-chip--zero': !statusCounts.disabled }">
        已停用 <strong>{{ statusCounts.disabled }}</strong>
      </span>
    </div>
  </Card>

  <!-- ── 批量操作条 ── -->
  <div class="ib-bulkbar">
    <label class="ib-checkall">
      <input
        type="checkbox"
        :checked="allVisibleSelected"
        :disabled="filtered.length === 0"
        @change="toggleSelectAll"
      />
      全选当前 {{ filtered.length }} 条
    </label>
    <template v-if="selectedCount">
      <span class="an-bulk-count">
        {{ selectedCount }} 个已选
        <button class="an-bulk-clear" type="button" title="清空选择" @click="selectedKeys = []">×</button>
      </span>
      <div class="ib-bulk-actions">
        <Button size="sm" variant="secondary" :loading="batchBusy" @click="setEnabledSelected(true)">启用</Button>
        <Button size="sm" variant="secondary" :loading="batchBusy" @click="setEnabledSelected(false)">停用</Button>
        <Button size="sm" variant="danger" :loading="batchBusy" @click="removeSelected">
          <Icon name="trash" :size="14" /> 删除选中
        </Button>
      </div>
    </template>
  </div>

  <!-- ── 卡片视图（按服务器分组） ── -->
  <div v-if="loading" class="ch-empty">加载中…</div>
  <InboundCardView
    v-else-if="viewMode === 'cards'"
    :groups="groups"
    :selected-keys="selectedKeys"
    :hop-min-agent-version="hopMinAgentVersion"
    :toggling-key="togglingKey"
    :hop-supported-for="hopSupportedFor"
    @toggle-row="toggleRow"
    @toggle-enabled="toggleEnabled"
    @edit="openEdit"
    @delete="remove"
    @hop="openHopFor"
    @relay="openRelayFor"
    @share="openShareFor"
  />

  <!-- ── 紧凑列表视图（按服务器分组） ── -->
  <InboundListView
    v-else-if="viewMode === 'list'"
    :groups="groups"
    :selected-keys="selectedKeys"
    @toggle-row="toggleRow"
    @edit="openEdit"
    @delete="remove"
    @relay="openRelayFor"
    @share="openShareFor"
  />

  <!-- ── 表格视图：直接复用 PR #159 的 InboundTable（分组 / 平铺两种模式都在） ── -->
  <InboundTable
    v-else
    v-model:selected-ids="selectedIdsForTable"
    :inbounds="tableRows"
    :loading="loading"
    :show-server="true"
    :hop-supported="true"
    :hop-min-agent-version="hopMinAgentVersion"
    :on-toggle="toggleEnabled"
    :toggling-id="null"
    @edit="openEdit"
    @delete="remove"
    @hop="openHopFor"
    @relay="openRelayFor"
    @share="openShareFor"
  />

  <div v-if="!loading && filtered.length === 0" class="ch-empty">
    {{ rows.length === 0 ? (canCreate ? '还没有入站 —— 点右上角「新建入站」开始' : '还没有 xray 服务器，请先到「服务器」页添加') : '没有匹配的入站，换个关键词或筛选条件试试' }}
  </div>

  <!-- 表单与两个弹窗：与 XrayInbounds.vue 同一套组件，client_targets 分桶/联动/校验都在里面 -->
  <InboundFormModal />
  <InboundScanModal />
  <InboundHopModal />
  <InboundRelayModal
    v-model="relayOpen"
    :inbound="relayTarget"
    :node="relayTarget ? nodeOf(relayTarget) : null"
    @changed="onRelayChanged"
  />
  <InboundShareModal
    v-model="shareOpen"
    :inbound="shareTarget"
    :node="shareTarget ? nodeOf(shareTarget) : null"
  />
</div>
</template>

<style scoped src="@/assets/styles/pages/admin/Inbounds.css"></style>
