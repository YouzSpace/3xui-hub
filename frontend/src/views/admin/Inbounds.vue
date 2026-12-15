<script setup>
/**
 * 节点（入站/协议）一级页面 —— 「节点」页。
 *
 * 与旧的 XrayInbounds.vue 的关系：那是挂在「Xray 高级配置」里的单节点入站页，
 * 这里把它提成一级页面，并加上 的浏览能力（表单/校验/弹窗仍复用同一套）：
 *   - 三视图：卡片 / 表格 / 紧凑列表（选择记 localStorage；视图组件在 components/admin/inbound/）
 *   - 按服务器分组（卡片/列表视图下面包组，表格视图是平铺 + 服务器列）
 *   - 五维筛选：服务器 / 地区 / 协议 / 是否中转 / 运行状态
 *   - 排序：默认 / 名称 / 端口；搜索：名称（tag / 备注）/ 端口
 *   - 批量：全选、启用、停用、删除（启停是逐条改 enabled 的循环，后端没有批量启停接口）
 *   - 「全部服务器」走后端扁平分页（issue #160）：GET /xray-inbounds?page=&per_page=50，
 *     不再对每台节点并发拉入站 + 出站；单台模式仍是原来的懒加载 + 缓存。
 *   - 全部服务器模式下筛选也下推后端（q / protocol / status / region），页码与筛选同步到
 *     URL：只在当前页过滤会把其它页的命中藏起来，等于功能退化（issue #160 后续）。
 *     单台模式仍是前端过滤（该节点已全量在内存里，不需要再请求）。
 *
 * client_targets（PR #159）的分组口径在 composables/inboundGroups.js，表格视图直接
 * 复用 InboundTable.vue 的「按客户端 / 全部入站」两种模式 —— 分桶、表单联动、校验都不重写。
 */
import { ref, computed, watch, provide, onMounted, onUnmounted } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import Card from '@/components/ui/Card.vue'
import Button from '@/components/ui/Button.vue'
import Icon from '@/components/ui/Icon.vue'
import Skeleton from '@/components/ui/Skeleton.vue'
import Input from '@/components/ui/Input.vue'
import Pagination from '@/components/ui/Pagination.vue'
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
import InboundFormModal from '@/components/admin/inbound/InboundFormModal.vue'
import InboundScanModal from '@/components/admin/inbound/InboundScanModal.vue'
import InboundHopModal from '@/components/admin/inbound/InboundHopModal.vue'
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

/* ── 视图 / 筛选 / 排序（的三视图 + 五维筛选 + 排序） ────────── */

const VIEW_KEY = 'inbounds-view-mode'
const VIEW_MODES = ['cards', 'table']
const viewMode = ref(readPref(VIEW_KEY, VIEW_MODES, 'cards'))
watch(viewMode, (v) => writePref(VIEW_KEY, v))

const SORT_KEY = 'inbounds-sort-mode'
const SORT_MODES = ['default', 'name_asc']
const sortMode = ref(readPref(SORT_KEY, SORT_MODES, 'default'))
watch(sortMode, (v) => writePref(SORT_KEY, v))

const search = ref('')
// 首屏默认选中第一台服务器（加载完节点列表后填），所以这里初值不是 'all'
const serverFilter = ref('all')
// 首台节点 id：节点列表拉到后才知道
const firstNodeId = ref(null)
// 首屏加载中：屏蔽 serverFilter 的 watch（避免与 fetchInitial 自己那次 apply 重复）
let initializing = false
// 地区下拉：全部模式下 value 是地区名（与后端 region 参数同名口径），单台模式也存名称
const regionFilter = ref('all')
const protocolFilter = ref('all')
const statusFilter = ref('all') // all / running / issue / disabled

/* ── 数据：按需加载（单台懒加载 + 全部走后端分页，issue #160） ── */
const route = useRoute()
const router = useRouter()

const nodes = ref([])
const loading = ref(true)
const loadError = ref('')

// 全部模式：GET /xray-inbounds?page=&per_page=50，按 node_id, sort, id 扁平分页，
// 每行自带 node_id / node_name / node_online / relayed；页码走路由 ?page=。
const PAGE_SIZE = 50
const page = computed(() => {
  const p = parseInt(route.query.page, 10)
  return Number.isFinite(p) && p >= 1 ? p : 1
})
const pagination = ref({ current_page: 1, last_page: 1, total: 0, per_page: PAGE_SIZE })
const hasNextPage = computed(() => pagination.value.current_page < Math.max(1, pagination.value.last_page))

