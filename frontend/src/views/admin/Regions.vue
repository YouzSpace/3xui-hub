<script setup>
/**
 * Admin 地区与调度：地区列表 + 展开看节点 + 容量水位 + 迁移/均衡入口。
 *
 * 口径（与后端一致）：
 *  - 地区 = 一组节点；新用户建号 / 换套餐时才按地区绑 1 台（user_nodes），
 *    均衡组默认不下发，存量老用户用「老用户批量入组」显式补绑定 / 存量名单。
 *  - 未设地区的节点按「全量下发」处理 —— 升级后一个地区都不建，行为与升级前完全一致。
 *  - 迁移 / 均衡都是后台任务：接口立即回 job_id，进度靠轮询 /migrations/jobs/:job_id。
 *
 * 后端接口由并行任务实现，字段缺失时一律兜底成「—」/「不限」，页面不能崩。
 */
import { ref, computed, onMounted, onActivated, onBeforeUnmount } from 'vue'
import Card from '@/components/ui/Card.vue'
import Button from '@/components/ui/Button.vue'
import Badge from '@/components/ui/Badge.vue'
import Input from '@/components/ui/Input.vue'
import Select from '@/components/ui/Select.vue'
import Modal from '@/components/ui/Modal.vue'
import Icon from '@/components/ui/Icon.vue'
import ProgressBar from '@/components/ui/ProgressBar.vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'
import { useAsyncData } from '@/composables/useAsyncData'
import { useConfirm } from '@/composables/useConfirm'
import { useCrudForm } from '@/composables/useCrudForm'

const toast = useToast()
const { confirm } = useConfirm()

// 页面主体数据（地区列表 + 节点全量）交给 useAsyncData：切页 abort 旧请求、
// keep-alive 退场后不落数据、卸载后不写 ref —— 这几个边界不用每个页面各想一遍。
const {
  data: pageData,
  loading,
  error: loadError,
  run: runLoad,
} = useAsyncData(fetchPage, { initial: { regions: [], nodes: [] }, fallbackMessage: '加载失败' })
const regions = computed(() => pageData.value?.regions ?? [])
// 节点全量列表：未归属节点块 + 迁移时的目标节点都从这里取
const nodesAll = computed(() => pageData.value?.nodes ?? [])
// /regions/overview 的原始响应；取不到时用地区列表兜底（并行开发期间后端可能还没这个接口）
const overview = ref(null)

const expandedId = ref(null)
const regionNodes = ref([])
const regionNodesLoading = ref(false)
// 直接归到本组的端口（#入站级分组）：地区页只列「机器」，端口单独归组时机器可以不在本组。
// 不显示的话「只有端口、没有机器」的严格组看起来像空的，容易误判成没生效。
// 数据来自 GET /regions/:id/inbounds（与套餐弹窗同源，不额外造接口）。
const regionPorts = ref({}) // { [regionId]: RegionPort[] }
const portsUnavailable = ref(false) // 端点没就绪（老后端 404）时本会话不再逐地区追问

// ===== 小工具 =====
const num = (v) => (typeof v === 'number' && Number.isFinite(v) ? v : null)
/** 百分比：分母缺失 / 为 0 时返回 null（页面显示「—」，不是 0%） */
const pct = (used, total) => {
  const u = num(used) ?? 0
  const t = num(total)
  if (t == null || t <= 0) return null
  return Math.round((u / t) * 100)
}
const statusVariant = (s) => ({ online: 'success', offline: 'danger', maintenance: 'warning' }[s] || 'info')
const driverLabel = (t) => (t === '3xui' ? '3x-ui' : (t || '—'))
const regionName = (id) => regions.value.find((r) => r.id === id)?.name || ''
const capText = (v) => (v == null || v === 0 ? '不限' : v)

// ===== 总览 =====
const sumBy = (key) => regions.value.reduce((acc, r) => acc + (num(r[key]) ?? 0), 0)
const totalNodes = computed(() => num(overview.value?.node_total) ?? nodesAll.value.length)
// 剩余席位：只数当前在线、且设了容量上限的机器，逐台算「容量 - 已绑」，不足按 0。
// 不下发就不除任何东西（不做「换算成人头」）：一台 2000 席位的在线机器绑了 600 人 = 1400 席位。
const remainingSeats = computed(() =>
  nodesAll.value
    .filter((n) => n.capacity != null && n.capacity > 0 && n.status === 'online')
    .reduce((a, n) => a + Math.max(0, n.capacity - (n.bound_users || 0)), 0),
)
// 席位合计（有上限节点的容量之和）：仍是使用率的分母。
const seatCapacity = computed(() => num(overview.value?.capacity_total) ?? sumBy('capacity_total'))
// 使用率的分子只数「有上限节点上的绑定席位」；分母是同一批节点的席位合计。
// 不再用绑定行数（会把不限容量节点上的绑定算进去、比例虚高）。
const totalUsed = computed(() => num(overview.value?.capacity_used) ?? sumBy('capacity_used'))
// 已绑用户 = 去重人数（一人绑多个地区只算 1）；不再用绑定条数，否则按地区重复计人。
const boundUsers = computed(() => num(overview.value?.bound_users) ?? sumBy('user_count'))
// 不限容量机器数：优先用总览，总览没就绪时按已加载节点现算（容量为空的机器）。
const unlimitedNodes = computed(
  () => num(overview.value?.unlimited_nodes) ?? nodesAll.value.filter((n) => n.capacity == null).length,
)
// 使用率 = 席位 / 席位合计。
const totalUsage = computed(() => pct(totalUsed.value, seatCapacity.value))

/** 节点使用率：优先用后端算好的 agree_ratio（0~1），否则按 已绑/容量 现算 */
const nodeUsage = (n) => {
  const ratio = num(n?.agree_ratio)
  if (ratio != null) return Math.round(ratio * 100)
  return pct(n?.bound_users, n?.capacity)
}

const unassignedNodes = computed(() => nodesAll.value.filter((n) => n.region_id == null))

/** 入站归属文本（#入站级分组）：有归属地区显示地区名，否则「跟随节点」。 */
const inboundRegionText = (ib) => ib.region_name || '跟随节点'

/** 本组里的机器 id 集合（判断端口是否「跟着机器」展示，避免端口和机器重复列出）。 */
const machinesInRegion = (r) => {
  const set = new Set()
  if (r?.id == null) return set
  for (const n of nodesAll.value) {
    if (Number(n.region_id) === Number(r.id)) set.add(Number(n.id))
  }
  return set
}

/**
 * 本组需要「单独列出来的端口」：只算**宿主机器不在本组**的那些（端口级单独归组）。
 *
 * 口径（与组级下发一致）：
 *  - 机器在组里 → 端口跟着机器行展示，不再单独列（否则同一个端口出现两遍）；
 *  - 只有「机器在别组、端口单独归本组」才在这里单独列出来；
 *  - 均衡组（非严格组）不展示严格组端口，故非严格组一律为空。
 */
