<script setup>
/**
 * 转发：转发规则列表（落地目标 + 入口端口），对齐 FLYX 的「转发」页。
 * 数据源：/admin-api/relay/forwards（后端见 handler/admin/relay_domain.go）。
 *
 * 三层模型：线路（Tunnel）→ 转发规则（Forward）→ 入口端口（ForwardPort）。
 * 本页只管第二、三层：
 *   - 列表 / 搜索 / 三维筛选（线路 / 状态 / 节点）
 *   - 新建 / 编辑（入口端口在弹窗里整体编辑 —— 后端 PUT 带 ports = 整体替换）
 *   - 单条启停、删除（二次确认）、多选批量启停 / 删除（后端没有批量接口，串行循环）
 *   - 导入 / 导出（JSON，导入格式对齐 FLYX 的 import-format.ts）
 *
 * 已知的后端缺口（不在本页自行补）：
 *   - 没有「实时连接数」接口，列表的连接数列展示的是配置上限（总 / 单 IP），
 *     列头 title 里写明；
 *   - 没有限速档位（speed_id / ip_speed_id）的查询接口，弹窗里不做设置。
 */
import { ref, computed, onMounted } from 'vue'

// embedded：作为「中转」页的 tab 内容渲染时，隐藏页面级标题与说明。
const props = defineProps({ embedded: { type: Boolean, default: false } })
import Card from '@/components/ui/Card.vue'
import Button from '@/components/ui/Button.vue'
import Icon from '@/components/ui/Icon.vue'
import Input from '@/components/ui/Input.vue'
import Select from '@/components/ui/Select.vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'
import { useConfirm } from '@/composables/useConfirm'
import ForwardFormModal from '@/components/admin/forward/ForwardFormModal.vue'
import ForwardImportExportModal from '@/components/admin/forward/ForwardImportExportModal.vue'
import ForwardTable from '@/components/admin/forward/ForwardTable.vue'
import {
  STATUS_OPTIONS,
  statusOf,
  validateForwardForm,
  buildForwardPayload,
  matchesForwardQuery,
  parseImportData,
  buildPortsFromImport,
} from '@/components/admin/forward/forwardModel'
import { portsSummary } from '@/components/admin/forward/forwardDisplay'

const toast = useToast()
const { confirm } = useConfirm()

/* ── 数据 ─────────────────────────────────────────────────────── */

const rows = ref([])
const tunnels = ref([])
const nodes = ref([])
const loading = ref(true)
const loadError = ref('')

const nodeNameOf = (id) => {
  const hit = nodes.value.find((n) => Number(n.id) === Number(id))
  return hit?.name || `#${id}`
}

const load = async () => {
  loading.value = true
  loadError.value = ''
  try {
    const [forwardRes, tunnelRes, nodeRes] = await Promise.all([
      adminApi.listRelayForwards(),
      adminApi.listRelayTunnels(),
      adminApi.listNodes({ all: 1 }),
    ])
    rows.value = Array.isArray(forwardRes) ? forwardRes : []
    tunnels.value = Array.isArray(tunnelRes) ? tunnelRes : []
    nodes.value = Array.isArray(nodeRes) ? nodeRes : []
    // 勾选里已经不存在的规则要摘掉，避免批量操作打不存在的 id
    const alive = new Set(rows.value.map((f) => f.id))
    selectedIds.value = selectedIds.value.filter((id) => alive.has(id))
  } catch (e) {
    rows.value = []
    loadError.value = e.message || '加载失败'
  } finally {
    loading.value = false
  }
}

onMounted(load)

/* ── 筛选 / 搜索 ───────────────────────────────────────────────── */

const search = ref('')
const tunnelFilter = ref('all')
const statusFilter = ref('all')
const nodeFilter = ref('all')

const tunnelFilterOptions = computed(() => [
  { label: '全部线路', value: 'all' },
  ...tunnels.value.map((t) => ({ label: t.name, value: Number(t.id) })),
])
const nodeFilterOptions = computed(() => [
  { label: '全部节点', value: 'all' },
  ...nodes.value.map((n) => ({ label: n.name || `#${n.id}`, value: Number(n.id) })),
])