/**
 * 筛选下推（仅「全部服务器」模式）：任何筛选变化都回到第 1 页，并把筛选值带给端点。
 *
 * 之前只在当前页的 50 行上过滤 —— 搜「hy2」看不到其它页的命中，是功能退化。
 * 单台模式仍在内存里过滤（该节点已全量加载，不需要再请求）。
 */
const activeFilters = () => ({
  q: search.value.trim(),
  protocol: protocolFilter.value !== 'all' ? protocolFilter.value : '',
  status: statusFilter.value !== 'all' ? statusFilter.value : '',
  region: regionFilter.value !== 'all' ? regionFilter.value : '',
})

/** 实际发给后端的筛选参数：空值不传（不传 = 不筛选，与旧请求完全一致）。 */
const activeFilterParams = () => {
  const params = {}
  for (const [key, value] of Object.entries(activeFilters())) if (value) params[key] = value
  return params
}

/** 把当前筛选写进 query（空值删掉，地址栏不留 ?q=&protocol=）。 */
const filtersInQuery = (base) => {
  const query = { ...base }
  for (const [key, value] of Object.entries(activeFilters())) {
    if (value) query[key] = value
    else delete query[key]
  }
  return query
}

// 筛选变化后强制从第 1 页取（路由 replace 是异步的，不等它回写再算 page）。
let pendingPage = null
// 首屏回填 / 重置筛选时屏蔽自动重拉（这两条路径会自己调 apply）。
let skipAutoApply = false
// 搜索框防抖；下拉切换立即生效。
let searchTimer = null
// 离开页面时清掉挂起的搜索防抖：否则旧页面的定时器到点后会带着旧筛选条件改写新页面 URL。
onUnmounted(() => {
  clearTimeout(searchTimer)
  searchTimer = null
})

const goToPage = (next) => {
  const target = Math.max(1, next)
  if (target !== page.value) router.push({ query: { ...route.query, page: String(target) } })
}
const prevPage = () => goToPage(page.value - 1)
const nextPage = () => goToPage(page.value + 1)

/** 'all' = 全部服务器（只渲染后端分页的一页）；'node' = 单台（渲染该节点缓存的全部）。 */
const mode = ref('node')

/** 一条后端分页行 → 视图行（字段口径与单台聚合时完全一致，视图组件不用改）。 */
const rowOfPageItem = (ib) => ({
  ...ib,
  __nodeId: ib.node_id,
  __nodeName: ib.node_name || '',
  __nodeOnline: !!ib.node_online,
  __regionName: ib.region_name || '',
  __relayed: !!ib.relayed,
})

const rows = ref([])
// 同一节点上端口跳跃能力（agent ≥ 1.0.7）与当前节点正在跳的条目
const hopSupportedByNode = ref({})
const hopMinAgentVersion = ref('1.0.7')

// nodeCache: nodeId -> { node, inbounds, outbounds, hopSupported, hopMinAgentVersion } | { error }
const nodeCache = ref({})
const nodeInFlight = new Map() // 同一台的并发请求合并成一个 promise
const isXrayNode = (n) => n?.driver_type === 'xray'

/** 拉一台服务器的入站 + 出站（带缓存 + 并发去重；失败降级成 error 条目，不拖垮整页）。 */
const fetchNode = (n) => {
  if (nodeCache.value[n.id] && !nodeCache.value[n.id].error) {
    return Promise.resolve(nodeCache.value[n.id])
  }
  if (nodeInFlight.has(n.id)) return nodeInFlight.get(n.id)

  const p = (async () => {
    let entry
    try {
      const [data, outbounds] = await Promise.all([
        adminApi.listXrayInbounds(n.id),
        adminApi.listXrayOutbounds(n.id).catch(() => null),
      ])
      entry = {
        node: n,
        inbounds: data?.inbounds || [],
        hopSupported: data?.hop_supported !== false,
        hopMinAgentVersion: data?.hop_min_agent_version || '',
        outbounds: outbounds?.outbounds || [],
      }
    } catch (e) {
      entry = { node: n, error: e, inbounds: [], outbounds: [], hopSupported: false }
    }
    nodeCache.value = { ...nodeCache.value, [n.id]: entry }
    nodeInFlight.delete(n.id)
    return entry
  })()
  nodeInFlight.set(n.id, p)
  return p
}