const portOnlyOf = (r) => {
  if (!r?.strict) return []
  const machines = machinesInRegion(r)
  return (regionPorts.value[r?.id] ?? []).filter((pt) => !machines.has(Number(pt.node_id)))
}
/** 地区行「端口」列：本组需要单独列出的端口数（不含已由机器行代表的端口）。 */
const portCountOf = (r) => portOnlyOf(r).length
/** 展开区列出的本组端口列表（同上，只列端口级单独归组的）。 */
const regionPortsOf = (r) => portOnlyOf(r)

/** 机器行下的「入站归属」只展示归属本组的入站：显式归到别的组的端口不在本组机器下列出。 */
const ownInbounds = (n, r) => {
  const list = n?.inbounds ?? []
  if (r?.id == null) return list
  return list.filter((ib) => ib.region_id == null || Number(ib.region_id) === Number(r.id))
}

/** 端口所属机器上的已绑人数（端口本身不参与容量/席位，只看它所在机器绑了多少人）。 */
const nodeBoundOf = (nodeId) => {
  const n = nodesAll.value.find((x) => Number(x.id) === Number(nodeId))
  return n?.bound_users ?? 0
}

// ===== 容量告警（>=85% 黄、>=95% 红）=====
// 接口 GET /regions/alerts 的 data = { alerts: [...], counts: { warn, critical } }。
// 后端还没这个端点（404）时 counts 归零、两条告警条都不渲染 —— 宁可什么都不显示，也不编告警。
const alertCounts = ref({ warn: 0, critical: 0 })

const loadAlerts = async () => {
  try {
    const res = await adminApi.regionsAlerts()
    const counts = res?.counts || {}
    alertCounts.value = { warn: num(counts.warn) ?? 0, critical: num(counts.critical) ?? 0 }
  } catch (e) {
    alertCounts.value = { warn: 0, critical: 0 }
  }
}

// ===== 容量推荐（每台节点一条）=====
// 接口 GET /nodes/:id/capacity-recommend 是逐节点的：只问当前页面上真正渲染的节点，
// 一次最多 50 台（节点多时宁可不显示，也不打一串请求）。
// 后端字段可能是 Go 名（Suggest）也可能带 json tag（suggest），两种都认。
const recById = ref({})
// 整批都失败 = 后端还没这个端点：本次会话不再追问，免得每次刷新打一串 404
const recUnavailable = ref(false)
const REC_MAX = 50

const field = (o, ...names) => {
  for (const k of names) if (o && o[k] != null) return o[k]
  return null
}

const loadRecs = async (list) => {
  if (recUnavailable.value) return
  const ids = (list || []).map((n) => n?.id).filter((id) => id != null).slice(0, REC_MAX)
  if (!ids.length) return
  try {
    const res = await Promise.allSettled(ids.map((id) => adminApi.capacityRecommend(id)))
    const next = { ...recById.value }
    res.forEach((r, i) => {
      if (r.status === 'fulfilled' && r.value) next[ids[i]] = r.value
    })
    recById.value = next
    if (res.every((r) => r.status === 'rejected')) recUnavailable.value = true
  } catch (e) {
    // 连方法都没有（后端刚合入 / mock 环境）：静默降级，建议列显示「—」
    recUnavailable.value = true
  }
}

const recOf = (n) => recById.value[n?.id] || null
/** 建议容量：拿不到或 <=0 都算「没有建议」，返回 null（模板据此显示「—」） */
const suggestOf = (n) => {
  const s = num(field(recOf(n), 'Suggest', 'suggest'))
  return s != null && s > 0 ? s : null
}
const confOf = (n) => String(field(recOf(n), 'Confidence', 'confidence') || '').toLowerCase()
// 置信度图标：high ✅ / medium ⚠️ / low 💡（后端给了别的值也按 low 处理）
const CONF_ICON = { high: '✅', medium: '⚠️', low: '💡' }
const confIcon = (n) => CONF_ICON[confOf(n)] || '💡'
const recReason = (n) => String(field(recOf(n), 'Reason', 'reason') || '')

const adoptingId = ref(null)
/** 一键采用：把建议值写成该节点的容量上限（PUT /nodes/:id/capacity） */
const adopt = async (n) => {
  const s = suggestOf(n)
  if (!s) return
  adoptingId.value = n.id
  try {
    await adminApi.setNodeCapacity(n.id, s)
    toast.success(`已把「${n.name}」的容量上限设为 ${s}`)
    await load()
  } catch (e) {
    toast.error(e.message || '采用建议失败')
  } finally {
    adoptingId.value = null
  }
}

// ===== 加载 =====
const loadOverview = async () => {
  try {
    overview.value = await adminApi.regionOverview()
  } catch (e) {
    // 总览接口没就绪不影响列表：按地区汇总兜底（节点总数用已加载节点数）
    overview.value = null
  }
}

const loadRegionNodes = async (id) => {
  regionNodesLoading.value = true
  try {
    const rn = await adminApi.listRegionNodes(id)
    // 后端返回 { region_id, region_name, nodes: [...] }
    regionNodes.value = Array.isArray(rn) ? rn : (rn?.nodes ?? [])
    // 展开的这批节点才需要建议容量（逐节点接口，只为看得见的行问）
    await loadRecs(regionNodes.value)
  } catch (e) {
    regionNodes.value = []
    toast.error(e.message || '加载地区节点失败')
  } finally {
    regionNodesLoading.value = false
  }
}

/**
 * 一次性把「所有组」的端口读完，供地区行的「端口」列显示计数。
 *
 * 与 RegionNodes 的口径区别：按**入站**的 region_id 查，不要求机器本身在该组，
 * 所以「机器归 A、某个端口单独归 B」时 B 组也能看到它（与套餐弹窗同源）。
 * 地区数不多；整批都失败 = 后端没这个端点（老后端 404），本会话不再追问。
 */
const loadAllRegionPorts = async (list) => {
  if (portsUnavailable.value) return
  const ids = (list || []).map((r) => r?.id).filter((id) => id != null)
  if (!ids.length) return
  const results = await Promise.allSettled(ids.map((id) => adminApi.listRegionPorts(id)))
  const next = { ...regionPorts.value }
  results.forEach((res, i) => {
    const id = ids[i]
    next[id] = res.status === 'fulfilled'
      ? (Array.isArray(res.value) ? res.value : (res.value?.inbounds ?? []))
      : []
  })
  regionPorts.value = next
  if (results.every((r) => r.status === 'rejected')) portsUnavailable.value = true
}

