<script setup>
/**
 * Admin 服务器（节点）管理：服务器列表 + 详情弹窗（10 个操作）+ 创建/编辑 Modal。
 * 列表分页：每页 50 条，页码走 ?page=（刷新/切页回来不丢页）。
 * 搜索 / 状态筛选 / 排序在**当前全部服务器**上做（筛选生效时走 all=1 取全量，避免只筛当前页）。
 * 列表有两种视图：默认卡片，可切回原表格；选择记 localStorage。
 */
import { ref, computed, watch, onMounted, onActivated, onUnmounted } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import Card from '@/components/ui/Card.vue'
import Button from '@/components/ui/Button.vue'
import Badge from '@/components/ui/Badge.vue'
import Input from '@/components/ui/Input.vue'
import Select from '@/components/ui/Select.vue'
import Modal from '@/components/ui/Modal.vue'
import Icon from '@/components/ui/Icon.vue'
import CopyButton from '@/components/ui/CopyButton.vue'
import Skeleton from '@/components/ui/Skeleton.vue'
import Pagination from '@/components/ui/Pagination.vue'
import ServerDetailModal from '@/components/admin/ServerDetailModal.vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'
import { usePagedList } from '@/composables/usePagedList'
import { formatBytes, relativeTime } from '@/utils/format'

const toast = useToast()
const route = useRoute()
const router = useRouter()
const nodes = ref([])
const testingId = ref(null)

// ── 视图切换（卡片 / 表格）──────────────────────────────────────
// 默认卡片；表格视图是原有实现，原样保留给习惯表格式浏览的管理员。
// localStorage 读写都包 try：隐私模式下会直接抛错，读不到就退回默认值。
const VIEW_KEY = 'admin_servers_view'
const VIEW_MODES = ['cards', 'table']
const readViewMode = () => {
  try {
    const v = localStorage.getItem(VIEW_KEY)
    return VIEW_MODES.includes(v) ? v : 'cards'
  } catch (e) {
    return 'cards'
  }
}
const viewMode = ref(readViewMode())
watch(viewMode, (v) => {
  try {
    localStorage.setItem(VIEW_KEY, v)
  } catch (e) {
    /* 存不了只丢「记住上次选择」，不影响页面 */
  }
})

const { page, loading, loadError, pagination, hasPrev, hasNext, prev, next, fetchPage } = usePagedList()

// ── 搜索 / 状态筛选 / 排序 ─────────────────────────────────────
// 搜索词也写进 ?q=（刷新回来不丢）；后端节点列表不支持 search，筛选时改取全量 all=1
// 在前端过滤 —— 只在当前页过滤会把「第 2 页的命中」藏起来。
const searchQuery = ref(String(route.query.q ?? ''))
const statusFilter = ref('all')
// 地区筛选：'' = 全部；'none' = 未归属；其余是 region_id（字符串，避免 number/string 比较坑）
const regionFilter = ref('')
// 客户端类型：xray 裸内核 / 3x-ui 面板
const clientFilter = ref('all')
const sortKey = ref('default')
const allNodes = ref([])

const statusFilterOptions = [
  { label: '全部状态', value: 'all' },
  { label: '在线', value: 'online' },
  { label: '离线', value: 'offline' },
]
const clientFilterOptions = [
  { label: '全部客户端', value: 'all' },
  { label: 'xray 裸内核', value: 'xray' },
  { label: '3x-ui 面板', value: '3x-ui' },
]
const sortOptions = [
  { label: '默认顺序', value: 'default' },
  { label: '按名称', value: 'name' },
  { label: '按在线状态', value: 'online' },
  { label: '按流量', value: 'traffic' },
]

const isFiltering = computed(
  () =>
    Boolean(searchQuery.value.trim()) ||
    statusFilter.value !== 'all' ||
    regionFilter.value !== '' ||
    clientFilter.value !== 'all',
)

/** 名称 / 主机（含 IPv6）/ 备注是否命中搜索词（不区分大小写）。 */
const matchesSearch = (n, q) => {
  const needle = q.toLowerCase()
  return [n.name, n.host, n.host_v6, n.remark, n.note].some((v) =>
    String(v ?? '').toLowerCase().includes(needle),
  )
}

/** 地区匹配：'none' 既认 region_id = null，也认后端还没给的字段缺失。 */
const matchesRegion = (n) => {
  const want = regionFilter.value
  if (want === '') return true
  const id = n?.region_id
  if (want === 'none') return id == null || id === ''
  return String(id) === want
}

/** 客户端类型匹配：缺 driver_type 的按后端默认口径算 3x-ui。 */
const matchesClient = (n) => {
  const want = clientFilter.value
  if (want === 'all') return true
  const type = n?.driver_type || '3x-ui'
  return want === 'xray' ? type === 'xray' : type !== 'xray'
}

/** 当前要渲染的行：筛选（仅在过滤模式）+ 排序。默认顺序沿用后端（id 倒序）。 */
const displayNodes = computed(() => {
  let list = isFiltering.value ? allNodes.value : nodes.value
  if (isFiltering.value) {
    const q = searchQuery.value.trim()
    list = list.filter((n) => {
      if (statusFilter.value !== 'all' && n.status !== statusFilter.value) return false
      if (!matchesRegion(n) || !matchesClient(n)) return false
      return !q || matchesSearch(n, q)
    })
  }
  if (sortKey.value === 'name') {
    return [...list].sort((a, b) => String(a.name).localeCompare(String(b.name), 'zh-Hans-CN'))
  }
  if (sortKey.value === 'online') {
    // 在线优先；同状态保持原顺序（Array.prototype.sort 稳定）
    return [...list].sort((a, b) => (b.status === 'online' ? 1 : 0) - (a.status === 'online' ? 1 : 0))
  }
  if (sortKey.value === 'traffic') {
    // 本月流量降序；没有汇总数据的行排最后（不拿 0 冒充「没流量」）
    return [...list].sort((a, b) => {
      const va = monthOf(a)
      const vb = monthOf(b)
      if (va == null && vb == null) return 0
      if (va == null) return 1
      if (vb == null) return -1
      return vb - va
    })
  }
  return list
})

// ── 本月流量（GET /admin-api/monitor/summary?window=month）──────
// 只读汇总，取不到就是空表：列表「流量」列显示「—」，不编 0。
const monthByNode = ref({})

const loadMonthTraffic = async () => {
  try {
    const res = await adminApi.monitorSummary('month')
    const map = {}
    for (const row of res?.nodes || []) map[row.id] = row
    monthByNode.value = map
  } catch (e) {
    monthByNode.value = {}
  }
}

const monthOf = (n) => {
  const m = monthByNode.value[n?.id]
  if (!m) return null
  const up = Number(m.up)
  const down = Number(m.down)
  const total = Number(m.total ?? (Number.isFinite(up) ? up : 0) + (Number.isFinite(down) ? down : 0))
  return Number.isFinite(total) && total >= 0 ? total : null
}
const trafficText = (n) => {
  const v = monthOf(n)
  return v == null ? '—' : formatBytes(v)
}

// ── 服务器详情弹窗 ─────────────────────────────────────────────
const detailOpen = ref(false)
const detailNode = ref(null) // 列表行（先渲染，详情回来后用 detail 覆盖展示）
const detailData = ref(null) // GET /nodes/:node（full）
const detailLoading = ref(false)

const openDetail = async (n) => {
  detailNode.value = n
  detailData.value = null
  detailOpen.value = true
  await loadDetail(n)
}

/** 详情弹窗「监控」tab 的刷新：详情快照 + 本月汇总一起重拉（两个数据源互不影响）。 */
const refreshDetail = async () => {
  await Promise.all([loadDetail(detailNode.value), loadMonthTraffic()])
}

const loadDetail = async (n) => {
  if (!n?.id) return
  detailLoading.value = true
  try {
    const d = await adminApi.getNode(n.id)
    if (detailNode.value?.id === n.id) detailData.value = d
  } catch (e) {
    // 详情拉取失败：弹窗仍展示列表行，按钮该禁用的仍禁用，不假装拿到数据
    detailData.value = null
  } finally {
    detailLoading.value = false
  }
}

/**
 * 详情弹窗的本月汇总：monitor/summary 的整行（含 cpu_avg / cpu_max / peak_rate 等）。
 * 没取到就是 null —— 弹窗里那一块不渲染，不编 0。
 */
const detailMonth = computed(() => {
  const id = detailNode.value?.id
  if (id == null) return null
  return monthByNode.value[id] || null
})