/** 把单台 entries 合并进 rows（hop 能力 / 中转落地 / 勾选清理 / 失败汇总都只在这里做一次）。 */
const buildRows = (entries) => {
  const out = []
  const hopMap = { ...hopSupportedByNode.value }
  const failed = []
  for (const r of entries) {
    if (!r) continue
    hopMap[r.node.id] = r.hopSupported !== false
    if (r.hopMinAgentVersion) hopMinAgentVersion.value = r.hopMinAgentVersion
    if (r.error) { failed.push(r.node.name); continue }
    for (const ib of r.inbounds || []) {
      // 单台模式的「是否被中转」也从该节点的出站里认（relay_target_*）；
      // 全部模式则由后端一并算出（见 rowOfPageItem）。
      const relayed = (r.outbounds || []).some(
        (ob) => ob.relay_target_node_id === r.node.id && ob.relay_target_inbound_id === ib.id,
      )
      out.push({
        ...ib,
        __nodeId: r.node.id,
        __nodeName: r.node.name,
        __nodeOnline: r.node.status === 'online',
        __regionName: ib.region_name || '',
        __relayed: relayed,
      })
    }
  }
  hopSupportedByNode.value = hopMap
  rows.value = out
  // 勾选里已经不在当前行集合的入站（被别处删掉 / 翻页 / 切走服务器）要清出去。
  const alive = new Set(out.map((ib) => `${ib.__nodeId}:${ib.id}`))
  selectedKeys.value = selectedKeys.value.filter((k) => alive.has(k))
  if (failed.length) {
    loadError.value = `${failed.length} 台服务器的入站加载失败：${failed.join('、')}（其余已显示）`
  }
}

// 请求序号：快速切服务器 / 翻页时，先发起的慢请求可能后返回；它若照常写 rows，
// 就会把新数据覆盖成旧的。因此只有「最后一次 apply」的结果可以落地，过期的整批丢弃。
let applySeq = 0

/**
 * 「全部服务器」模式：拉一页后端扁平列表并渲染（失败降级成空页 + 错误提示）。
 *
 * 筛选随请求一起下推（q / protocol / status / region）。调用方在筛选变化时已经清空
 * rows（避免旧结果闪一下）；这里返回后若请求已过期就整批丢弃，绝不写回旧数据。
 */
const loadAllPage = async (seq, requestedPage, filters) => {
  let items
  try {
    const res = await adminApi.listAllXrayInbounds({
      page: requestedPage,
      per_page: PAGE_SIZE,
      ...filters,
    })
    if (seq !== applySeq) return
    items = Array.isArray(res) ? res : []
    const meta = res?.pagination || {}
    pagination.value = {
      current_page: meta.current_page ?? requestedPage,
      last_page: meta.last_page ?? 1,
      total: meta.total ?? items.length,
      per_page: meta.per_page ?? PAGE_SIZE,
    }
    // 后端把越界页码夹回有效页：地址栏跟着校正（如 ?page=999 → 最后一页）。
    if (pagination.value.current_page !== page.value) {
      pinnedPage = null // 校正路由本身是写操作，不算翻页请求
      router.replace({ query: { ...route.query, page: String(pagination.value.current_page) } })
    }
  } catch (e) {
    if (seq !== applySeq) return
    loadError.value = e.message || '加载失败'
    pagination.value = { current_page: requestedPage, last_page: 1, total: 0, per_page: PAGE_SIZE }
    rows.value = []
    pinnedPage = null // 失败不锁页：用户在地址栏改页码时照常重试
    return
  }
  const out = items.map(rowOfPageItem)
  // 后端已按筛选过滤，这里不再二次过滤 —— 同一份 WHERE 同时算 total 与当页行。
  rows.value = out
  // 翻页后上一页的勾选不在当前行集合里，清出去（与单台模式同一口径）。
  const alive = new Set(out.map((ib) => `${ib.__nodeId}:${ib.id}`))
  selectedKeys.value = selectedKeys.value.filter((k) => alive.has(k))
  pinnedPage = null
}

/** 翻页请求已锁定的页码（见 loadAllPage 的页码一致性）：同一页的 page watch 不再重复请求。 */
let pinnedPage = null

/**
 * 唯一的加载入口：单台懒加载聚合 / 全部走后端分页；ids 为空 = 不加载任何节点。
 *
 * keepRows = true 时保留旧行（翻页用：同一筛选换一页，不必先清空）；
 * 筛选变化时必须清空（否则旧页结果会闪一下）。
 */