const refreshExpanded = async () => {
  if (expandedId.value) await loadRegionNodes(expandedId.value)
}

/**
 * 整页数据装载：主体（地区 + 节点）失败就整页报错；总览 / 告警 / 建议容量各自降级，
 * 接口没就绪时只少一块，不影响列表。
 */
async function fetchPage() {
  const [rs, ns] = await Promise.all([adminApi.listRegions(), adminApi.listNodes({ all: 1 })])
  // 后端 /regions 返回 { regions: [...] }，/nodes 直接返回数组 —— 两种形态都要兼容
  const nextRegions = Array.isArray(rs) ? rs : (rs?.regions ?? [])
  const nextNodes = Array.isArray(ns) ? ns : []
  await loadOverview()
  await loadAlerts()
  // 未归属节点表一进页面就渲染，它的建议容量也要问（地区内的节点等展开时再问）
  await loadRecs(nextNodes.filter((n) => n.region_id == null))
  await loadAllRegionPorts(nextRegions)
  // 展开的地区可能已被删掉，收起；还在就刷新它的节点
  if (expandedId.value && !nextRegions.some((r) => r.id === expandedId.value)) {
    expandedId.value = null
    regionNodes.value = []
  } else {
    await refreshExpanded()
  }
  return { regions: nextRegions, nodes: nextNodes }
}

const load = async () => {
  if (loading.value) return
  await runLoad()
  // 失败不吞：把具体原因弹出来（哪个接口、后端给的原话）
  if (loadError.value) toast.error(loadError.value)
}

const toggle = async (r) => {
  if (expandedId.value === r.id) {
    expandedId.value = null
    regionNodes.value = []
    return
  }
  expandedId.value = r.id
  regionNodes.value = []
  await loadRegionNodes(r.id)
}

// ===== 地区新建 / 编辑 / 删除 =====
const formOpen = ref(false)

// 表单状态（值、校验、提交中、回填）交给 useCrudForm；toast 措辞留在页面里
const {
  form,
  submitting: saving,
  submit: saveRegion,
  reset: resetForm,
  setForm,
} = useCrudForm({
  initial: () => ({ id: null, name: '', sort: 0 }),
  validate: (f) => ({ name: String(f.name ?? '').trim() ? '' : '地区名不能为空' }),
  onInvalid: (errs) => toast.error(Object.values(errs)[0]),
  onSubmit: async (f) => {
    const name = String(f.name ?? '').trim()
    const sort = Number(f.sort)
    const payload = {
      name,
      sort: Number.isFinite(sort) ? sort : 0,
    }
    if (f.id) await adminApi.updateRegion(f.id, payload)
    else await adminApi.createRegion(payload)
  },
  onSuccess: async () => {
    toast.success(form.value.id ? '已保存' : '已新建地区')
    formOpen.value = false
    await load()
  },
  onError: (e) => toast.error(e?.message || '保存失败'),
})

const openCreate = () => {
  resetForm()
  // 新建默认排到最后一个
  setForm({ sort: regions.value.length })
  formOpen.value = true
}
const openEdit = (r) => {
  setForm({ id: r.id, name: r.name, sort: r.sort ?? 0 })
  formOpen.value = true
}

const removeRegion = async (r) => {
  if (!(await confirm({ title: '删除地区', message: `删除地区「${r.name}」？`, danger: true }))) return
  try {
    await adminApi.deleteRegion(r.id)
    toast.success('已删除')
    await load()
  } catch (e) {
    // 地区下还有节点时后端会拒绝，msg 形如「该地区还有 N 台节点，请先移出」—— 原样展示
    toast.error(e.message || '删除失败')
  }
}

// ===== 后台任务（迁移 / 均衡）进度 =====
const jobOpen = ref(false)
const jobTitle = ref('后台任务')
const job = ref(null)
let jobTimer = null

const jobPercent = computed(() => {
  const total = num(job.value?.total) ?? 0
  const done = num(job.value?.done) ?? 0
  return total > 0 ? Math.round((done / total) * 100) : 0
})

const stopPoll = () => {
  if (jobTimer) {
    clearTimeout(jobTimer)
    jobTimer = null
  }
}

const isJobDone = (j) => ['finished', 'failed', 'error', 'done', 'success'].includes(String(j?.status || '').toLowerCase())

const startJob = async (jobId, label) => {
  if (!jobId) {
    toast.error('后端没有返回任务号，请重试')
    return
  }
  jobTitle.value = label
  job.value = { status: 'running', total: 0, done: 0, failed: 0 }
  jobOpen.value = true
  stopPoll()

  const tick = async () => {
    try {
      const j = (await adminApi.migrationJob(jobId)) || {}
      job.value = j
      if (!isJobDone(j)) {
        jobTimer = setTimeout(tick, 1500)
        return
      }
      stopPoll()
      const failed = num(j.failed) ?? 0
      if (String(j.status || '').toLowerCase() === 'failed' || j.error) {
        toast.error(j.error || `${label}失败`)
      } else {
        toast.success(`${label}完成：${num(j.done) ?? 0} / ${num(j.total) ?? 0}` + (failed ? `，失败 ${failed}` : ''))
      }
      await load()
    } catch (e) {
      stopPoll()
      toast.error(e.message || '查询任务进度失败')
    }
  }

  await tick()
}

// ===== 迁移（节点 → 另一台节点） =====
const migOpen = ref(false)
const migSource = ref(null)
const migTargetId = ref(null)
const migQty = ref('')
const migSubmitting = ref(false)

const openMigrate = (node) => {
  migSource.value = node
  migTargetId.value = null
  migQty.value = ''
  migOpen.value = true
}

const targetOptions = computed(() =>
  nodesAll.value
    .filter((n) => n.id !== migSource.value?.id)
    .map((n) => {
      const rn = regionName(n.region_id)
      return { value: n.id, label: `${n.name}${rn ? `（${rn}）` : '（未归属）'}` }
    }),
)

const submitMigrate = async () => {
  if (!migSource.value) return
  if (!migTargetId.value) {
    toast.error('请选择目标节点')
    return
  }
  // 留空 = 全部迁移（后端约定 count <= 0）
  const raw = String(migQty.value).trim()
  const count = raw === '' ? 0 : Number(raw)
  if (!Number.isInteger(count) || count < 0) {
    toast.error('迁移数量需为整数，或留空 = 全部')
    return
  }
  migSubmitting.value = true
  try {
    const res = await adminApi.migrateNode(migSource.value.id, { to_node_id: migTargetId.value, count })
    migOpen.value = false
    await startJob(res?.job_id, '迁移')
  } catch (e) {
    toast.error(e.message || '迁移失败')
  } finally {
    migSubmitting.value = false
  }
}

// ===== 均衡（地区内按容量重新分配） =====
const balancing = ref(null)