/** 详情弹窗里的操作分发：真正落库的动作都在页面这一层做。 */
const onDetailAction = async (key) => {
  const n = detailData.value || detailNode.value
  if (!n) return
  if (key === 'edit') {
    detailOpen.value = false
    await openEdit(n)
    return
  }
  if (key === 'tune') {
    openTune(n)
    return
  }
  if (key === 'test') {
    await test(n)
    await loadDetail(n)
    return
  }
  if (key === 'upgrade') {
    await upgradeAgentFor(n)
    return
  }
  if (key === 'delete') {
    detailOpen.value = false
    await remove(n)
    return
  }
}

const modalOpen = ref(false)
const editing = ref(null)
const saved = ref(false)
const panelUrl = ref('')
// 3x-ui 可绑定的协议：面板侧按协议分组下发入站（后端 probe-inbounds 返回的动态键）。
// 顺序即界面顺序；不在表里的协议（如 vmess/shadowsocks）照样能显示 —— 见 bindableProtocols。
const BIND_PROTOCOLS = ['vless', 'trojan', 'hysteria']
const BIND_LABELS = { vless: 'VLESS', trojan: 'Trojan', hysteria: 'Hysteria2' }
// 从 3x-ui 拉取的入站列表（按协议分组，{id,label}）
const inboundOptions = ref({ vless: [], trojan: [], hysteria: [] })
const emptyInbounds = () => ({ vless: [], trojan: [], hysteria: [] })
// 详情里的 inbounds 是 {协议: [id...]}（后端 present 的统一形状）：按三个绑定协议取，
// 缺键给空数组，老数据（单值）也兼容。
const bindableInbounds = (src) => {
  const out = emptyInbounds()
  Object.keys(out).forEach((proto) => {
    const v = src?.[proto]
    out[proto] = Array.isArray(v) ? v : v != null ? [v] : []
  })
  return out
}
const probing = ref(false)
// xray 节点详情（编辑态：安装命令 / 密钥前缀 / 注册状态）
const xrayInfo = ref(null)
const form = ref({
  name: '', driver_type: '3x-ui', host: '', host_v6: '', port: 443, scheme: 'https', web_base_path: '',
  username: 'admin', password: '', api_key: '',
  enabled: true, verify_ssl: false, inbounds: emptyInbounds(),
  // 地区 / 容量走各自的端点（PUT /nodes/:id/region|capacity），不混进 updateNode 的 payload
  region_id: '', capacity: '',
})

// ── 地区（节点归属）────────────────────────────────────────────
// 地区字典来自 GET /admin-api/regions（含 id/name）。后端未合入时这里保持空数组：
// 列表「地区」列退回「—」，编辑弹窗的下拉只剩「不设置」，不抛错、不阻塞页面。
const regions = ref([])
// 打开弹窗时的原值，用于判断「这次到底改没改」——没改就不发 PUT，
// 免得后端还没这两个端点时，随便存个节点都多打一次 404。
const regionBaseline = ref(null)
const capacityBaseline = ref(null)

const loadRegions = async () => {
  try {
    const res = await adminApi.listRegions()
    // 后端列表口径是 data:{regions:[...]}（见 region_api_test.go 的解码形状）；
    // 裸数组 / {items} 也一并认，免得后端换壳这里静默变空。
    regions.value = Array.isArray(res) ? res : res?.regions || res?.items || []
  } catch (e) {
    // 后端还没这个接口：静默降级，不影响节点列表本身的可用性
    regions.value = []
  }
}

const regionOptions = computed(() => [
  { label: '不设置（该节点不参与地区过滤）', value: '' },
  ...regions.value.map((r) => ({ label: r.name || `#${r.id}`, value: r.id })),
])

// 列表筛选用的地区下拉：全部 / 各字典项 / 未归属（region_id = null 或字段缺失）
const regionFilterOptions = computed(() => [
  { label: '全部地区', value: '' },
  ...regions.value.map((r) => ({ label: r.name || `#${r.id}`, value: String(r.id) })),
  { label: '未归属（全量）', value: 'none' },
])

const regionNameById = (id) => {
  if (id == null || id === '') return null
  const hit = regions.value.find((r) => r.id === id || String(r.id) === String(id))
  return hit ? hit.name || `#${hit.id}` : null
}

// 地区列：字段整体缺失（后端还没补 region_id）= 「—」；明确为 null = 「未归属（全量）」；
// 有值 = 地区名（字典里查不到就显示 #id，不假装没归属）。
const regionText = (n) => {
  if (!n || !('region_id' in n)) return '—'
  if (n.region_id == null || n.region_id === '') return '未归属（全量）'
  return n.region_name || regionNameById(n.region_id) || `#${n.region_id}`
}

// 绑定用户 / 容量：bound_users 缺失（后端还没这个字段）= 「—」；
// 容量 null = 不限，这里必须兜底成文字，直接渲染会显示字面量 null。
const bindingText = (n) => {
  if (!n || n.bound_users === undefined) return '—'
  const used = n.bound_users ?? 0
  return `${used} / ${n.capacity == null ? '不限' : n.capacity}`
}

// 配置来源：3x-ui 面板节点是手工在面板上配的入站；xray 裸内核走面板模板/自定义入站。
const sourceText = (n) => {
  const t = n?.driver_type
  if (t == null) return '—'
  if (t === '3x-ui' || t === '3xui') return '3x-ui（手动配置）'
  if (t === 'xray') return '模板 / 自定义'
  return String(t)
}

// 容量输入框留空 = 不限（null）；填了非数字也按不限处理，不让 NaN 发到后端
const normCapacity = (v) => {
  const s = String(v ?? '').trim()
  if (!s) return null
  const n = Number(s)
  return Number.isFinite(n) && n > 0 ? Math.floor(n) : null
}

/** 地区/容量各自 PUT；只提交真正改过的项（两项都没动 = 一个请求都不发）。 */
const saveRegionCapacity = async (nodeId) => {
  if (!nodeId) return
  const region = form.value.region_id === '' || form.value.region_id == null ? null : form.value.region_id
  if (region !== regionBaseline.value) await adminApi.setNodeRegion(nodeId, region)
  const capacity = normCapacity(form.value.capacity)
  if (capacity !== capacityBaseline.value) await adminApi.setNodeCapacity(nodeId, capacity)
}

// ── 容量建议（GET /nodes/:id/capacity-recommend）─────────────────
// 按最近 7 天内存样本反推的「建议容量上限」，只给参考：不填任何默认值。
// 后端还没这个端点 / 节点没有样本 → 这一行整块不渲染，也不弹错误（保存照常）。
const recSuggest = ref(null)
const recConfidence = ref('')

const loadRecommend = async (nodeId) => {
  recSuggest.value = null
  recConfidence.value = ''
  if (!nodeId) return
  try {
    const r = await adminApi.capacityRecommend(nodeId)
    // 字段口径两种都认：Go 直出（Suggest）或带 json tag（suggest）
    const s = Number(r?.Suggest ?? r?.suggest)
    if (Number.isFinite(s) && s > 0) {
      recSuggest.value = Math.floor(s)
      recConfidence.value = String(r?.Confidence ?? r?.confidence ?? '').toLowerCase()
    }
  } catch (e) {
    // 接口没有 / 请求失败：保持 null（不显示建议行），不打扰管理员
    recSuggest.value = null
  }
}

const confLabel = (c) => ({ high: '高', medium: '中', low: '低' }[c] || '未知')
/** 342000 → 34.2 万；不足 1 万按原数（容量框里也是这种量级才好看） */
const wanText = (v) => {
  const n = Number(v)
  if (!Number.isFinite(n) || n <= 0) return '—'
  if (n < 10000) return String(n)
  const w = n / 10000
  return `${Number.isInteger(w) ? w : w.toFixed(1)} 万`
}
/** 采用建议 = 把数字填进容量框（跟手工改一样，点保存才落库，可反悔） */
const adoptRecommend = () => {
  if (recSuggest.value) form.value.capacity = String(recSuggest.value)
}

const driverTypeOptions = [
  { label: '3x-ui 面板', value: '3x-ui' },
  { label: 'xray 裸内核', value: 'xray' },
]
const isXrayForm = computed(() => form.value.driver_type === 'xray')

const schemeOptions = [
  { label: 'https', value: 'https' },
  { label: 'http', value: 'http' },
]