const apply = async (ids, { keepRows = false } = {}) => {
  const seq = ++applySeq
  loading.value = true
  loadError.value = ''
  try {
    if (serverFilter.value === 'all') {
      mode.value = 'all'
      // 筛选变化后强制第 1 页（路由 replace 是异步的，不能等它回写再取）。
      const requestedPage = pendingPage ?? page.value
      pendingPage = null
      if (!keepRows) {
        rows.value = []
        pagination.value = { current_page: requestedPage, last_page: 1, total: 0, per_page: PAGE_SIZE }
        // 筛选变化：page watch 若因路由回写再触发，对这一页的加载是多余的。
        pinnedPage = requestedPage
      }
      await loadAllPage(seq, requestedPage, activeFilterParams())
      return
    }
    mode.value = 'node'
    pagination.value = { current_page: 1, last_page: 1, total: 0, per_page: PAGE_SIZE }
    const list = ids.map((id) => nodes.value.find((x) => x.id === id)).filter(Boolean)
    if (!list.length) {
      if (seq === applySeq) rows.value = []
      return
    }
    const entries = await Promise.all(list.map(fetchNode))
    // 等待期间用户又切了服务器：这批结果已经过期，丢弃
    if (seq !== applySeq) return
    buildRows(entries)
  } catch (e) {
    if (seq !== applySeq) return
    loadError.value = e.message || '加载失败'
    rows.value = []
  } finally {
    // 过期请求不能提前结束 loading（否则会闪一下空白）
    if (seq === applySeq) loading.value = false
  }
}

/** 当前要加载的目标：具体服务器 → 该台；all → 空集合（全部模式走后端分页）。 */
const targetIds = computed(() => (serverFilter.value === 'all' ? [] : [serverFilter.value]))

/**
 * 重拉服务器列表（xray 节点），返回新列表；失败时保持原列表并记下错误。
 * 节点列表里带 hop_supported / hop_min_agent_version：全部模式没有逐台入站响应可读，
 * 就用它们填 hop 能力表（单台模式随后由 fetchNode 的响应覆盖，判定口径相同）。
 */
const loadNodes = async () => {
  try {
    const res = await adminApi.listNodes({ all: 1 })
    const list = (Array.isArray(res) ? res : []).filter(isXrayNode)
    nodes.value = list
    const hopMap = { ...hopSupportedByNode.value }
    for (const n of list) {
      hopMap[n.id] = n.hop_supported !== false
      if (n.hop_min_agent_version) hopMinAgentVersion.value = n.hop_min_agent_version
    }
    hopSupportedByNode.value = hopMap
    return list
  } catch (e) {
    loadError.value = e.message || '加载失败'
    return nodes.value
  }
}

/**
 * 首屏：拉服务器列表（1 个请求）+ 只加载第一台，不全量。
 * 全量只在用户显式选「全部服务器」时才发生（且走后端分页）。
 */
const fetchInitial = async () => {
  // URL 里的筛选（刷新 / 分享链接）回填到控件，再带着它们发首个请求。
  skipAutoApply = true
  const q = route.query.q
  if (typeof q === 'string') search.value = q
  const protocol = route.query.protocol
  if (typeof protocol === 'string' && protocol) protocolFilter.value = protocol
  const status = route.query.status
  if (typeof status === 'string' && ['running', 'issue', 'disabled'].includes(status)) statusFilter.value = status
  const region = route.query.region
  if (typeof region === 'string' && region) regionFilter.value = region

  loading.value = true
  loadError.value = ''
  // 地区字典与节点列表并行拉：地区筛选的选项不依赖当前页。
  initializing = true // 屏蔽下面设置 serverFilter 引发的 watch
  const [list] = await Promise.all([loadNodes(), loadRegionChoices()])
  const firstId = list[0]?.id ?? null
  firstNodeId.value = firstId
  // 默认选中第一台（用户选择：列表里的第一台）；没有节点时退回 all
  serverFilter.value = firstId ?? 'all'
  initializing = false
  skipAutoApply = false
  await apply(targetIds.value)
}

/**
 * 编辑 / 删除后的重拉（issue #160 顺手修：以前只清入站缓存、不刷新节点列表，
 * 同页面内新增 / 删除节点后下拉框不更新）。
 * 顺序：先重拉节点列表并保持当前选中（选中的没了退回 'all'），再清缓存 / 重拉入站。
 */