const balance = async (r) => {
  balancing.value = r.id
  try {
    const plan = await adminApi.balanceRegion(r.id, { dry: true })
    const count =
      num(plan?.moved) ?? num(plan?.count) ?? (Array.isArray(plan?.plan) ? plan.plan.length : 0)
    if (!count) {
      toast.info('当前没有需要均衡的用户')
      return
    }
    if (!(await confirm({ title: '均衡用户', message: `计划迁移 ${count} 个用户，确定执行？` }))) return
    const res = await adminApi.balanceRegion(r.id, { dry: false, limit: count })
    await startJob(res?.job_id, '均衡')
  } catch (e) {
    toast.error(e.message || '均衡失败')
  } finally {
    balancing.value = null
  }
}

// ===== 老用户批量入组（升级出地区后 user_nodes 为空的老用户） =====
//
// 后端 POST /regions/backfill：{dry?, limit?}，dry 缺省 true。
// 流程：预览（dry=true）→ 确认 → 循环「真写一批、再预览一批」直到 remaining=0。
// 为什么每批都重新预览：candidates/remaining 是「调用那一刻」快照，边补边有新用户过期/被删，
// 只有重新预览才能知道还剩多少人。单批上限 500（后端上限 5000），这里固定 500 让进度条好读。
const BACKFILL_LIMIT = 500
const backfillOpen = ref(false)
const backfillDry = ref(null) // 最近一次预览结果
const backfillRunning = ref(false)
const backfillProgress = ref(null) // 执行中的累计 { done, assigned, total }
const backfillResult = ref(null) // 执行完的汇总

const openBackfill = async () => {
  backfillOpen.value = true
  backfillDry.value = null
  backfillResult.value = null
  backfillProgress.value = null
  await previewBackfill()
}

const previewBackfill = async () => {
  try {
    backfillDry.value = await adminApi.backfillRegions({ dry: true, limit: BACKFILL_LIMIT })
  } catch (e) {
    backfillDry.value = null
    toast.error(e.message || '预览失败（后端可能还没升级到支持批量入组的版本）')
  }
}

const backfillRemaining = computed(() => num(backfillDry.value?.remaining) ?? 0)
const backfillCandidateCount = computed(() => num(backfillDry.value?.candidates) ?? 0)

/** 真执行：循环到 remaining=0（或本批没进展，防死循环）。 */
const runBackfill = async () => {
  if (backfillRunning.value) return
  const ok = await confirm({
    title: '老用户批量入组',
    message: `将为 ${backfillCandidateCount.value} 个老用户按地区各补一条节点绑定，确定执行？`,
  })
  if (!ok) return

  backfillRunning.value = true
  const total = backfillCandidateCount.value
  const sum = { assigned: 0, usersDone: 0, usersSkipped: 0, byNode: {}, skipped: {} }
  backfillProgress.value = { done: 0, assigned: 0, total }
  try {
    let guard = 0
    while (guard++ < 200) {
      const res = await adminApi.backfillRegions({ dry: false, limit: BACKFILL_LIMIT })
      const wrote = num(res?.assigned) ?? 0
      const done = num(res?.users_done) ?? 0
      const skipped = num(res?.users_skipped) ?? 0
      const remaining = num(res?.remaining) ?? 0
      sum.assigned += wrote
      sum.usersDone += done
      sum.usersSkipped += skipped
      for (const n of res?.by_node ?? []) sum.byNode[n.node_id] = (sum.byNode[n.node_id] ?? 0) + (num(n.count) ?? 0)
      for (const s of res?.skipped ?? []) {
        const k = s.region_id
        if (!sum.skipped[k]) sum.skipped[k] = { region_name: s.region_name, reason: s.reason, count: 0 }
        sum.skipped[k].count += num(s.count) ?? 0
      }
      backfillProgress.value = { done: sum.usersDone + sum.usersSkipped, assigned: sum.assigned, total }
      // 本批一条绑定都没写成（例如所有地区都满/没容量）→ 再循环也是同样结果，停下并提示。
      // 注意不能用 done+skipped===0 判断：全被跳过的批次这两个数都 >0，但人还留在候选池里，
      // 会原样再选一遍 → 空转 200 轮。
      if (wrote === 0) break
      if (remaining === 0) break
    }
    // 用最后一次真写返回的 remaining 收尾 + 再预览一次让弹窗显示最新存量
    backfillResult.value = {
      assigned: sum.assigned,
      usersDone: sum.usersDone,
      usersSkipped: sum.usersSkipped,
      byNode: Object.entries(sum.byNode).map(([id, count]) => ({ node_id: Number(id), count })),
      skipped: Object.entries(sum.skipped).map(([id, v]) => ({ region_id: Number(id), ...v })),
    }
    await previewBackfill()
    await load()
  } catch (e) {
    toast.error(e.message || '批量入组失败')
  } finally {
    backfillRunning.value = false
    backfillProgress.value = null
  }
}

// ===== 设置归属 / 容量（未归属块与地区内节点共用）=====
// 未归属块和每个地区展开后的节点行都走这一个弹窗：改归属（含移出=裸机全量下发）+ 改容量。
// 以前只有未归属块有入口，节点一旦进了地区就改不了归属 / 容量、也移不出去。
//
// 组级下发模型：节点**不再单独选分发模式**，下发方式由「组」决定（裸机全量 / 默认组只发绑定+存量名单 /
// 严格组按套餐勾选）。所以这里只有「所属地区 + 容量」两项。
const assignOpen = ref(false)
const assignNode = ref(null)
const assignRegionId = ref(null)
const assignCapacity = ref('')
const assignSaving = ref(false)

const regionOptions = computed(() => [
  { value: null, label: '不设置（裸机：全量下发）' },
  ...regions.value.map((r) => ({ value: r.id, label: r.name })),
])

const openAssign = (n) => {
  assignNode.value = n
  // 直接取节点自己的归属，不再拿「当前展开的地区」兜底 —— 在展开某地区时点未归属节点的
  // 设置按钮，会被错误填成那个地区，一保存就把机器划进去了。
  assignRegionId.value = n.region_id ?? null
  assignCapacity.value = n.capacity == null ? '' : String(n.capacity)
  assignOpen.value = true
}

const saveAssign = async () => {
  const id = assignNode.value?.id
  if (!id) return
  const raw = String(assignCapacity.value).trim()
  let capacity = null
  if (raw !== '') {
    capacity = Number(raw)
    if (!Number.isInteger(capacity) || capacity <= 0) {
      toast.error('容量需为正整数，或留空 = 不限')
      return
    }
  }
  assignSaving.value = true
  try {
    // 归属直接取表单值（null = 移出地区 = 裸机全量下发）。下发方式由组决定，不再单独提交模式。
    await adminApi.setNodeRegion(id, assignRegionId.value)
    await adminApi.setNodeCapacity(id, capacity)
    toast.success('已保存')
    assignOpen.value = false
    await load()
  } catch (e) {
    toast.error(e.message || '保存失败')
  } finally {
    assignSaving.value = false
  }
}