// 用当前表单凭据连 3x-ui 拉取入站列表，填到下拉框
const fetchInbounds = async () => {
  if (!form.value.host) {
    toast.error('请先填面板地址/主机')
    return
  }
  probing.value = true
  try {
    const data = await adminApi.probeInbounds({
      scheme: form.value.scheme,
      host: form.value.host,
      port: form.value.port,
      web_base_path: form.value.web_base_path,
      api_key: form.value.api_key || undefined,
      username: form.value.username || undefined,
      password: form.value.password || undefined,
      verify_ssl: form.value.verify_ssl,
    })
    // 后端按实际出现的协议分组返回（键是动态的），这里照单全收，再补齐三个固定键
    const next = emptyInbounds()
    Object.keys(data || {}).forEach((proto) => {
      next[proto] = Array.isArray(data[proto]) ? data[proto] : []
    })
    inboundOptions.value = next
    const summary = Object.keys(next)
      .filter((proto) => next[proto].length)
      .map((proto) => `${next[proto].length} 个 ${BIND_LABELS[proto] || proto}`)
    toast.success(summary.length ? `已拉取 ${summary.join('、')} 入站` : '该面板没有可绑定的入站')
  } catch (e) {
    toast.error(e.message || '拉取失败')
  } finally {
    probing.value = false
  }
}

// 切换入站多选
const toggleInbound = (proto, id) => {
  if (!Array.isArray(form.value.inbounds[proto])) form.value.inbounds[proto] = []
  const arr = form.value.inbounds[proto]
  const idx = arr.indexOf(id)
  if (idx >= 0) {
    arr.splice(idx, 1)
  } else {
    arr.push(id)
  }
  // 自动用第一个选中的入站备注作节点名称
  if (arr.length > 0) {
    const opt = inboundOptions.value[proto]?.find((o) => o.id === arr[0])
    if (opt && opt.remark) form.value.name = opt.remark
  }
}