const reload = async () => {
  const previous = serverFilter.value
  const list = await loadNodes()
  // 选中的服务器已被删：退回「全部服务器」，别停在一个已不存在的节点上。
  if (previous !== 'all' && !list.some((n) => n.id === previous)) serverFilter.value = 'all'
  // 让当前这批节点的缓存失效，再按当前筛选重拉（编辑/删除后拿最新数据）
  const next = { ...nodeCache.value }
  for (const id of targetIds.value) delete next[id]
  nodeCache.value = next
  await apply(targetIds.value)
}

onMounted(fetchInitial)

/* ── 筛选选项 ──────────────────────────────────────────────────── */

const serverOptions = computed(() => [
  { label: '全部服务器', value: 'all' },
  ...nodes.value.map((n) => ({ label: n.name, value: n.id })),
])

// 地区字典（全部模式的地区下拉从这里来；单台模式仍优先用当前已加载入站的地区名）。
// 地区数量很小，首屏拉一次即可；接口不可用就静默降级（地区筛选是可选能力）。
const regionChoices = ref([]) // [{ label, value }]，不含「全部地区」

const loadRegionChoices = async () => {
  try {
    const res = await adminApi.listRegions()
    const list = Array.isArray(res) ? res : res?.regions || res?.items || []
    regionChoices.value = list
      .filter((r) => r && r.name)
      .map((r) => ({ label: r.name, value: r.name }))
  } catch {
    regionChoices.value = []
  }
}

const regionOptions = computed(() => {
  const names = new Set()
  if (serverFilter.value === 'all') {
    // 全部模式：选项必须来自地区字典 —— rows 只是当页，拿它当选项会让其它页的地区消失。
    for (const o of regionChoices.value) names.add(o.value)
  } else {
    // 单台模式保持原行为：只列这台已加载入站里出现过的地区。
    for (const ib of rows.value) if (ib.__regionName) names.add(ib.__regionName)
  }
  // 当前选中值即使暂时不在候选里也补上，避免下拉显示成 placeholder。
  if (regionFilter.value !== 'all' && regionFilter.value) names.add(regionFilter.value)
  return [
    { label: '全部地区', value: 'all' },
    ...[...names].sort((a, b) => a.localeCompare(b, 'zh-CN')).map((n) => ({ label: n, value: n })),
  ]
})

// 协议下拉：九种协议是固定字典（与表单一致），全部模式不能只列当页出现过的协议
// （否则选「HY2」得先翻到含 HY2 的那一页）。单台模式保持原来的「只列实际出现过的」。
const ALL_PROTOCOLS = protocolOptions.map((o) => ({ label: protocolLabel(o.value), value: o.value }))

const protocolOptionsAll = computed(() => {
  if (serverFilter.value === 'all') {
    const list = ALL_PROTOCOLS.slice()
    if (protocolFilter.value !== 'all' && !list.some((o) => o.value === protocolFilter.value)) {
      list.push({ label: protocolLabel(protocolFilter.value), value: protocolFilter.value })
    }
    return [{ label: '全部协议', value: 'all' }, ...list]
  }
  const seen = new Set(rows.value.map((ib) => ib.protocol))
  return [
    { label: '全部协议', value: 'all' },
    ...protocolOptions
      .filter((o) => seen.has(o.value))
      .map((o) => ({ label: protocolLabel(o.value), value: o.value })),
  ]
})