// ===== 地区严格模式（regions.strict）=====
const strictSaving = ref(null)
// 有地区开了严格模式就在表格下方亮一行说明（开的时候才提示）
const hasStrictRegion = computed(() => regions.value.some((r) => !!r.strict))
const toggleStrict = async (r) => {
  const next = !r.strict
  strictSaving.value = r.id
  try {
    await adminApi.setRegionStrict(r.id, next)
    // 不就地改行：save 后 load() 拉回后端权威值，避免前端状态与后端不一致
    await load()
  } catch (e) {
    toast.error(e.message || '保存严格模式失败')
  } finally {
    strictSaving.value = null
  }
}

// 布局是 keep-alive：onMounted 已覆盖首屏，onActivated 只在「切回来」时刷新，
// 避免首挂载时 onMounted + onActivated 各拉一遍。
let firstActivate = true
onMounted(load)
onActivated(() => {
  if (firstActivate) {
    firstActivate = false
    return
  }
  load()
})
onBeforeUnmount(stopPoll)
</script>

<template>
  <div class="rg">
    <div class="rg-head">
      <h1 class="rg-title">地区与调度</h1>
      <div class="rg-head-actions">
        <Button variant="secondary" size="sm" :loading="loading" @click="load">
          <Icon name="refresh" :size="16" /> 刷新
        </Button>
        <Button variant="secondary" size="sm" @click="openBackfill">
          <Icon name="users" :size="16" /> 老用户批量入组
        </Button>
        <Button variant="primary" size="sm" @click="openCreate">
          <Icon name="plus" :size="16" /> 新建地区
        </Button>
      </div>
    </div>

    <!-- 容量告警：>=95% 红、>=85% 黄。counts 来自 /regions/alerts；接口没就绪时两条都不出 -->
    <div v-if="alertCounts.critical > 0" class="rg-alert rg-alert--critical" data-test="alert-critical">
      <Icon name="activity" :size="16" />
      <span>{{ alertCounts.critical }} 个节点/地区容量超过 95%，需要尽快扩容或把用户迁走</span>
    </div>
    <div v-if="alertCounts.warn > 0" class="rg-alert rg-alert--warn" data-test="alert-warn">
      <Icon name="activity" :size="16" />
      <span>{{ alertCounts.warn }} 个节点/地区容量超过 85%，建议提前扩一台</span>
    </div>

    <p class="rg-hint">
      地区把节点分组：用户建号时只在<strong>自己绑定的节点</strong>里分配。未设地区的节点按
      <strong>全量下发</strong>处理，一个地区都不建时行为与升级前完全一致。
    </p>

    <div class="rg-stats">
      <Card class="rg-stat">
        <p class="rg-stat-label">节点总数</p>
        <p class="rg-stat-value">{{ totalNodes }}</p>
      </Card>
      <Card class="rg-stat">
        <p class="rg-stat-label">剩余席位</p>
        <p class="rg-stat-value">{{ remainingSeats }}</p>
      </Card>
      <Card class="rg-stat">
        <p class="rg-stat-label">已绑用户</p>
        <p class="rg-stat-value">{{ boundUsers }}</p>
      </Card>
      <Card class="rg-stat">
        <p class="rg-stat-label">使用率</p>
        <p class="rg-stat-value">{{ totalUsage == null ? '—' : `${totalUsage}%` }}</p>
        <ProgressBar v-if="totalUsage != null" :percent="totalUsage" />
      </Card>
    </div>
    <!-- 口径说明：统一放四张卡下方一行，卡片内不再各自加小字（否则标题换行/数值上下不齐） -->
    <p class="rg-stats-caption">
      剩余席位按在线机器计算；另有 {{ unlimitedNodes }} 台不限容量机器。
    </p>

    <Card ::padding="false" class="rg-card">
      <div class="rg-table-wrap">
        <table class="rg-table">
          <thead>
            <tr>
              <th>地区</th>
              <th class="rg-col-strict">严格</th>
              <th>节点数</th>
              <th>端口</th>
              <th>已绑 / 容量</th>
              <th class="rg-col-usage">使用率</th>
              <th class="rg-col-act">操作</th>
            </tr>
          </thead>
          <tbody>
            <template v-for="r in regions" :key="r.id">
              <tr class="rg-row" @click="toggle(r)">
                <td>
                  <span class="rg-name">
                    <Icon :name="expandedId === r.id ? 'chevron-down' : 'chevron-right'" :size="16" />
                    {{ r.name }}
                  </span>
                </td>
                <td class="rg-col-strict" @click.stop>
                  <label
                    class="ch-switch"
                    :title="r.strict ? '严格：只输出该组的机器；未归组和全量的机器都不发' : '开启严格模式'"
                  >
                    <input
                      type="checkbox"
                      class="ch-switch-input"
                      :checked="!!r.strict"
                      :disabled="strictSaving === r.id"
                      :data-test="`strict-${r.id}`"
                      @change="toggleStrict(r)"
                    />
                    <span class="ch-switch-slider"></span>
                  </label>
                </td>
                <td class="mono">{{ r.node_count ?? 0 }}</td>
                <td class="mono">
                  <template v-if="portCountOf(r)">{{ portCountOf(r) }}</template>
                  <span v-else class="rg-muted">—</span>
                </td>
                <td class="mono">{{ r.capacity_used ?? 0 }} / {{ capText(r.capacity_total) }}</td>
                <td class="rg-col-usage">
                  <template v-if="pct(r.capacity_used, r.capacity_total) != null">
                    <ProgressBar
                      :percent="pct(r.capacity_used, r.capacity_total)"
                      :label="`${pct(r.capacity_used, r.capacity_total)}%`"
                    />
                  </template>
                  <span v-else class="rg-muted">—</span>
                </td>
                <td class="rg-col-act" @click.stop>
                  <div class="rg-actions">
                    <Button
                      variant="ghost"
                      size="sm"
                      title="均衡该地区的用户"
                      :loading="balancing === r.id"
                      @click="balance(r)"
                    >
                      <Icon name="traffic" :size="16" />
                    </Button>
                    <Button variant="ghost" size="sm" title="编辑地区" @click="openEdit(r)">
                      <Icon name="edit" :size="16" />
                    </Button>
                    <Button variant="ghost" size="sm" title="删除地区" @click="removeRegion(r)">
                      <Icon name="trash" :size="16" />
                    </Button>
                  </div>
                </td>
              </tr>

              <tr v-if="expandedId === r.id" class="rg-expand">
                <td colspan="7">
                  <div v-if="regionNodesLoading" class="rg-muted rg-loading">加载中…</div>
                  <table v-else class="rg-table rg-table--inner">
                    <thead>
                      <tr>
                        <th>节点</th>
                        <th>地址</th>
                        <th>驱动</th>
                        <th>状态</th>
                        <th>已绑 / 容量</th>
                        <th>建议容量</th>
                        <th class="rg-col-usage">使用率</th>
                        <th class="rg-col-act">采用</th>
                        <th>备注</th>
                        <th class="rg-col-act">操作</th>
                      </tr>
                    </thead>
                    <tbody>
                      <!-- 一个节点两行：节点本身 + 它的入站归属（#入站级分组） -->
                      <template v-for="n in regionNodes" :key="n.id">
                      <tr>
                        <td>{{ n.name }}</td>
                        <td class="mono">{{ n.host || '—' }}</td>
                        <td>{{ driverLabel(n.driver_type) }}</td>
                        <td>
                          <Badge :variant="statusVariant(n.status)" dot>{{ n.status || '未知' }}</Badge>
                        </td>
                        <td class="mono">{{ n.bound_users ?? 0 }} / {{ capText(n.capacity) }}</td>
                        <td class="rg-rec" :title="recReason(n)">
                          <template v-if="suggestOf(n)">
                            <span class="rg-rec-icon">{{ confIcon(n) }}</span>
                            <span class="mono">{{ suggestOf(n) }}</span>
                          </template>
                          <span v-else class="rg-muted">—</span>
                        </td>
                        <td class="rg-col-usage">
                          <template v-if="nodeUsage(n) != null">
                            <ProgressBar :percent="nodeUsage(n)" :label="`${nodeUsage(n)}%`" />
                          </template>
                          <span v-else class="rg-muted">—</span>
                        </td>
                        <td class="rg-col-act">
                          <Button
                            v-if="suggestOf(n)"
                            variant="secondary"
                            size="sm"
                            :loading="adoptingId === n.id"
                            @click="adopt(n)"
                          >采用</Button>
                          <span v-else class="rg-muted">—</span>
                        </td>
                        <td class="rg-muted">—</td>
                        <td class="rg-col-act">
                          <div class="rg-actions">
                            <Button variant="secondary" size="sm" @click="openAssign(n)">设置归属 / 容量</Button>
                            <Button variant="secondary" size="sm" @click="openMigrate(n)">迁移</Button>
                          </div>
                        </td>
                      </tr>
                      <!-- 入站归属（#入站级分组）：只读文本，编辑仍在「xray 入站」页 -->
                      <tr v-if="ownInbounds(n, r).length" class="rg-inbounds-row">
                        <td colspan="10">
                          <div class="rg-inbounds">
                            <span class="rg-inbounds-label">入站归属</span>
                            <span v-for="ib in ownInbounds(n, r)" :key="ib.id" class="rg-inbound-tag">
                              {{ ib.tag }}
                              <span class="rg-muted">（{{ inboundRegionText(ib) }}）</span>
                            </span>
                          </div>
                        </td>
                      </tr>
                      </template>
                      <tr v-if="!regionNodes.length && !regionPortsOf(r).length">
                        <td colspan="10" class="rg-empty">该地区暂无节点</td>
                      </tr>
                      <!-- 单独归到本组的端口（宿主机器不在本组）：按节点行同样式列出，每端口一行 -->
                      <tr v-for="pt in regionPortsOf(r)" :key="`p${pt.id}`" class="rg-port-row" data-test="region-port-row">
                        <td>{{ pt.node_name }} <span class="rg-muted">· 端口</span></td>
                        <td class="mono">:{{ pt.port }}</td>
                        <td>{{ pt.protocol }}</td>
                        <td>
                          <Badge :variant="pt.enabled ? 'success' : 'warning'" dot>{{ pt.enabled ? '启用' : '已停用' }}</Badge>
                        </td>
                        <td class="mono" :title="`该端口所在机器已绑 ${nodeBoundOf(pt.node_id)} 人`">{{ nodeBoundOf(pt.node_id) }} 人</td>
                        <td class="rg-muted">—</td>
                        <td class="rg-muted">—</td>
                        <td class="rg-muted">—</td>
                        <td>{{ pt.remark || pt.tag || '—' }}</td>
                        <td class="rg-muted">—</td>
                      </tr>
                    </tbody>
                  </table>
                </td>
              </tr>
            </template>

            <tr v-if="!regions.length">
              <td colspan="7" class="rg-empty">还没有地区。节点不设地区时按全量下发，行为和升级前一致。</td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-if="hasStrictRegion" class="rg-strict-hint" data-test="strict-hint">
        <strong>严格</strong>：只输出该组的机器；未归组和全量的机器都不发。
      </p>
    </Card>

    <Card ::padding="false" class="rg-card">
      <div class="rg-block-head">
        <h2 class="rg-block-title">未归属节点（全量下发）</h2>
        <span class="rg-muted">{{ unassignedNodes.length }} 台</span>
      </div>
      <div class="rg-table-wrap">
        <table class="rg-table">
          <thead>
            <tr>
              <th>节点</th>
              <th>地址</th>
              <th>驱动</th>
              <th>状态</th>
              <th>已绑 / 容量</th>
              <th>建议容量</th>
              <th class="rg-col-usage">使用率</th>
              <th class="rg-col-act">采用</th>
              <th class="rg-col-act">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="n in unassignedNodes" :key="n.id">
              <td>{{ n.name }}</td>
              <td class="mono">{{ n.host || '—' }}</td>
              <td>{{ driverLabel(n.driver_type) }}</td>
              <td><Badge :variant="statusVariant(n.status)" dot>{{ n.status || '未知' }}</Badge></td>
              <td class="mono">{{ n.bound_users ?? 0 }} / {{ capText(n.capacity) }}</td>
              <td class="rg-rec" :title="recReason(n)">
                <template v-if="suggestOf(n)">
                  <span class="rg-rec-icon">{{ confIcon(n) }}</span>
                  <span class="mono">{{ suggestOf(n) }}</span>
                </template>
                <span v-else class="rg-muted">—</span>
              </td>
              <td class="rg-col-usage">
                <template v-if="nodeUsage(n) != null">
                  <ProgressBar :percent="nodeUsage(n)" :label="`${nodeUsage(n)}%`" />
                </template>
                <span v-else class="rg-muted">—</span>
              </td>
              <td class="rg-col-act">
                <Button
                  v-if="suggestOf(n)"
                  variant="secondary"
                  size="sm"
                  :loading="adoptingId === n.id"
                  @click="adopt(n)"
                >采用</Button>
                <span v-else class="rg-muted">—</span>
              </td>
              <td class="rg-col-act">
                <div class="rg-actions">
                  <Button variant="secondary" size="sm" @click="openAssign(n)">设置归属 / 容量</Button>
                </div>
              </td>
            </tr>
            <tr v-if="!unassignedNodes.length">
              <td colspan="10" class="rg-empty">所有节点都已归属地区</td>
            </tr>
          </tbody>
        </table>
      </div>
    </Card>

    <!-- 新建 / 编辑地区 -->
    <Modal v-model="formOpen" :title="form.id ? '编辑地区' : '新建地区'" width="420px">
      <div class="rg-form">
        <label class="rg-field">
          <span>地区名</span>
          <Input v-model="form.name" placeholder="例如：香港" />
        </label>
        <label class="rg-field rg-field--sort">
          <span>排序（小的排前面）</span>
          <Input v-model="form.sort" type="number" step="1" mono placeholder="0" />
        </label>
      </div>
      <template #footer>
        <Button variant="secondary" size="sm" @click="formOpen = false">取消</Button>
        <Button variant="primary" size="sm" :loading="saving" @click="saveRegion">保存</Button>
      </template>
    </Modal>

    <!-- 迁移：选目标节点 + 数量 -->
    <Modal v-model="migOpen" :title="`迁移 · ${migSource?.name || ''}`" width="460px">
      <div class="rg-form">
        <p class="rg-muted">
          把该节点上的用户改绑到另一台节点（只改绑定关系，不动物理配置）。
        </p>
        <label class="rg-field">
          <span>目标节点</span>
          <Select v-model="migTargetId" :options="targetOptions" placeholder="选择目标节点" />
        </label>
        <label class="rg-field rg-field--sort">
          <span>迁移数量（留空 = 全部）</span>
          <Input v-model="migQty" type="number" min="0" step="1" mono placeholder="留空 = 全部" />
        </label>
      </div>
      <template #footer>
        <Button variant="secondary" size="sm" @click="migOpen = false">取消</Button>
        <Button variant="primary" size="sm" :loading="migSubmitting" @click="submitMigrate">确认迁移</Button>
      </template>
    </Modal>

    <!-- 设置归属 / 容量 -->
    <Modal v-model="assignOpen" :title="`设置归属 · ${assignNode?.name || ''}`" width="420px">
      <div class="rg-form">
        <label class="rg-field">
          <span>所属地区</span>
          <Select
            v-model="assignRegionId"
            :options="regionOptions"
            placeholder="不设置（裸机：全量下发）"
            data-test="region-select"
          />
        </label>
        <label class="rg-field rg-field--sort">
          <span>容量上限（留空 = 不限）</span>
          <Input v-model="assignCapacity" type="number" min="1" step="1" mono placeholder="留空 = 不限" />
        </label>
        <p class="rg-muted" data-test="capacity-hint">
          容量是比例权重：按 已绑/容量 决定分配优先级，不是先填满小容量节点。
        </p>
        <p class="rg-muted">
          下发方式由<strong>组</strong>决定，节点不再单独选模式：
          <strong>裸机</strong>（不设地区）所有人可见；
          <strong>默认组</strong>默认不下发，新用户购买后自动分配；
          <strong>严格组</strong>要套餐勾了才下发。
          改归属只影响这台节点以后接哪批新用户；老用户（含未绑定的）现有订阅不变。
        </p>
      </div>
      <template #footer>
        <Button variant="secondary" size="sm" @click="assignOpen = false">取消</Button>
        <Button variant="primary" size="sm" :loading="assignSaving" @click="saveAssign">保存</Button>
      </template>
    </Modal>

    <!-- 老用户批量入组：预览 → 确认 → 逐批执行到 remaining=0 -->
    <Modal v-model="backfillOpen" title="老用户批量入组" width="520px">
      <div class="rg-form" data-test="backfill-dialog">
        <p class="rg-muted">
          升级出地区后，之前的老用户没有任何节点绑定：容量统计是 0，均衡 / 迁移也搬不到他们。
          这里给「启用中、有套餐且未过期、一条绑定都没有」的用户，按地区各补一条绑定。
        </p>

        <template v-if="backfillDry">
          <p class="rg-job-line">
            待入组用户 <strong class="mono">{{ backfillCandidateCount }}</strong> 人
            · 本次预览将写入 <strong class="mono">{{ backfillDry.assigned ?? 0 }}</strong> 条绑定
            · 之后仍剩 <strong class="mono">{{ backfillRemaining }}</strong> 人
          </p>
          <p v-if="backfillDry.by_node?.length" class="rg-muted">
            节点分布：<span class="mono">{{ backfillDry.by_node.map((n) => `#${n.node_id}×${n.count}`).join('，') }}</span>
          </p>
          <p
            v-if="backfillDry.by_node?.length === 1 && (backfillDry.assigned ?? 0) > 1"
            class="rg-error"
            data-test="backfill-single-node"
          >
            提示：本批全部落到同一台节点。若该地区有多台节点，请先给其它节点设置「容量」（不限容量会被当成无限，永远选 id 最小的那台）。
          </p>
          <p v-if="backfillDry.skipped?.length" class="rg-error" data-test="backfill-skipped">
            暂不可入组：
            <span
              v-for="s in backfillDry.skipped"
              :key="s.region_id"
              class="mono"
            >{{ s.region_name }}（{{ s.count }} 人，{{ s.reason }}） </span>
          </p>
        </template>
        <p v-else class="rg-muted">正在获取预览…</p>

        <template v-if="backfillProgress">
          <ProgressBar
            :percent="backfillProgress.total > 0 ? Math.round((backfillProgress.done / backfillProgress.total) * 100) : 0"
            :label="`${backfillProgress.done} / ${backfillProgress.total}`"
          />
          <p class="rg-job-line mono">已写入 {{ backfillProgress.assigned }} 条绑定</p>
        </template>

        <template v-if="backfillResult">
          <p class="rg-job-line" data-test="backfill-result">
            本次共补 <strong class="mono">{{ backfillResult.usersDone }}</strong> 人
            （{{ backfillResult.assigned }} 条绑定）
            <template v-if="backfillResult.usersSkipped">
              · 暂不可入组 {{ backfillResult.usersSkipped }} 人
            </template>
          </p>
          <p v-if="backfillResult.byNode.length" class="rg-muted">
            节点分布：<span class="mono">{{ backfillResult.byNode.map((n) => `#${n.node_id}×${n.count}`).join('，') }}</span>
          </p>
          <p v-if="backfillResult.skipped.length" class="rg-muted">
            跳过：
            <span
              v-for="s in backfillResult.skipped"
              :key="s.region_id"
              class="mono"
            >{{ s.region_name }}（{{ s.count }} 人） </span>
          </p>
        </template>
      </div>
      <template #footer>
        <Button variant="secondary" size="sm" @click="backfillOpen = false">关闭</Button>
        <Button
          variant="primary"
          size="sm"
          :loading="backfillRunning"
          :disabled="!backfillDry || backfillCandidateCount === 0"
          data-test="backfill-run"
          @click="runBackfill"
        >
          {{ backfillDry && backfillCandidateCount === 0 ? '没有待入组用户' : '确认入组' }}
        </Button>
      </template>
    </Modal>

    <!-- 后台任务进度 -->
    <Modal v-model="jobOpen" :title="`${jobTitle}进度`" width="440px">
      <div class="rg-form">
        <p class="rg-muted">
          状态：{{ job?.status || '—' }}
          <template v-if="job?.started_at"> · 开始 {{ job.started_at }}</template>
        </p>
        <ProgressBar :percent="jobPercent" :label="`${jobPercent}%`" />
        <p class="rg-job-line mono">
          已完成 {{ job?.done ?? 0 }} / {{ job?.total ?? 0 }}
          <span v-if="job?.failed">· 失败 {{ job.failed }}</span>
        </p>
        <p v-if="job?.error" class="rg-error">{{ job.error }}</p>
      </div>
      <template #footer>
        <Button variant="secondary" size="sm" @click="jobOpen = false">关闭</Button>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