const filtered = computed(() =>
  rows.value.filter((f) => {
    if (tunnelFilter.value !== 'all' && Number(f.tunnel_id) !== Number(tunnelFilter.value)) return false
    if (statusFilter.value !== 'all' && statusOf(f).key !== statusFilter.value) return false
    if (nodeFilter.value !== 'all' && !(f.ports || []).some((p) => Number(p.node_id) === Number(nodeFilter.value))) {
      return false
    }
    return matchesForwardQuery(f, search.value)
  }),
)

const hasFilters = computed(
  () =>
    !!search.value.trim() ||
    tunnelFilter.value !== 'all' ||
    statusFilter.value !== 'all' ||
    nodeFilter.value !== 'all',
)

const resetFilters = () => {
  search.value = ''
  tunnelFilter.value = 'all'
  statusFilter.value = 'all'
  nodeFilter.value = 'all'
}

/* ── 勾选 / 批量 ───────────────────────────────────────────────── */

const selectedIds = ref([])
const batchBusy = ref(false)

const toggleRow = (id) => {
  selectedIds.value = selectedIds.value.includes(id)
    ? selectedIds.value.filter((x) => x !== id)
    : [...selectedIds.value, id]
}

const allVisibleSelected = computed(
  () => filtered.value.length > 0 && filtered.value.every((f) => selectedIds.value.includes(f.id)),
)
const toggleSelectAll = () => {
  if (allVisibleSelected.value) {
    const visible = new Set(filtered.value.map((f) => f.id))
    selectedIds.value = selectedIds.value.filter((id) => !visible.has(id))
  } else {
    selectedIds.value = [...new Set([...selectedIds.value, ...filtered.value.map((f) => f.id)])]
  }
}

const selectedRows = computed(() => rows.value.filter((f) => selectedIds.value.includes(f.id)))
const selectedCount = computed(() => selectedRows.value.length)

/** 批量启停：后端没有批量接口，串行逐条 PUT（避免并发写同一批记录）。 */
const setEnabledSelected = async (enabled) => {
  const picked = selectedRows.value
  if (!picked.length) return
  batchBusy.value = true
  let done = 0
  let failed = 0
  for (const f of picked) {
    try {
      await adminApi.updateRelayForward(f.id, { status: enabled ? 1 : 0 })
      done += 1
    } catch {
      failed += 1
    }
  }
  batchBusy.value = false
  if (failed) toast.error(`已${enabled ? '启用' : '停用'} ${done} 条，${failed} 条失败`)
  else toast.success(`已${enabled ? '启用' : '停用'} ${done} 条规则`)
  selectedIds.value = []
  await load()
}

const removeSelected = async () => {
  const picked = selectedRows.value
  if (!picked.length) return
  const preview = picked.slice(0, 6).map((f) => `${f.name}（${f.remote_addr}）`).join('\n')
  const more = picked.length > 6 ? `\n… 等 ${picked.length} 条` : ''
  const ok = await confirm({
    title: '批量删除规则',
    message: `确定删除选中的 ${picked.length} 条转发规则？\n${preview}${more}\n删除后入口端口的监听会一并移除，不可恢复。`,
    confirmText: '删除',
    danger: true,
  })
  if (!ok) return

  batchBusy.value = true
  let done = 0
  let failed = 0
  for (const f of picked) {
    try {
      await adminApi.deleteRelayForward(f.id)
      done += 1
    } catch {
      failed += 1
    }
  }
  batchBusy.value = false
  if (failed) toast.error(`已删除 ${done} 条，${failed} 条失败（可能已被别处删除）`)
  else toast.success(`已删除 ${done} 条规则`)
  selectedIds.value = []
  await load()
}

/* ── 单条：启停 / 删除 ────────────────────────────────────────── */

const togglingId = ref(null)

const toggleStatus = async (f) => {
  togglingId.value = f.id
  try {
    const next = Number(f.status) === 1 ? 0 : 1
    await adminApi.updateRelayForward(f.id, { status: next })
    toast.success(next === 1 ? '已启用' : '已停用')
    await load()
  } catch (e) {
    toast.error(e.message || '操作失败')
  } finally {
    togglingId.value = null
  }
}

const pendingDeleteId = ref(null)