const sortOptions = [
  { label: '默认排序', value: 'default' },
  { label: '名称升序', value: 'name_asc' },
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

// 状态条标题：全部模式只加载一页，标「本页」免得被读成所有入站的总数。
const countScopeLabel = computed(() => (mode.value === 'all' ? '本页' : '全部'))
const emptyHint = computed(() => {
  if (rows.value.length === 0) {
    return canCreate.value ? '还没有入站 —— 点右上角「新建入站」开始' : '还没有 xray 服务器，请先到「服务器」页添加'
  }
  return mode.value === 'all'
    ? `没有匹配的入站，换个关键词或筛选条件试试（共 ${pagination.value.total} 条匹配）`
    : '没有匹配的入站，换个关键词或筛选条件试试'
})

/* ── 过滤 + 排序 ───────────────────────────────────────────────── */

const filtered = computed(() => {
  const kw = search.value.trim().toLowerCase()
  const matched = rows.value.filter((ib) => {
    if (serverFilter.value !== 'all' && ib.__nodeId !== serverFilter.value) return false
    // 全部模式的地区/协议/状态已由后端筛过（见 activeFilters），这里再判一次是幂等的；
    // 单台模式则完全靠这里过滤。
    if (regionFilter.value !== 'all' && (ib.__regionName || '') !== regionFilter.value) return false
    if (protocolFilter.value !== 'all' && ib.protocol !== protocolFilter.value) return false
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
    statusFilter.value !== 'all',
)

const resetFilters = () => {
  // 屏蔽下面的筛选 watch：重置不属于「用户改了筛选」，不能先发一次旧筛选的请求。
  skipAutoApply = true
  const previousServer = serverFilter.value
  search.value = ''
  // issue #160 顺手修：以前直接把 firstNodeId 写回去，首台节点删掉后这个 id 已不在
  // nodes 里 → apply 找不到节点 → 整页空白。现在只在它仍在列表里时才选它，否则退回全部。
  serverFilter.value = nodes.value.some((n) => n.id === firstNodeId.value) ? firstNodeId.value : 'all'
  regionFilter.value = 'all'
  protocolFilter.value = 'all'
  statusFilter.value = 'all'
  clearTimeout(searchTimer)
  // 地址栏同步：去掉筛选参数与页码（回到第 1 页）。
  const query = { ...route.query }
  delete query.page
  for (const key of ['q', 'protocol', 'status', 'region']) delete query[key]
  router.replace({ query })
  skipAutoApply = false
  // 服务器没变 → 上面的 serverFilter watch 不会触发，这里收尾重拉一次（变了就由 watch 拉）。
  if (serverFilter.value === previousServer) apply(targetIds.value)
}

// 切服务器 = 换数据源（单台懒加载 / 全部走分页）；initializing 期间由 fetchInitial 自己调 apply。
watch(serverFilter, (val, old) => {
  if (initializing || val === old || !nodes.value.length) return
  if (val !== 'all' && route.query.page !== undefined) {
    // 切到单台时地址栏的 ?page 已无意义，清掉免得下次误带。
    const query = { ...route.query }
    delete query.page
    router.replace({ query })
  }
  apply(targetIds.value)
})

/**
 * 筛选变化（仅全部模式）：回到第 1 页并把筛选写进 URL，再带着筛选下推后端。
 * 先清空 rows —— 否则新请求回来前会闪一下旧筛选的结果。
 */
const pushFiltersAndReload = () => {
  if (skipAutoApply || initializing || serverFilter.value !== 'all') return
  const query = filtersInQuery(route.query)
  rows.value = []
  if (page.value !== 1) {
    // 连页码一起回第 1 页：page watch 会带着新筛选重拉。
    delete query.page
    router.push({ query })
    return
  }
  router.replace({ query })
  pendingPage = 1
  apply(targetIds.value)
}

// 搜索框防抖 300ms；下拉变化立即生效。
// flush: 'sync' 是刻意的：fetchInitial / resetFilters 会临时置 skipAutoApply，同步触发才能让
// 它们「整批赋值只算一次、由自己收尾重拉」，而不是赋值后异步再发一遍旧筛选的请求。
watch(
  search,
  () => {
    clearTimeout(searchTimer)
    searchTimer = setTimeout(pushFiltersAndReload, 300)
  },
  { flush: 'sync' },
)
watch(
  [regionFilter, protocolFilter, statusFilter],
  () => {
    clearTimeout(searchTimer)
    pushFiltersAndReload()
  },
  { flush: 'sync' },
)

// 全部模式下翻页：页码在 URL，切页由这里触发重拉（保留旧行，翻页时不闪空白）。
// pinnedPage 命中说明这一页刚被筛选/加载逻辑拉过（路由回写才让 page 变），不再重复请求。
watch(page, () => {
  if (initializing || serverFilter.value !== 'all') return
  if (pinnedPage === page.value) return
  apply(targetIds.value, { keepRows: true })
})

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

/**
 * 单条启停：只提交 { enabled }，走后端的窄更新路径。
 *
 * 不要改成「全量回填再提交」：这份列表行没有完整的协议负载，硬拼会被 update 的
 * 全量校验拦成 500「The protocol field is required.」（2026-12-11 现场，连点 4 次全 500）。
 * 后端现在认这条窄请求，其余列原样保留。
 */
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

/* ── 单条入站的分享入口（只拿「当前这条入站 + 它所在服务器」渲染连接参数） ── */
const shareTarget = ref(null)
const shareOpen = ref(false)

const nodeOf = (ib) => nodes.value.find((n) => n.id === ib.__nodeId) || null

const openShareFor = (ib) => {
  shareTarget.value = ib
  shareOpen.value = true
}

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
    <h1 class="ch-page-title">节点</h1>
    <div class="an-head-actions">
      <Input v-model="search" placeholder="搜索名称 / 备注 / 端口..." class="an-search" />
      <Select v-model="serverFilter" :options="serverOptions" size="sm" wrapper-class="an-filter" aria-label="按服务器筛选" />
      <Select v-model="regionFilter" :options="regionOptions" size="sm" wrapper-class="an-filter" aria-label="按地区筛选" />
      <Select v-model="protocolFilter" :options="protocolOptionsAll" size="sm" wrapper-class="an-filter" aria-label="按协议筛选" />
      <Select v-model="statusFilter" :options="statusOptions" size="sm" wrapper-class="an-filter" aria-label="按运行状态筛选" />
      <Select v-model="sortMode" :options="sortOptions" size="sm" wrapper-class="an-filter" aria-label="排序方式" />
      <Button v-if="hasFilters" variant="ghost" size="sm" @click="resetFilters">清除筛选</Button>
      <Button variant="primary" size="sm" title="新建入站" :disabled="!canCreate" @click="openCreate">
        <Icon name="plus" :size="16" /> 新建入站
      </Button>
      <div class="an-viewswitch" role="group" aria-label="视图模式">
        <button
          type="button"
          class="an-vbtn"
          :class="{ active: viewMode === 'cards' }"
          title="卡片视图"
          aria-label="卡片视图"
          @click="viewMode = 'cards'"
        >
          <Icon name="layers" :size="16" /><span class="an-vbtn-text">卡片</span>
        </button>
        <button
          type="button"
          class="an-vbtn"
          :class="{ active: viewMode === 'table' }"
          title="表格视图"
          aria-label="表格视图"
          @click="viewMode = 'table'"
        >
          <Icon name="menu" :size="16" /><span class="an-vbtn-text">表格</span>
        </button>
      </div>
    </div>
  </div>

  <p v-if="loadError" class="ib-warn">{{ loadError }}</p>

  <!-- 状态计数（服务器页没有这一块，节点页保留，样式用同一套 token） -->
  <!-- 「全部服务器」模式只加载一页：标题标明「本页 N 条」，总数另见下方分页条。 -->
  <div class="ib-statusbar">
    <span class="an-summary-chip">{{ countScopeLabel }} <strong>{{ statusCounts.all }}</strong></span>
    <span class="an-summary-chip">运行中 <strong>{{ statusCounts.running }}</strong></span>
    <span class="an-summary-chip" :class="{ 'an-summary-chip--zero': !statusCounts.issue }">
      异常 <strong>{{ statusCounts.issue }}</strong>
    </span>
    <span class="an-summary-chip" :class="{ 'an-summary-chip--zero': !statusCounts.disabled }">
      已停用 <strong>{{ statusCounts.disabled }}</strong>
    </span>
  </div>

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
  <div v-if="loading" class="ch-empty">
    <Skeleton :rows="4" :height="viewMode === 'cards' ? '120px' : '40px'" />
  </div>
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
    @share="openShareFor"
  />

  <div v-if="!loading && filtered.length === 0" class="ch-empty">
    {{ emptyHint }}
  </div>

  <!-- 「全部服务器」模式后端分页（每页 50 条，页码走 ?page=）；单台模式不分页。 -->
  <Pagination
    v-if="mode === 'all' && pagination.total > 0"
    :page="pagination.current_page"
    :last-page="pagination.last_page"
    :total="pagination.total"
    :loading="loading"
    :has-next="hasNextPage"
    @prev="prevPage"
    @next="nextPage"
  />

  <!-- 表单与两个弹窗：与 XrayInbounds.vue 同一套组件，client_targets 分桶/联动/校验都在里面 -->
  <InboundFormModal />
  <InboundScanModal />
  <InboundHopModal />
  <InboundShareModal
    v-model="shareOpen"
    :inbound="shareTarget"
    :node="shareTarget ? nodeOf(shareTarget) : null"
  />
</div>
</template>

<style scoped src="@/assets/styles/pages/admin/Inbounds.css"></style>