/* 页面根容器限宽：宽屏下表格不被拉满视口（同 NodeMultipliers） */
.rg {
  max-width: 1200px;
}
.rg-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: var(--space-4);
}
.rg-head-actions {
  display: flex;
  gap: var(--space-2);
}
.rg-title {
  margin: 0;
  font-size: var(--text-xl);
  font-weight: var(--font-bold);
}
.rg-hint {
  margin: 0 0 var(--space-4);
  color: var(--text-secondary);
  font-size: var(--text-sm);
}
.rg-stats {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: var(--space-4);
  margin-bottom: var(--space-2);
}
/* 四张卡统一口径说明：放在卡片下方一行，不塞进卡片内（避免标题换行、数值上下错位） */
.rg-stats-caption {
  margin: 0 0 var(--space-4);
  color: var(--text-muted);
  font-size: var(--text-xs);
  line-height: 1.5;
}
/* 容量告警条：红 = 已超 95%，黄 = 已超 85% */
.rg-alert {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin-bottom: var(--space-3);
  padding: var(--space-2) var(--space-3);
  border: 1px solid;
  border-radius: var(--radius-md);
  font-size: var(--text-sm);
}
.rg-alert--critical {
  background: var(--danger-muted);
  border-color: var(--danger);
  color: var(--danger);
}
.rg-alert--warn {
  background: var(--warning-muted);
  border-color: var(--warning);
  color: var(--warning);
}
/* 建议容量：图标 + 数字挤在一格里 */
.rg-rec {
  display: flex;
  align-items: center;
  gap: var(--space-1);
}
.rg-rec-icon {
  font-size: var(--text-xs);
}
.rg-stat-label {
  margin: 0 0 var(--space-1);
  color: var(--text-muted);
  font-size: var(--text-xs);
}
.rg-stat-value {
  margin: 0 0 var(--space-2);
  font-family: var(--font-mono);
  font-size: var(--text-lg);
  font-weight: var(--font-semibold);
}
.rg-card {
  margin-bottom: var(--space-4);
}
.rg-table-wrap {
  overflow-x: auto;
}
.rg-table {
  width: 100%;
  border-collapse: collapse;
  font-size: var(--text-sm);
}
.rg-table th,
.rg-table td {
  padding: var(--space-3) var(--space-4);
  text-align: left;
  vertical-align: middle;
  border-bottom: 1px solid var(--border-subtle);
  white-space: nowrap;
}
.rg-table th {
  color: var(--text-muted);
  font-weight: var(--font-medium);
  font-size: var(--text-xs);
}
.rg-table tbody tr:last-child td {
  border-bottom: none;
}
.rg-row {
  cursor: pointer;
}
.rg-row:hover {
  background: var(--bg-hover);
}
.rg-name {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
  font-weight: var(--font-medium);
}
.rg-col-usage {
  width: 200px;
}
/* 严格模式开关列：只放一个 ch-switch，窄一点 */
.rg-col-strict {
  width: 72px;
}
/* 有地区开了严格模式时的说明行（贴在地区表下方） */
.rg-strict-hint {
  margin: 0;
  padding: 0 var(--space-4) var(--space-4);
  color: var(--text-muted);
  font-size: var(--text-xs);
  line-height: 1.5;
}
.rg-col-act {
  text-align: right;
}
.rg-actions {
  display: flex;
  justify-content: flex-end;
  gap: var(--space-1);
}
/* 展开区：底色比表格深一档，视觉上归到所属地区行下面 */
.rg-expand > td {
  background: var(--bg-base);
  padding: var(--space-2) var(--space-4) var(--space-4);
}
.rg-table--inner th,
.rg-table--inner td {
  padding: var(--space-2) var(--space-3);
}
.rg-table--inner thead th {
  border-bottom: 1px solid var(--border-subtle);
}
.rg-loading {
  padding: var(--space-3) 0;
}
.rg-empty {
  text-align: center;
  color: var(--text-muted);
  padding: var(--space-6);
}
.rg-block-head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  padding: var(--space-4) var(--space-4) var(--space-2);
}
.rg-block-title {
  margin: 0;
  font-size: var(--text-base);
  font-weight: var(--font-semibold);
}
.rg-form {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}
.rg-field {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  font-size: var(--text-sm);
  color: var(--text-secondary);
}
.rg-field--sort {
  max-width: 220px;
}
/* 「只发组内」时地区必选：标签标红提示 */
.rg-field--required > span {
  color: var(--danger);
}
.rg-muted {
  color: var(--text-muted);
  font-size: var(--text-xs);
  margin: 0;
}
.rg-job-line {
  margin: 0;
  font-size: var(--text-sm);
  color: var(--text-secondary);
}
.rg-error {
  margin: 0;
  color: var(--danger);
  font-size: var(--text-sm);
}
.mono {
  font-family: var(--font-mono);
}
/* 入站归属（#入站级分组）：节点行下面的一段只读文本 */
.rg-inbounds {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: var(--space-2);
  font-size: var(--text-xs);
  color: var(--text-secondary);
}
.rg-inbounds-label {
  color: var(--text-tertiary);
}
.rg-inbound-tag {
  font-family: var(--font-mono);
}

@media (max-width: 900px) {
  .rg-stats {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
@media (max-width: 768px) {
  .rg-head {
    flex-direction: column;
    align-items: flex-start;
    gap: var(--space-2);
  }
}
</style>