const removeOne = async (f) => {
  const ok = await confirm({
    title: '删除转发规则',
    message: `确定删除「${f.name}」\n${f.remote_addr} → ${portsSummary(f.ports, nodeNameOf)}\n删除后不可恢复。`,
    confirmText: '删除',
    danger: true,
  })
  if (!ok) return
  pendingDeleteId.value = f.id
  try {
    await adminApi.deleteRelayForward(f.id)
    toast.success('已删除')
    selectedIds.value = selectedIds.value.filter((id) => id !== f.id)
    await load()
  } catch (e) {
    toast.error(e.message || '删除失败')
  } finally {
    pendingDeleteId.value = null
  }
}

/* ── 新建 / 编辑 ─────────────────────────────────────────────── */

const modalOpen = ref(false)
const editing = ref(false)
const editingId = ref(null)
const saving = ref(false)
const formErrors = ref({})

const blankForm = () => ({
  name: '',
  tunnel_id: tunnelFilter.value !== 'all' ? tunnelFilter.value : (tunnels.value[0]?.id ?? null),
  remote_addr: '',
  strategy: 'fifo',
  status: 1,
  max_conn: 0,
  ip_max_conn: 0,
  proxy_protocol: 0,
  proxy_protocol_receive: 0,
  proxy_protocol_send: 0,
  ports: [],
})

const form = ref(blankForm())

const openCreate = () => {
  editing.value = false
  editingId.value = null
  formErrors.value = {}
  form.value = blankForm()
  modalOpen.value = true
}

const openEdit = (f) => {
  editing.value = true
  editingId.value = f.id
  formErrors.value = {}
  form.value = {
    name: f.name || '',
    tunnel_id: Number(f.tunnel_id) || null,
    remote_addr: f.remote_addr || '',
    strategy: f.strategy || 'fifo',
    status: Number(f.status) === 0 ? 0 : 1,
    max_conn: Number(f.max_conn) || 0,
    ip_max_conn: Number(f.ip_max_conn) || 0,
    proxy_protocol: Number(f.proxy_protocol) || 0,
    proxy_protocol_receive: Number(f.proxy_protocol_receive) || 0,
    proxy_protocol_send: Number(f.proxy_protocol_send) || 0,
    ports: (f.ports || []).map((p) => ({
      node_id: Number(p.node_id) || 0,
      port: String(p.port ?? ''),
      in_ip: p.in_ip || '',
    })),
  }
  modalOpen.value = true
}

const setForm = (next) => { form.value = next }

const submitForm = async () => {
  const errors = validateForwardForm(form.value)
  formErrors.value = errors
  if (Object.keys(errors).length) return

  saving.value = true
  try {
    const payload = buildForwardPayload(form.value)
    if (editing.value && editingId.value) {
      await adminApi.updateRelayForward(editingId.value, payload)
      toast.success('已保存')
    } else {
      await adminApi.createRelayForward(payload)
      toast.success('已创建')
    }
    modalOpen.value = false
    await load()
  } catch (e) {
    // 后端错误（同节点端口重复 / 线路不存在等）直接展示 msg
    toast.error(e.message || '保存失败')
  } finally {
    saving.value = false
  }
}

/* ── 导入 / 导出 ─────────────────────────────────────────────── */

const ieOpen = ref(false)
const importing = ref(false)
const importResults = ref([])

const openImportExport = () => {
  importResults.value = []
  ieOpen.value = true
}

const runImport = async ({ text, tunnelId, nodeIds }) => {
  const items = parseImportData(text)
  if (!items.length) {
    toast.error('没有解析到可导入的条目')
    return
  }

  importing.value = true
  importResults.value = []
  let ok = 0
  for (const item of items) {
    if (item.error) {
      importResults.value = [...importResults.value, { line: item.line, success: false, message: item.error }]
      continue
    }
    const data = item.data
    const targetTunnel = Number(tunnelId) || data.tunnel_id || null
    if (!targetTunnel) {
      importResults.value = [
        ...importResults.value,
        { line: item.line, success: false, message: '没有指定所属线路（条目里无 tunnel_id，且未选择导入线路）' },
      ]
      continue
    }
    const ports = buildPortsFromImport(data, nodeIds)
    try {
      await adminApi.createRelayForward({
        tunnel_id: targetTunnel,
        name: data.name,
        remote_addr: data.dest[0],
        strategy: data.strategy,
        status: data.status,
        max_conn: data.max_conn,
        ip_max_conn: data.ip_max_conn,
        ports,
      })
      ok += 1
      importResults.value = [...importResults.value, { line: item.line, success: true, name: data.name, message: '创建成功' }]
    } catch (e) {
      importResults.value = [
        ...importResults.value,
        { line: item.line, success: false, name: data.name, message: e.message || '创建失败' },
      ]
    }
  }
  importing.value = false
  if (ok) toast.success(`已导入 ${ok} 条规则`)
  await load()
}