// 解析面板地址（如 https://panel.example.com:40924/admin-path/）
// 自动拆出 scheme/host/port/web_base_path，拆不出的留空让用户手填。
const parsePanelUrl = () => {
  const raw = panelUrl.value.trim()
  if (!raw) return
  let url = raw
  if (!/^https?:\/\//i.test(url)) url = 'https://' + url
  try {
    const u = new URL(url)
    form.value.scheme = (u.protocol || 'https:').replace(':', '')
    if (u.hostname) form.value.host = u.hostname
    if (u.port) form.value.port = parseInt(u.port, 10)
    const path = u.pathname.replace(/\/+$/, '')
    form.value.web_base_path = path
  } catch (e) {
    toast.error('面板地址无法识别，请手动填写')
  }
}

const load = async () => {
  // 过滤态要扫「全部服务器」：分页只给了当前页，第 2 页的命中会搜不到。
  if (isFiltering.value) {
    loading.value = true
    loadError.value = ''
    try {
      const list = await adminApi.listNodes({ all: 1 })
      allNodes.value = Array.isArray(list) ? list : []
    } catch (e) {
      allNodes.value = []
      loadError.value = e?.message || '请求失败，请检查网络后重试'
    } finally {
      loading.value = false
    }
    return
  }
  const res = await fetchPage((params, config) => adminApi.listNodes(params, config))
  if (res) nodes.value = res
}

// 搜索词 / 任一筛选变化：过滤态下重拉全量，页码拨回第 1 页（过滤结果不翻页）
let searchTimer = null
watch([searchQuery, statusFilter, regionFilter, clientFilter], () => {
  clearTimeout(searchTimer)
  searchTimer = setTimeout(() => {
    const q = searchQuery.value.trim()
    if (page.value !== 1) {
      // 回第 1 页由 watch(page, load) 触发加载；带上 ?q= 方便分享/刷新
      const query = { ...route.query, page: undefined }
      if (q) query.q = q
      else delete query.q
      router.push({ query })
    } else {
      const query = { ...route.query }
      if (q) query.q = q
      else delete query.q
      router.replace({ query })
      load()
    }
  }, 300)
})

// URL 里的 ?q= 回填搜索框（刷新 / 分享链接回来时词还在）
watch(() => route.query.q, (v) => {
  const q = v || ''
  if (q !== searchQuery.value) searchQuery.value = q
})

// 有没有任何启用中的入站：xray 节点看 xray_inbounds、3x-ui 节点看 node_inbounds，
// 后端 present 已统一成 {协议: [id...]} 形状，这里只数长度（仪表盘统计也复用它）
const hasInbounds = (row) => Object.values(row?.inbounds || {}).some((arr) => Array.isArray(arr) && arr.length > 0)

watch(page, load)

const openCreate = () => {
  editing.value = null
  panelUrl.value = ''
  xrayInfo.value = null
  inboundOptions.value = emptyInbounds()
  form.value = {
    name: '', driver_type: '3x-ui', host: '', host_v6: '', port: 443, scheme: 'https', web_base_path: '',
    username: 'admin', password: '', api_key: '',
    enabled: true, verify_ssl: false, inbounds: emptyInbounds(),
    region_id: '', capacity: '',
  }
  regionBaseline.value = null
  capacityBaseline.value = null
  recSuggest.value = null
  recConfidence.value = ''
  modalOpen.value = true
}

const openEdit = async (n) => {
  editing.value = n
  panelUrl.value = `${n.scheme}://${n.host}:${n.port}${n.web_base_path || ''}`
  // 拉取节点详情，回填解密后的 api_key（密码不回填，留空即不改）
  let detail = n
  try {
    detail = await adminApi.getNode(n.id)
  } catch (e) {
    // 拉取失败则用列表数据
  }
  form.value = {
    name: detail.name, driver_type: detail.driver_type || '3x-ui',
    host: detail.host, host_v6: detail.host_v6 || '', port: detail.port, scheme: detail.scheme,
    web_base_path: detail.web_base_path,
    username: detail.username, password: '', api_key: detail.api_key || '',
    enabled: detail.enabled, verify_ssl: !!detail.verify_ssl,
    inbounds: bindableInbounds(detail.inbounds),
    // 地区/容量：字段缺失（后端还没补）与明确为空都按「未设置」处理
    region_id: detail.region_id ?? '',
    capacity: detail.capacity ?? '',
  }
  regionBaseline.value = detail.region_id ?? null
  capacityBaseline.value = detail.capacity ?? null
  // 建议容量（接口缺失时静默为空，弹窗里不显示这一行）
  await loadRecommend(detail.id ?? n.id)
  // 用当前 id 作占位项，点「拉取入站」后替换为真实备注
  const seed = (ids) => (Array.isArray(ids) ? ids : ids != null ? [ids] : []).map(id => ({ id, label: `当前入站 id:${id}（点拉取刷新名称）` }))
  const options = emptyInbounds()
  Object.keys(options).forEach((proto) => { options[proto] = seed(detail.inbounds?.[proto]) })
  inboundOptions.value = options
  xrayInfo.value = detail.driver_type === 'xray'
    ? {
        install_command: detail.install_command || '',
        node_secret_prefix: detail.node_secret_prefix || null,
        // 详情接口给全文（列表只给前 4 位）。密钥是 40 位定长串，挤在元信息行里看不全，
        // 所以单独占一行并配复制按钮。
        node_secret: detail.node_secret || null,
        reality_registered: !!detail.reality_registered,
        has_inbounds: hasInbounds(detail),
        xray_version: detail.xray_version || null,
        lag_seconds: detail.lag_seconds ?? 0,
        agent: detail.agent || null,
        ws_connected: !!detail.ws_connected,
        agent_version: detail.agent_version || null,
        agent_latest: detail.agent_latest || null,
        agent_upgrade_pending: !!detail.agent_upgrade_pending,
        // issue #94 R5：BBR 运行态（agent 心跳上报，未上报 = null）
        bbr: detail.bbr || null,
      }
    : null
  modalOpen.value = true
}

const save = async () => {
  const xray = isXrayForm.value
  if (!form.value.name || (!xray && !form.value.host)) {
    toast.error(xray ? '名称必填' : '名称和主机必填')
    return
  }
  try {
    // xray 节点只提交适用字段（面板连接/入站概念不适用）
    const payload = xray
      ? {
          name: form.value.name, driver_type: 'xray', host: form.value.host || '',
          // issue #88：IPv6 入口地址（可选）。空串提交 = 清空（后端存 driver_config.host_v6）。
          host_v6: (form.value.host_v6 || '').trim(),
          enabled: form.value.enabled,
        }
      : { ...form.value }
    // 新建：地区/容量必须跟节点本体一起提交，后端 INSERT 一次落库；
    // 不能再走「先建裸机 → 再 PUT region」——那样新节点会把裸机全量可见的老用户快照成存量。
    // 编辑：仍走各自的 PUT 端点（见 saveRegionCapacity），不把这两个字段塞进 updateNode。
    if (!editing.value) {
      payload.region_id = form.value.region_id === '' || form.value.region_id == null
        ? null
        : Number(form.value.region_id)
      payload.capacity = normCapacity(form.value.capacity)
    } else {
      delete payload.region_id
      delete payload.capacity
    }
    // 编辑时空密码/api_key 不提交（保留原值）
    if (editing.value && !xray) {
      if (!payload.password) delete payload.password
      if (!payload.api_key) delete payload.api_key
    }
    // 后端会说明「是否需要后台同步/初始化」以及去哪儿看进度，优先用它的文案
    const res = editing.value
      ? await adminApi.updateNode(editing.value.id, payload)
      : await adminApi.createNode(payload)
    toast.success(res?.message || (editing.value ? '已更新' : '已创建'))
    // 地区/容量：新建已随创建请求落库；编辑仍按原逻辑单独提交（只提交真正改过的项）
    const nodeId = editing.value?.id ?? res?.id
    if (nodeId && editing.value) {
      try {
        await saveRegionCapacity(nodeId)
      } catch (e) {
        toast.error(e.message || '地区 / 容量保存失败')
      }
    }
    // 成功反馈：按钮短暂变对勾（Submit Morph 成功段），再关弹窗
    saved.value = true
    await load()
    if (!editing.value && xray && res?.id) {
      // 新建 xray 节点：直接进编辑态展示安装命令（一步复制）；按钮仍闪一下对勾
      setTimeout(() => { saved.value = false }, 900)
      await openEdit(res)
    } else {
      setTimeout(() => {
        saved.value = false
        modalOpen.value = false
      }, 900)
    }
  } catch (e) {
    toast.error(e.message || '保存失败')
  }
}

// 复制文本（非 https 场景走 execCommand 兜底）
const copyText = async (text) => {
  if (!text) return
  try {
    await navigator.clipboard.writeText(text)
    toast.success('已复制')
  } catch (e) {
    const ta = document.createElement('textarea')
    ta.value = text
    document.body.appendChild(ta)
    ta.select()
    document.execCommand('copy')
    document.body.removeChild(ta)
    toast.success('已复制')
  }
}

const test = async (n) => {
  testingId.value = n.id
  try {
    const r = await adminApi.testNode(n.id)
    toast.success(n.driver_type === 'xray'
      ? `服务器在线（心跳正常${r.latency_ms ? ` · ${r.latency_ms}ms` : ''}）`
      : `连接正常 · ${r.latency_ms}ms`)
    await load()
  } catch (e) {
    toast.error(e.message || '连接失败')
    await load()
  } finally {
    testingId.value = null
  }
}

// ── 服务器详情弹窗发起的 agent 升级（列表行上的编辑弹窗是另一套，见 upgradeAgent）──
const upgradeAgentFor = async (n) => {
  upgradingAgent.value = true
  try {
    const res = await adminApi.upgradeNodeAgent(n.id)
    toast.success(res?.message || '已下发升级指令')
    await loadDetail(n) // agent_upgrade_pending 变 true，按钮随之禁用
    await load()
  } catch (e) {
    toast.error(e.message || '下发失败')
  } finally {
    upgradingAgent.value = false
  }
}

// ── 调优弹窗（POST /nodes/:node/sysctl，profile = bbr / conntrack）──
// 面板不自己改内核参数：只把白名单 profile 入队成一条指令，同步等回执。
// 回执里的 applied 是 agent 读 /proc/sys 得到的**实际生效值**，原样透给管理员。
const tuneOpen = ref(false)
const tuneNode = ref(null)
const tuneProfile = ref('bbr')
const tuneSaving = ref(false)

const tuneProfileOptions = [
  { label: '开启 BBR（TCP 拥塞控制 + fq 队列）', value: 'bbr' },
  { label: '提高 conntrack 连接上限', value: 'conntrack' },
]

const openTune = (n) => {
  tuneNode.value = n
  tuneProfile.value = 'bbr'
  tuneOpen.value = true
}

const applyTune = async () => {
  const n = tuneNode.value
  if (!n) return
  tuneSaving.value = true
  try {
    const res = await adminApi.sysctlApply(n.id, { profile: tuneProfile.value })
    if (res?.pending) {
      toast.error(res.message || '节点未及时回执（可能离线），稍后重试')
      return
    }
    if (res?.error) {
      toast.error(res.error)
      return
    }
    const applied = res?.result?.applied || {}
    const pairs = Object.keys(applied).map((k) => `${k}=${applied[k]}`)
    toast.success(pairs.length ? `已应用（实际生效：${pairs.join('，')}）` : '已下发调优指令')
    tuneOpen.value = false
    await loadDetail(n)
  } catch (e) {
    toast.error(e.message || '调优下发失败')
  } finally {
    tuneSaving.value = false
  }
}

// ── 价格与到期：后端还没这两个字段，先不做入口（等接口再接） ──
// 后端 nodes 表还没有到期时间 / 价格字段（见 schema.sql），这里只读展示现状并写明待接入；
// 不给编辑入口、不发任何请求，避免「能点但存不进库」的假功能。


// agent 自升级：只入队指令，节点取走后自己下载→校验→替换→重启（不断流，见 agent/upgrade.go）
const upgradingAgent = ref(false)
const agentOutdated = computed(() => {
  const info = xrayInfo.value
  if (!info || !info.agent_latest) return false
  return info.agent_version !== info.agent_latest
})

// ── 列表行的 agent 版本角标（与详情弹窗的 agentOutdated 是两套口径，别混）──
// 行级判断：have 与 want 都拿得到才比较 —— 缺任何一个都显示「未上报」，不能误报「落后」。
const rowAgentOutdated = (n) => Boolean(n?.agent_version && n?.agent_latest && n.agent_version !== n.agent_latest)
const rowAgentTitle = (n) => {
  if (!n?.agent_latest) return '面板还没拿到最新版本号（manifest 未加载）'
  return `节点上报 ${n.agent_version || '未上报'} / 面板最新 ${n.agent_latest}`
}

const upgradeAgent = async () => {
  if (!editing.value) return
  upgradingAgent.value = true
  try {
    const res = await adminApi.upgradeNodeAgent(editing.value.id)
    toast.success(res?.message || '已下发升级指令')
    await openEdit(editing.value) // 重新拉详情：agent_upgrade_pending 变 true
  } catch (e) {
    toast.error(e.message || '下发失败')
  } finally {
    upgradingAgent.value = false
  }
}

// ── 系统调优：BBR 运行态 + 一键开启（issue #94 R4/R5）──
// 这是**系统 TCP BBR**（net.ipv4.tcp_congestion_control + net.core.default_qdisc），
// 对 vless/vmess/trojan/ss 有效；HY2 走 QUIC，它的 BBR 是入站表单里的「拥塞控制」，
// 两者是两层，别混。字段未上报（老 agent / 非 Linux）一律显示「未上报」，不猜。
const bbrText = computed(() => {
  const b = xrayInfo.value?.bbr || {}
  const text = (v) => (v == null || v === '' ? '未上报' : String(v))
  return {
    congestion: text(b.tcp_congestion_control),
    qdisc: text(b.default_qdisc),
    module: b.bbr_module == null ? '未上报' : b.bbr_module ? '已加载' : '未加载',
    conntrack: b.conntrack_max == null ? '未上报' : Number(b.conntrack_max).toLocaleString(),
  }
})

const bbrEnabled = computed(() => xrayInfo.value?.bbr?.tcp_congestion_control === 'bbr')

const enablingBBR = ref(false)
const enableBBR = async () => {
  if (!editing.value) return
  enablingBBR.value = true
  try {
    const res = await adminApi.sysctlApply(editing.value.id, { profile: 'bbr' })
    if (res?.pending) {
      toast.error(res.message || '节点未及时回执（可能离线），稍后重试')
      return
    }
    if (res?.error) {
      // agent 原文：可能是「参数未实际生效」「modprobe 失败」这类真问题，别改写
      toast.error(res.error)
      return
    }
    const applied = res?.result?.applied || {}
    const pairs = Object.keys(applied).map((k) => `${k}=${applied[k]}`)
    toast.success(pairs.length ? `已开启 BBR（实际生效：${pairs.join('，')}）` : '已开启 BBR')
    // BBR 状态是心跳上报的（30s 一次），这里先重新拉详情刷新其余字段
    await openEdit(editing.value)
  } catch (e) {
    toast.error(e.message || '下发失败')
  } finally {
    enablingBBR.value = false
  }
}

const remove = async (n) => {
  if (!confirm(`删除服务器 ${n.name}？`)) return
  try {
    const res = await adminApi.deleteNode(n.id)
    toast.success(res?.message || '已删除')
    await load()
  } catch (e) {
    toast.error(e.message || '删除失败')
  }
}

// ── TLS 证书库管理（「新建服务器」左侧的「证书」按钮）────────────
// 目的：不用进 Xray 入站页就能看到库里全部证书 + 删掉没用的。
// 铁律：source === 'local-dir'（面板机本机 acme.sh 维护）的一律禁删 ——
// 删了同步任务 6 小时内会原样搬回来，白删一次还误以为「删不干净」；
// 只有「远程签发/手工导入」的行允许删。
// 引用关系：入站列表接口按节点给，弹窗打开时逐台 xray 节点拉一遍，
// 统计每个 tls_cert_id 被哪几台「服务器（节点）」引用 —— 删除确认里点名。
const certsOpen = ref(false)
const certsLoading = ref(false)
const certs = ref([])
const certRefs = ref({}) // certId → [节点名]
const certDeletingId = ref(null)
const certConfirm = ref(null) // 待二次确认的证书行
const certConfirmOpen = ref(false) // 二次确认弹层（v-model 给 Modal）

const openCerts = async () => {
  certsOpen.value = true
  await loadCerts()
}

const loadCerts = async () => {
  certsLoading.value = true
  try {
    const [certRes, nodeRes] = await Promise.all([
      adminApi.listXrayCertificates(),
      adminApi.listNodes({ all: 1 }),
    ])
    certs.value = certRes?.certificates || []
    const allNodes = nodeRes || []
    const xrayNodes = allNodes.filter((n) => n.driver_type === 'xray')
    // 并发拉每台 xray 节点的入站，统计 tls_cert_id → 节点名
    const refs = {}
    await Promise.all(
      xrayNodes.map(async (n) => {
        try {
          const res = await adminApi.listXrayInbounds(n.id)
          for (const ib of res?.inbounds || []) {
            const cid = ib.tls_cert_id
            if (!cid) continue
            if (!refs[cid]) refs[cid] = []
            if (!refs[cid].includes(n.name)) refs[cid].push(n.name)
          }
        } catch (e) {
          /* 单台节点拉失败不阻塞整个弹窗，引用统计少一台而已 */
        }
      }),
    )
    certRefs.value = refs
  } catch (e) {
    toast.error(e.message || '证书列表加载失败')
  } finally {
    certsLoading.value = false
  }
}

const certSourceLabel = (s) =>
  s === 'local-dir' ? '本机（面板机 acme.sh 维护）' : s === 'manual' ? '手工导入' : '远程签发'

const certExpiryText = (c) => {
  if (!c.not_after) return '—'
  const d = new Date(c.not_after)
  if (Number.isNaN(d.getTime())) return '—'
  const days = Math.floor((d.getTime() - Date.now()) / 86400000)
  if (days < 0) return `${String(c.not_after).slice(0, 10)}（已过期）`
  return `${String(c.not_after).slice(0, 10)}（剩 ${days} 天）`
}

/** 被哪些服务器引用（逗号串）；没引用返回空。 */
const certRefText = (c) => (certRefs.value[c.id] || []).join('、')

const canDeleteCert = (c) => c.source !== 'local-dir'

/** 删除前的说明文案（确认弹层里展示）：引用关系 + 本机保护写在明面上。 */
const certDeleteWarn = (c) => {
  const refs = certRefText(c)
  const base =
    c.source === 'local-dir'
      ? '本机（面板机 acme.sh 维护）的证书不能在这里删 —— 删了 6 小时内同步任务会原样搬回。'
      : '删除后不可恢复；自动续签任务会跳过它，正在引用它的入站 TLS 会握手失败。'
  return refs ? `${base} 当前正在被这些服务器引用：${refs}。` : base
}

const askDeleteCert = (c) => {
  if (!canDeleteCert(c)) {
    toast.error('本机（面板机 acme.sh 维护）的证书不能在这里删')
    return
  }
  certConfirm.value = c
  certConfirmOpen.value = true
}

const doDeleteCert = async () => {
  const c = certConfirm.value
  if (!c) return
  certDeletingId.value = c.id
  try {
    await adminApi.deleteXrayCertificate(c.id)
    toast.success(`已删除证书 ${c.name}`)
    certConfirmOpen.value = false
    certConfirm.value = null
    await loadCerts()
  } catch (e) {
    toast.error(e.message || '删除失败')
  } finally {
    certDeletingId.value = null
  }
}

/** 到期时间已过（列表行标红 + 角标）。 */
const isCertExpired = (c) => {
  if (!c?.not_after) return false
  const t = new Date(c.not_after).getTime()
  return Number.isFinite(t) && t < Date.now()
}

const statusVariant = (s) => ({ online: 'success', offline: 'danger', maintenance: 'warning' }[s] || 'info')

/** 「在线」列：在线看心跳 / 最近检测时间，离线明说 agent 没连上。 */
const onlineText = (n) => {
  if (n.status === 'online') {
    return n.last_check_at ? `在线 · ${relativeTime(n.last_check_at)}` : '在线'
  }
  if (n.status === 'maintenance') return '维护中'
  return n.driver_type === 'xray' ? '离线 · agent 未连接' : '离线'
}

// 速率格式化（监控快照用）
const fmtSpeed = (v) => {
  v = Number(v) || 0
  if (v < 1024) return `${Math.round(v)} B/s`
  if (v < 1048576) return `${(v / 1024).toFixed(1)} KB/s`
  return `${(v / 1048576).toFixed(2)} MB/s`
}

// ── 卡片视图的取值口径 ─────────────────────────────────────────
// 卡片只展示接口真给的字段：缺磁盘 / 配额 / 延迟数据就不渲染对应块，
// 用 0 填充会把「没上报」伪装成「占用 0%」，管理员据此判断会出错。
const cardStatusDot = (n) => {
  if (n?.status === 'online') return 'is-online'
  if (n?.status === 'offline') return 'is-offline'
  return 'is-unknown'
}
const cardStatusText = (n) => {
  if (n?.status === 'online') return '在线'
  if (n?.status === 'offline') return '离线'
  return n?.status === 'maintenance' ? '维护中' : String(n?.status || '未知')
}

/** 指标值：百分比取整并夹到 0-100；没上报返回 null（调用方显示「—」）。 */
const cardPct = (v) => {
  if (v == null) return null
  const num = Number(v)
  if (!Number.isFinite(num)) return null
  return Math.round(Math.max(0, Math.min(100, num)))
}

/** 进度条配色阈值（对齐 ）：<65 正常 / 65-85 警告 / ≥85 危险。 */
const cardBarTone = (pct) => {
  if (pct == null) return 'is-empty'
  if (pct >= 85) return 'is-danger'
  if (pct >= 65) return 'is-warning'
  return 'is-normal'
}

/** 第二行的地址串：IPv4 / IPv6 都有时用「host / v6」，都没有就不显示。 */
const cardAddress = (n) => {
  const parts = [n?.host, n?.host_v6].filter((v) => v != null && String(v).trim() !== '')
  return parts.length ? parts.join(' / ') : ''
}

/** 第二行的内核版本：xray 看内核版本，3x-ui 面板看面板驱动版本。 */
const cardKernelText = (n) =>
  n?.driver_type === 'xray' ? n.xray_version || '内核未上报' : n.driver_version || '—'

/** 卡片右上角只放地区：字段缺失（后端还没补）时同样显示「—」，与表格列口径一致。 */
const cardRegionText = (n) => regionText(n)

/** 连接数：agent 没上报就是「—」，不写成 0。 */
const cardConns = (n) => {
  const v = n?.agent?.conns ?? n?.metrics?.conns
  return Number.isFinite(Number(v)) && v != null ? String(Number(v)) : '—'
}

/**
 * 活跃人数：agent 心跳上报的 active_users（窗口内有流量的用户数）。
 * 与 conns（TCP 连接数）不是一回事——一个用户可能开多条连接。
 * 取不到（旧 agent / 非 xray 节点）显示「—」，不写成 0。
 */
const cardActiveUsers = (n) => {
  const v = n?.agent?.active_users ?? n?.metrics?.active_users
  return Number.isFinite(Number(v)) && v != null ? String(Number(v)) : '—'
}

/** 数据滞后：只有 >60s 才值得提示（与表格里那颗「滞后」角标同一阈值）。 */
const cardLagText = (n) => {
  const lag = Number(n?.lag_seconds)
  return Number.isFinite(lag) && lag > 60 ? `滞后 ${Math.round(lag)}s` : ''
}

/** 骨架屏行数：取当前页大小估算，加载时占位高度不至于突然跳一大截。 */
const skeletonRows = computed(() => Math.min(pagination.value.per_page || 50, 6))

/**
 * 卡片上的 CPU / 内存两项，数值 + 阈值色 + 进度宽度一次算好。
 * 有 n.agent 用 n.agent，没有才退回旧的 n.metrics —— 两条数据源合并成一个口径，
 * 模板里不用再写 `a ?? b` 三遍，也不会出现「数值取自 agent、进度条取自 metrics」的错位。
 */
const cardMetrics = (n) =>
  [
    { key: 'cpu', label: 'CPU' },
    { key: 'mem', label: '内存' },
  ].map((m) => {
    const pct = cardPct(n?.agent?.[m.key] ?? n?.metrics?.[m.key])
    return {
      ...m,
      pct,
      text: pct == null ? '—' : `${pct}%`,
      tone: cardBarTone(pct),
    }
  })

onMounted(() => { load(); loadRegions(); loadMonthTraffic() })
onActivated(() => { load(); loadRegions(); loadMonthTraffic() })
onUnmounted(() => clearTimeout(searchTimer))
</script>

<template>
  <div class="an">
    <div class="an-head">
      <h1 class="ch-page-title">服务器</h1>
      <div class="an-head-actions">
        <Input v-model="searchQuery" placeholder="搜索名称 / IP / 备注..." class="an-search" data-test="server-search" />
        <Select v-model="statusFilter" :options="statusFilterOptions" size="sm" wrapper-class="an-filter" data-test="status-filter" />
        <Select v-model="regionFilter" :options="regionFilterOptions" size="sm" wrapper-class="an-filter" data-test="region-filter" />
        <Select v-model="clientFilter" :options="clientFilterOptions" size="sm" wrapper-class="an-filter" data-test="client-filter" />
        <Select v-model="sortKey" :options="sortOptions" size="sm" wrapper-class="an-filter" data-test="sort-select" />
        <Button variant="secondary" size="sm" @click="openCerts">
          <Icon name="key" :size="16" /> 证书
        </Button>
        <Button variant="primary" size="sm" @click="openCreate"><Icon name="plus" :size="16" /> 新建服务器</Button>
        <!-- 视图切换：分段按钮，图标 + 文字，窄屏只留图标（title / aria-label 仍可读屏） -->
        <div class="an-viewswitch" role="group" aria-label="视图模式">
          <button
            type="button"
            class="an-vbtn"
            :class="{ active: viewMode === 'cards' }"
            title="卡片视图"
            aria-label="卡片视图"
            data-test="view-cards"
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
            data-test="view-table"
            @click="viewMode = 'table'"
          >
            <Icon name="menu" :size="16" /><span class="an-vbtn-text">表格</span>
          </button>
        </div>
      </div>
    </div>

    <!-- 错误 / 加载 / 空态提到视图外面：卡片和表格共用一套，切视图不会丢掉重试入口 -->
    <div v-if="loadError" class="an-error" data-test="server-error">
      加载失败：{{ loadError }}
      <Button variant="secondary" size="sm" @click="load">重试</Button>
    </div>
    <Card v-else-if="!displayNodes.length" :padding="false">
      <div class="ch-empty">
        <!-- 卡片视图下每张卡约 104px 高，骨架按视图给两种形状，加载完不会明显跳一下 -->
        <Skeleton v-if="loading" :rows="skeletonRows" :height="viewMode === 'cards' ? '104px' : '40px'" />
        <template v-else>{{ isFiltering ? '没有匹配的服务器' : '暂无服务器' }}</template>
      </div>
    </Card>

    <!-- ── 卡片视图（默认，对齐 ）：只展示接口真给的字段 ── -->
    <template v-if="viewMode === 'cards'">
      <div v-if="!loadError && displayNodes.length" class="an-cards" data-test="server-cards">
        <article
          v-for="(n, idx) in displayNodes"
          :key="n.id"
          class="an-card"
          :style="{ '--i': idx }"
          data-test="server-card"
          role="button"
          tabindex="0"
          @click="openDetail(n)"
          @keydown.enter.prevent="openDetail(n)"
        >
          <!-- 头部：状态点 + 名称 + xray 标签；右侧地区 -->
          <div class="an-card-head">
            <span class="an-card-name">
              <span class="an-dot" :class="cardStatusDot(n)" :title="cardStatusText(n)" aria-hidden="true"></span>
              <span class="an-card-title" :title="n.name">{{ n.name }}</span>
              <Badge v-if="n.driver_type === 'xray'" variant="info">xray</Badge>
            </span>
            <span class="an-card-region">{{ cardRegionText(n) }}</span>
          </div>

          <!-- 第二行：地址 · 内核版本 · agent 版本（版本落后沿用 rowAgentOutdated 口径） -->
          <div class="an-card-meta">
            <span v-if="cardAddress(n)" class="an-card-addr mono" :title="cardAddress(n)">{{ cardAddress(n) }}</span>
            <span>{{ cardKernelText(n) }}</span>
            <span
              v-if="n.driver_type === 'xray'"
              :class="['an-agent-ver', { 'is-outdated': rowAgentOutdated(n) }]"
              :title="rowAgentTitle(n)"
            >agent {{ n.agent_version || '未上报' }}</span>
          </div>

          <!-- 指标区：CPU / 内存两列（后端没有磁盘数据，不做第三列假指标）。
               cardMetrics(n) 一份数据同时给数值和进度条，避免模板里重复算三遍。 -->
          <div class="an-card-metrics">
            <div v-for="m in cardMetrics(n)" :key="m.key" class="an-metric">
              <div class="an-metric-head">
                <span class="an-metric-label">{{ m.label }}</span>
                <span class="an-metric-value" :class="m.tone">{{ m.text }}</span>
              </div>
              <div class="an-bar">
                <div class="an-bar-fill" :class="m.tone" :style="{ width: `${m.pct ?? 0}%` }"></div>
              </div>
            </div>
          </div>

          <!-- 流量行：本月流量（左） + 活跃人数与连接数（右，并列一行） + 数据滞后 -->
          <div class="an-card-foot">
            <span class="an-card-traffic">本月 {{ trafficText(n) }}</span>
            <span class="an-card-sub">
              <span>活跃 {{ cardActiveUsers(n) }}</span>
              <span>连接 {{ cardConns(n) }}</span>
              <span v-if="cardLagText(n)">{{ cardLagText(n) }}</span>
            </span>
          </div>

          <!-- 操作：沿用现有方法，卡片本身也整卡可点（进详情） -->
          <div class="an-card-actions" @click.stop>
            <Button variant="ghost" size="sm" :loading="testingId === n.id" title="测试连接" @click="test(n)"><Icon name="activity" :size="14" /></Button>
            <Button variant="ghost" size="sm" title="详情" data-test="card-detail" @click="openDetail(n)"><Icon name="server" :size="14" /></Button>
            <Button variant="ghost" size="sm" title="编辑" @click="openEdit(n)"><Icon name="edit" :size="14" /></Button>
            <Button variant="ghost" size="sm" title="删除" @click="remove(n)"><Icon name="trash" :size="14" /></Button>
          </div>
        </article>
      </div>
    </template>

    <!-- ── 表格视图（原有实现，原样保留） ── -->
    <Card v-else-if="!loadError && displayNodes.length" :padding="false">
      <div class="an-table-wrap">
        <table class="ch-table">
          <thead>
            <tr>
              <th>状态</th>
              <th>名称 / 地区</th>
              <th>IP</th>
              <th>版本</th>
              <th>在线</th>
              <th>流量</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="n in displayNodes" :key="n.id" data-test="server-row" @click="openDetail(n)">
              <td class="an-status-cell">
                <Badge v-if="n.driver_type === 'xray' && !hasInbounds(n)" variant="warning" dot>未建入站</Badge>
                <Badge v-else :variant="statusVariant(n.status)" dot>{{ n.status === 'online' ? '在线' : n.status === 'offline' ? '离线' : n.status }}</Badge>
                <span v-if="n.driver_type === 'xray' && n.lag_seconds > 60" class="an-muted"> 滞后 {{ n.lag_seconds }}s</span>
              </td>
              <!-- flex 容器必须放 td 内部的 div：direct td { display:flex } 会让该单元格
                   退出表格列模型，表头/表体列宽对不上（v3.5.0 起的错位 bug）。 -->
              <td>
                <div class="an-name-cell">
                  <span class="an-name">{{ n.name }}</span>
                  <Badge v-if="n.driver_type === 'xray'" variant="info">xray</Badge>
                  <span class="an-region">{{ regionText(n) }}</span>
                </div>
              </td>
              <td class="mono an-ip">
                <span class="an-ip-line">{{ n.host || '—' }}</span>
                <span v-if="n.host_v6" class="an-ip-line">{{ n.host_v6 }}</span>
              </td>
              <td class="mono">
                <div class="an-version">
                  <span class="an-version-kernel">{{ n.driver_type === 'xray' ? (n.xray_version || '内核未上报') : (n.driver_version || '—') }}</span>
                  <span
                    v-if="n.driver_type === 'xray'"
                    :class="['an-agent-ver', { 'is-outdated': rowAgentOutdated(n) }]"
                    :title="rowAgentTitle(n)"
                  >agent {{ n.agent_version || '未上报' }}</span>
                </div>
              </td>
              <td>
                <div class="an-online-cell">
                  <span class="an-online">{{ onlineText(n) }}</span>
                  <span v-if="n.driver_type === 'xray' && (n.agent || n.metrics)" class="an-metrics">
                    CPU {{ (n.agent?.cpu ?? n.metrics?.cpu) != null ? Math.round(n.agent?.cpu ?? n.metrics?.cpu) + '%' : '—' }} · 内存
                    {{ (n.agent?.mem ?? n.metrics?.mem) != null ? Math.round(n.agent?.mem ?? n.metrics?.mem) + '%' : '—' }} · 连接 {{ n.agent?.conns ?? '—' }}
                  </span>
                </div>
              </td>
              <td class="mono an-traffic">{{ trafficText(n) }}</td>
              <td @click.stop>
                <div class="ch-actions an-actions">
                  <Button variant="ghost" size="sm" :loading="testingId === n.id" title="测试连接" @click="test(n)"><Icon name="activity" :size="14" /></Button>
                  <Button variant="ghost" size="sm" title="详情" data-test="row-detail" @click="openDetail(n)"><Icon name="server" :size="14" /></Button>
                  <Button variant="ghost" size="sm" title="编辑" @click="openEdit(n)"><Icon name="edit" :size="14" /></Button>
                  <Button variant="ghost" size="sm" title="删除" @click="remove(n)"><Icon name="trash" :size="14" /></Button>
                </div>
              </td>
            </tr>
            <tr v-if="loadError">
              <td colspan="7" class="ch-empty">
                加载失败：{{ loadError }}
                <Button variant="secondary" size="sm" @click="load">重试</Button>
              </td>
            </tr>
            <tr v-else-if="!displayNodes.length">
              <td colspan="7" class="ch-empty">
                <Skeleton v-if="loading" :rows="5" height="32px" />
                <template v-else>{{ isFiltering ? '没有匹配的服务器' : '暂无服务器' }}</template>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </Card>

    <!-- 过滤态（搜索 / 状态筛选）已经取出全部服务器在前端过滤，分页无意义 -->
    <Pagination
      v-if="!isFiltering"
      :page="pagination.current_page"
      :last-page="pagination.last_page"
      :total="pagination.total"
      :loading="loading"
      @prev="prev"
      @next="next"
    />

    <Modal v-model="modalOpen" :title="editing ? '编辑服务器' : '新建服务器'" width="560px">
      <div class="ch-form">
        <div class="an-grid">
          <label class="an-field">
            <span>服务器类型</span>
            <Select v-model="form.driver_type" :options="driverTypeOptions" :disabled="!!editing" />
          </label>
          <label class="an-field">
            <span>名称</span>
            <Input v-model="form.name" :placeholder="isXrayForm ? '如 HK-01' : '选择入站后自动生成'" />
          </label>
        </div>

        <!-- 地区 / 容量：两种节点类型通用。地区决定这个节点收哪批用户（不设 = 全量下发），
             容量是承载用户数上限（留空 = 不限）。两者各自一个端点，保存时按需单独提交。 -->
        <div class="an-grid">
          <label class="an-field">
            <span>地区</span>
            <Select v-model="form.region_id" :options="regionOptions" />
          </label>
          <label class="an-field">
            <span>容量（承载用户数上限，留空 = 不限）</span>
            <Input v-model="form.capacity" type="number" placeholder="不限" />
          </label>
        </div>

        <!-- 容量建议：按最近 7 天内存样本反推。接口没就绪 / 没样本时整行不渲染（不编数字）。 -->
        <p v-if="recSuggest" class="an-rec" data-test="capacity-rec">
          💡 系统建议 {{ wanText(recSuggest) }}（置信度 {{ confLabel(recConfidence) }}）
          <Button variant="ghost" size="sm" @click="adoptRecommend">采用</Button>
        </p>

        <!-- ── xray 裸内核节点：一条安装命令装完，agent 自动注册 ── -->
        <template v-if="isXrayForm">
          <label class="an-field">
            <span>服务器地址（VPS 公网 IP / 域名，用户连接用）</span>
            <Input v-model="form.host" mono placeholder="1.2.3.4" />
          </label>
          <label class="an-field">
            <span>服务器 IPv6 地址（可选，绑 IPv6 的入站用它生成订阅）</span>
            <Input v-model="form.host_v6" mono placeholder="2602:fa4f::1 或 v6.example.com" />
          </label>
          <p class="an-hint">
            填独立的 IPv6 地址或只解析 AAAA 的域名，不要与上面的地址共用同一个域名
            （xray 会随机抽 IP）。入站的「地址族」选 IPv6 时，订阅链接改用这里填的地址。
          </p>

          <template v-if="editing && xrayInfo">
            <label class="an-field">
              <span>安装命令（在新 VPS 上以 root 粘贴执行，装完自动注册上线）</span>
              <textarea class="an-cmd" readonly rows="3" :value="xrayInfo.install_command"></textarea>
            </label>
            <div>
              <CopyButton :text="xrayInfo.install_command" label="复制安装命令" />
            </div>
            <div class="an-xray-meta">
              <span>内核 {{ xrayInfo.xray_version || '未上报' }}</span>
              <span>{{ xrayInfo.ws_connected ? 'WS 长连接' : 'HTTP 降级通道' }}</span>
              <span>{{ xrayInfo.has_inbounds ? '已配置入站' : '未建入站' }}</span>
              <span>agent {{ xrayInfo.agent_version || '未上报' }}</span>
              <span v-if="xrayInfo.lag_seconds > 60">配置滞后 {{ xrayInfo.lag_seconds }}s</span>
            </div>
            <!-- 密钥单独一行：它是 40 位定长串，和上面四项挤一行会被截成「VpM2…」看不全。
                 能复制完整值（仅详情接口返回全文；列表接口仍只给前 4 位）。 -->
            <label class="an-field">
              <span>节点密钥（安装命令里已带，需要单独拷贝时用这条）</span>
              <div class="an-secret">
                <Input :model-value="xrayInfo.node_secret || xrayInfo.node_secret_prefix || '—'" mono readonly />
                <CopyButton
                  v-if="xrayInfo.node_secret"
                  :text="xrayInfo.node_secret"
                  label="复制密钥"
                />
              </div>
            </label>
            <!-- agent 自升级：面板上这份二进制比节点新时才提示；点一下只入队指令，节点自己换并重启 -->
            <div v-if="agentOutdated" class="an-agent-upgrade">
              <span>面板上已有新版 agent {{ xrayInfo.agent_latest }}，升级不会中断用户连接</span>
              <Button variant="secondary" size="sm" :loading="upgradingAgent" @click="upgradeAgent">
                升级 agent
              </Button>
            </div>
            <p v-else-if="xrayInfo.agent_upgrade_pending" class="an-muted">
              已下发升级指令，等待服务器取走执行（服务器离线时会在上线后自动执行）。
            </p>
            <div v-if="xrayInfo.agent" class="an-xray-meta">
              <span>CPU {{ xrayInfo.agent.cpu != null ? xrayInfo.agent.cpu.toFixed(1) + '%' : '—' }}</span>
              <span>内存 {{ xrayInfo.agent.mem != null ? xrayInfo.agent.mem.toFixed(1) + '%' : '—' }}</span>
              <span>连接 {{ xrayInfo.agent.conns ?? 0 }}</span>
              <span>活跃用户 {{ xrayInfo.agent.active_users ?? 0 }}</span>
              <span>↑ {{ fmtSpeed(xrayInfo.agent.up_speed) }} · ↓ {{ fmtSpeed(xrayInfo.agent.down_speed) }}</span>
            </div>
            <!-- 系统 TCP BBR（issue #94 R4/R5）：状态来自心跳，按钮只下发 sysctl_apply。
                 HY2 的 QUIC BBR 在入站表单里，不在这里。 -->
            <div class="an-bbr">
              <div class="an-xray-meta">
                <span>拥塞控制 {{ bbrText.congestion }}</span>
                <span>队列规则 {{ bbrText.qdisc }}</span>
                <span>tcp_bbr 模块 {{ bbrText.module }}</span>
                <span>conntrack 上限 {{ bbrText.conntrack }}</span>
              </div>
              <Button
                variant="secondary"
                size="sm"
                :loading="enablingBBR"
                :disabled="enablingBBR"
                @click="enableBBR"
              >
                {{ bbrEnabled ? '重新应用 BBR' : '开启 BBR' }}
              </Button>
            </div>
            <p class="an-hint">
              开启 BBR 只影响系统 TCP（vless/vmess/trojan/ss）；HY2 走 QUIC，它的拥塞控制
              在入站表单的「拥塞控制」里选。参数写入节点
              /etc/sysctl.d/99-controlhub-tuning.conf，回执显示的是读回的实际生效值。
            </p>
          </template>
          <p v-else class="an-muted">保存后此处显示安装命令。新 VPS 粘贴执行即自动注册上线（GitHub 零依赖）。</p>
        </template>

        <!-- ── 3x-ui 面板节点 ── -->
        <template v-else>
          <label class="an-field an-panel-url">
            <span>面板地址（粘贴完整 URL 自动解析，失焦后填充下方字段）</span>
            <div class="an-panel-url-row">
              <Input v-model="panelUrl" mono placeholder="https://your-panel.com:port/path/" @blur="parsePanelUrl" />
              <Button variant="secondary" size="sm" @click="parsePanelUrl">解析</Button>
            </div>
          </label>

          <div class="an-grid">
            <label class="an-field">
              <span>主机</span>
              <Input v-model="form.host" placeholder="hk.example.com" />
            </label>
            <label class="an-field">
              <span>端口</span>
              <Input v-model="form.port" type="number" mono />
            </label>
            <label class="an-field">
              <span>协议</span>
              <Select v-model="form.scheme" :options="schemeOptions" />
            </label>
          </div>
          <label class="an-field">
            <span>webBasePath（面板路径前缀，如 /vNWY...，无则留空）</span>
            <Input v-model="form.web_base_path" mono placeholder="/your-path（无则留空）" />
          </label>
          <div class="an-grid">
            <label class="an-field">
              <span>面板用户名</span>
              <Input v-model="form.username" />
            </label>
            <label class="an-field">
              <span>面板密码{{ editing ? '（留空不改）' : '' }}</span>
              <Input v-model="form.password" type="password" />
            </label>
          </div>
          <label class="an-field">
            <span>API Token（Bearer，推荐）</span>
            <Input v-model="form.api_key" mono />
          </label>
          <div class="an-grid">
            <label v-for="proto in BIND_PROTOCOLS" :key="proto" class="an-field">
              <span>{{ BIND_LABELS[proto] }} 入站（可多选）</span>
              <div class="an-checkbox-list">
                <label v-for="o in inboundOptions[proto]" :key="o.id" class="an-checkbox-item">
                  <input type="checkbox" :checked="form.inbounds[proto].includes(o.id)" @change="toggleInbound(proto, o.id)" />
                  <span>{{ o.label }} [id:{{ o.id }}]</span>
                </label>
                <span v-if="!inboundOptions[proto].length" class="an-muted">请先拉取入站列表</span>
              </div>
            </label>
          </div>
          <Button variant="secondary" size="sm" :loading="probing" class="an-probe-btn" @click="fetchInbounds">
            <Icon name="refresh" :size="14" /> 拉取入站列表
          </Button>
          <label class="an-field ch-field-row">
            <input v-model="form.verify_ssl" type="checkbox" />
            <span>校验 SSL 证书（自签/证书链不全时关闭）</span>
          </label>
        </template>

        <label class="an-field ch-field-row">
          <input v-model="form.enabled" type="checkbox" />
          <span>启用</span>
        </label>
      </div>
      <template #footer>
        <Button variant="secondary" size="sm" @click="modalOpen = false">取消</Button>
        <Button variant="primary" size="sm" :success="saved" @click="save">保存</Button>
      </template>
    </Modal>

    <!-- ── TLS 证书库管理：列表 + 删除（本机来源禁删；被引用的点名提醒）── -->
    <Modal v-model="certsOpen" title="TLS 证书库" width="680px">
      <div v-if="certsLoading" class="ac-loading">加载中…</div>
      <template v-else>
        <p v-if="!certs.length" class="ac-empty">
          证书库还是空的。HY2 入站的证书在这里统一管理：在入站表单里点「签发证书」，
          或从「TLS 证书库」手动导入后，就会出现在这里。
        </p>
        <div v-else class="ac-list">
          <div v-for="c in certs" :key="c.id" class="ac-row" :class="{ 'ac-row--expired': isCertExpired(c) }">
            <div class="ac-main">
              <p class="ac-name">
                {{ c.name }}
                <Badge v-if="c.source === 'local-dir'" variant="info" size="sm">本机</Badge>
                <Badge v-else-if="c.source === 'manual'" variant="secondary" size="sm">手工</Badge>
                <Badge v-else variant="secondary" size="sm">远程</Badge>
                <Badge v-if="isCertExpired(c)" variant="danger" size="sm">已过期</Badge>
              </p>
              <p class="ac-meta">
                <span v-if="c.domain" class="mono">{{ c.domain }}</span>
                <span>· 到期 {{ certExpiryText(c) }}</span>
                <span v-if="certRefText(c)">· 被 <strong>{{ certRefText(c) }}</strong> 引用</span>
                <span v-else>· 暂无入站引用</span>
              </p>
            </div>
            <div class="ac-actions">
              <Button
                variant="ghost"
                size="sm"
                :disabled="!canDeleteCert(c)"
                :title="canDeleteCert(c) ? '删除这张证书' : '本机（面板机 acme.sh 维护）的证书不能在这里删'"
                @click="askDeleteCert(c)"
              >
                <Icon name="trash" :size="14" />
              </Button>
            </div>
          </div>
        </div>
        <p class="ac-hint">
          标「本机」的证书由面板机 acme.sh 维护（每 6 小时同步进库），这里不能删；
          「远程」是各节点通过「签发证书」签的，「手工」是手动导入的 —— 这两类可以删，
          删掉后自动续签会跳过它，正在引用的入站 TLS 会握手失败。
        </p>
      </template>
      <template #footer>
        <Button variant="secondary" size="sm" @click="certsOpen = false">关闭</Button>
      </template>
    </Modal>

    <!-- 删除证书：二次确认（引用关系 + 后果写在明面上） -->
    <Modal v-model="certConfirmOpen" title="删除证书" width="460px">
      <div v-if="certConfirm" class="ac-confirm">
        <p>确定删除证书 <strong>{{ certConfirm.name }}</strong>？</p>
        <p class="ac-confirm-warn">{{ certDeleteWarn(certConfirm) }}</p>
      </div>
      <template #footer>
        <Button variant="secondary" size="sm" :disabled="certDeletingId" @click="certConfirmOpen = false">取消</Button>
        <Button variant="danger" size="sm" :loading="!!certDeletingId" @click="doDeleteCert">确认删除</Button>
      </template>
    </Modal>

    <!-- ── 服务器详情弹窗（对齐 ：属性区 + 10 个操作）── -->
    <ServerDetailModal
      v-model="detailOpen"
      :node="detailNode"
      :detail="detailData"
      :loading="detailLoading"
      :month="detailMonth"
      :region-text="regionText(detailData || detailNode)"
      :binding-text="bindingText(detailData || detailNode)"
      :source-text="sourceText(detailData || detailNode)"
      @action="onDetailAction"
      @refresh="refreshDetail"
    />

    <!-- ── 调优（POST /nodes/:node/sysctl）：只下发白名单 profile，回执里是实际生效值 ── -->
    <Modal v-model="tuneOpen" title="系统调优" width="480px">
      <div class="ch-form">
        <p class="an-hint">
          参数写入节点 <code>/etc/sysctl.d/99-controlhub-tuning.conf</code> 并立即生效（不重启）。
          回执显示的是节点读回的实际生效值；只影响系统 TCP，HY2 的 QUIC 拥塞控制另在入站表单里。
        </p>
        <label class="an-field">
          <span>调优项</span>
          <Select v-model="tuneProfile" :options="tuneProfileOptions" />
        </label>
        <p class="an-muted">服务器：{{ tuneNode?.name }}</p>
      </div>
      <template #footer>
        <Button variant="secondary" size="sm" @click="tuneOpen = false">取消</Button>
        <Button variant="primary" size="sm" :loading="tuneSaving" @click="applyTune">下发</Button>
      </template>
    </Modal>

  </div>
</template>

<style scoped src="@/assets/styles/pages/admin/Nodes.css"></style>