const tableRows = computed(() => filtered.value)
</script>

<template>
  <div class="fw">
    <div class="fw-head">
      <div>
        <h1 v-if="!props.embedded" class="ch-page-title">转发</h1>
        <p v-if="!props.embedded" class="ch-desc">把入口端口的流量经线路转发到落地地址；入口端口挂在具体节点上。</p>
      </div>
      <div class="fw-head-actions">
        <Button variant="ghost" size="sm" :loading="loading" @click="load">
          <Icon name="refresh" :size="16" /> 刷新
        </Button>
        <Button variant="secondary" size="sm" @click="openImportExport">导入 / 导出</Button>
        <Button variant="primary" size="sm" :disabled="!tunnels.length" @click="openCreate">
          <Icon name="plus" :size="16" /> 新建规则
        </Button>
      </div>
    </div>

    <p v-if="loadError" class="fw-warn">{{ loadError }}</p>
    <p v-else-if="!loading && !tunnels.length" class="fw-warn">
      还没有中转线路，请先到「隧道」页新建一条，再回来添加转发规则。
    </p>

    <Card class="fw-toolbar-card">
      <div class="fw-toolbar">
        <div class="fw-search">
          <Icon name="search" :size="16" />
          <Input v-model="search" placeholder="搜索名称、落地地址、端口" size="sm" />
        </div>
        <div class="fw-filters">
          <Select v-model="tunnelFilter" :options="tunnelFilterOptions" size="sm" wrapper-class="fw-filter" aria-label="按线路筛选" />
          <Select v-model="statusFilter" :options="STATUS_OPTIONS" size="sm" wrapper-class="fw-filter" aria-label="按状态筛选" />
          <Select v-model="nodeFilter" :options="nodeFilterOptions" size="sm" wrapper-class="fw-filter" aria-label="按节点筛选" />
          <Button v-if="hasFilters" variant="ghost" size="sm" @click="resetFilters">清除筛选</Button>
        </div>
      </div>
    </Card>

    <div v-if="selectedCount" class="fw-bulkbar">
      <span class="fw-bulk-count">{{ selectedCount }} 条已选</span>
      <div class="fw-bulk-actions">
        <Button variant="secondary" size="sm" :disabled="batchBusy" @click="setEnabledSelected(true)">启用</Button>
        <Button variant="secondary" size="sm" :disabled="batchBusy" @click="setEnabledSelected(false)">停用</Button>
        <Button variant="danger" size="sm" :loading="batchBusy" @click="removeSelected">
          <Icon name="trash" :size="14" /> 删除选中
        </Button>
      </div>
    </div>

    <Card :padding="false">
      <ForwardTable
        :rows="tableRows"
        :has-any-rows="rows.length > 0"
        :selected-ids="selectedIds"
        :all-visible-selected="allVisibleSelected"
        :toggling-id="togglingId"
        :pending-delete-id="pendingDeleteId"
        :loading="loading"
        :load-error="loadError"
        :node-name-of="nodeNameOf"
        @toggle-row="toggleRow"
        @toggle-all="toggleSelectAll"
        @toggle-status="toggleStatus"
        @edit="openEdit"
        @remove="removeOne"
      />
    </Card>

    <ForwardFormModal
      v-model="modalOpen"
      :editing="editing"
      :form="form"
      :errors="formErrors"
      :saving="saving"
      :tunnels="tunnels"
      :nodes="nodes"
      @update:form="setForm"
      @submit="submitForm"
    />

    <ForwardImportExportModal
      v-model="ieOpen"
      :rows="tableRows"
      :tunnels="tunnels"
      :nodes="nodes"
      :importing="importing"
      :import-results="importResults"
      @import="runImport"
    />
  </div>
</template>

<style scoped src="@/assets/styles/pages/admin/Forward.css"></style>
