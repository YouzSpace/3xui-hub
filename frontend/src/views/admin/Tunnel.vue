<script setup>
/**
 * Admin 隧道（线路管理）—— 对齐 FLYX 的「隧道」页。
 *
 * 三个页面的分工（管理端导航里挨着放，文案要互相引导）：
 *   - 隧道（本页）：线路本身 —— 协议 / 引擎 / IP 偏好 / 流量倍率 / 排序；
 *   - 转发：挂在线路上的转发规则（落地地址 + 入口端口）；
 *   - 中转：三视角总览（链路流 / 按入口 / 按落地），做编排与诊断。
 *
 * 数据源：/admin-api/relay/tunnels 与 /admin-api/relay/forwards?tunnel_id=N
 * （后端见 server/internal/handler/admin/relay_domain.go）。
 *
 * 列表不分页：后端 RelayTunnelList 一次返回全量（一个面板通常只有几条线路），
 * 所以这里不用 usePagedList，筛选/排序都在前端做。
 */
import { ref, computed, onMounted, onActivated } from 'vue'

// embedded：作为「中转」页的 tab 内容渲染时，隐藏页面级标题与说明（只留操作按钮），
// 避免出现两层标题 —— 对齐 FLYX 的「一个标题 + 内嵌 tab」结构。
const props = defineProps({ embedded: { type: Boolean, default: false } })
import Card from '@/components/ui/Card.vue'
import Button from '@/components/ui/Button.vue'
import Badge from '@/components/ui/Badge.vue'
import Input from '@/components/ui/Input.vue'
import Select from '@/components/ui/Select.vue'
import Icon from '@/components/ui/Icon.vue'
import Skeleton from '@/components/ui/Skeleton.vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'
import { useConfirm } from '@/composables/useConfirm'
import { formatBytes } from '@/utils/format'
import TunnelFormModal from '@/components/admin/tunnel/TunnelFormModal.vue'
import TunnelDeleteModal from '@/components/admin/tunnel/TunnelDeleteModal.vue'
import TunnelForwardsPanel from '@/components/admin/tunnel/TunnelForwardsPanel.vue'
import {
  protocolLabel,
  protocolClass,
  engineLabel,
  ipPreferenceLabel,
  ratioText,
  probeTargetText,
  entryNodesText,
} from '@/components/admin/tunnel/display'

const toast = useToast()
const { confirm } = useConfirm()

const tunnels = ref([])
const loading = ref(false)
const loadError = ref('')
// 请求流水号：切页 / 重复刷新时只有最新一次响应允许落地
let seq = 0

const load = async () => {
  // keep-alive 首次挂载会同时触发 onMounted 与 onActivated：正在加载时不再重复发请求
  if (loading.value) return
  const ticket = ++seq
  loading.value = true
  loadError.value = ''
  try {
    const list = await adminApi.listTunnels()
    if (ticket !== seq) return
    tunnels.value = Array.isArray(list) ? list : []
  } catch (e) {
    if (ticket !== seq) return
    loadError.value = e?.message || '加载线路失败'
    tunnels.value = []
  } finally {
    if (ticket === seq) loading.value = false
  }
}

// ===== 筛选 / 排序（前端做，数据量小）=====
const search = ref('')
const statusFilter = ref('all')
const statusOptions = [
  { value: 'all', label: '全部状态' },
  { value: 'on', label: '已启用' },
  { value: 'off', label: '已停用' },
]

const filtered = computed(() => {
  const kw = search.value.trim().toLowerCase()
  return tunnels.value.filter((t) => {
    if (statusFilter.value === 'on' && t.status !== 1) return false
    if (statusFilter.value === 'off' && t.status === 1) return false
    if (!kw) return true
    const hay = [t.name, protocolLabel(t.protocol), engineLabel(t.engine), ipPreferenceLabel(t.ip_preference)]
      .join(' ')
      .toLowerCase()
    return hay.includes(kw)
  })
})

// ===== 展开看规则 =====
const expandedId = ref(null)
const toggleExpand = (t) => {
  expandedId.value = expandedId.value === t.id ? null : t.id
}

// ===== 新建 / 编辑 =====
const formOpen = ref(false)
const editing = ref(null)
const saving = ref(false)

const openCreate = () => {
  editing.value = null
  formOpen.value = true
}
const openEdit = (t) => {
  editing.value = t
  formOpen.value = true
}

const save = async (payload) => {
  if (saving.value) return
  saving.value = true
  try {
    if (editing.value) {
      await adminApi.updateTunnel(editing.value.id, payload)
      toast.success('线路已保存')
    } else {
      await adminApi.createTunnel(payload)
      toast.success('线路已创建')
    }
    formOpen.value = false
    await load()
  } catch (e) {
    // 后端查重 / 校验失败的原话（如「线路名称已存在」）必须原样给管理员
    toast.error(e?.message || '保存失败')
  } finally {
    saving.value = false
  }
}

// ===== 启用 / 停用 =====
// 乐观回写 + 失败回滚：开关点下去要立刻有反馈，但接口失败不能让界面停在一个假状态。
const statusBusy = ref([])
const isStatusBusy = (t) => statusBusy.value.includes(t.id)
const setStatusBusy = (id, on) => {
  statusBusy.value = on ? [...new Set([...statusBusy.value, id])] : statusBusy.value.filter((x) => x !== id)
}

const toggleStatus = async (t) => {
  if (isStatusBusy(t)) return
  const next = t.status === 1 ? 0 : 1
  const prev = t.status
  t.status = next
  setStatusBusy(t.id, true)
  try {
    await adminApi.updateTunnel(t.id, { status: next })
    toast.success(next === 1 ? `已启用「${t.name}」` : `已停用「${t.name}」`)
  } catch (e) {
    t.status = prev
    toast.error(e?.message || '状态切换失败')
  } finally {
    setStatusBusy(t.id, false)
  }
}

// ===== 删除 =====
const deleteOpen = ref(false)
const deleting = ref(false)
const target = ref(null)

const askDelete = (t) => {
  target.value = t
  deleteOpen.value = true
}

const confirmDelete = async () => {
  if (!target.value || deleting.value) return
  deleting.value = true
  try {
    await adminApi.deleteTunnel(target.value.id)
    if (expandedId.value === target.value.id) expandedId.value = null
    toast.success(`已删除「${target.value.name}」`)
    deleteOpen.value = false
    await load()
  } catch (e) {
    toast.error(e?.message || '删除失败')
  } finally {
    deleting.value = false
  }
}

// 布局是 keep-alive：从转发页改完规则切回来，列表的规则数 / 入口节点要跟着新；
// 展开区由 TunnelForwardsPanel 自己按 tunnelId 重拉。
onMounted(load)
onActivated(load)

// ===== 展示辅助 =====
const probeText = (t) => probeTargetText(t.probe_target_host, t.probe_target_port)
const flowText = (t) => `↑ ${formatBytes(t.out_flow || 0)} / ↓ ${formatBytes(t.in_flow || 0)}`
</script>

<template>
  <div class="tn">
    <div class="tn-head">
      <div>
        <h1 v-if="!props.embedded" class="tn-title">隧道</h1>
        <p v-if="!props.embedded" class="tn-lead">
          线路本身：在这里配置协议、引擎和流量倍率；转发规则在「规则」tab
          挂到线路上，链路总览见「线路」tab。
        </p>
      </div>
      <Button variant="primary" size="sm" data-test="tunnel-create" @click="openCreate">
        <Icon name="plus" :size="16" /> 新建线路
      </Button>
    </div>

    <div class="tn-toolbar">
      <Input v-model="search" placeholder="搜索线路名称 / 协议 / 引擎" size="sm" class="tn-search" />
      <Select v-model="statusFilter" :options="statusOptions" size="sm" wrapper-class="tn-filter" aria-label="按状态筛选" />
      <span class="tn-count">共 {{ filtered.length }} 条</span>
    </div>

    <Card :padding="false">
      <div class="tn-table-wrap">
        <table class="ch-table">
          <thead>
            <tr>
              <th class="tn-col-name">名称</th>
              <th>协议</th>
              <th>引擎</th>
              <th>IP 偏好</th>
              <th>规则数</th>
              <th>入口节点</th>
              <th>上行 / 下行</th>
              <th>流量倍率</th>
              <th>状态</th>
              <th class="tn-col-act">操作</th>
            </tr>
          </thead>
          <tbody>
            <template v-for="t in filtered" :key="t.id">
              <tr class="tn-row" data-test="tunnel-row" @click="toggleExpand(t)">
                <td class="tn-col-name">
                  <span class="tn-name">
                    <Icon :name="expandedId === t.id ? 'chevron-down' : 'chevron-right'" :size="16" />
                    {{ t.name }}
                  </span>
                  <span v-if="probeText(t)" class="tn-sub">探测 {{ probeText(t) }}</span>
                </td>
                <td>
                  <span class="tn-proto" :class="protocolClass(t.protocol)">{{ protocolLabel(t.protocol) }}</span>
                </td>
                <td>{{ engineLabel(t.engine) }}</td>
                <td>{{ ipPreferenceLabel(t.ip_preference) }}</td>
                <td class="mono">{{ t.forward_count ?? 0 }}</td>
                <td class="tn-entry-cell" :title="entryNodesText(t.entry_names, t.entry_nodes)">
                  {{ entryNodesText(t.entry_names, t.entry_nodes) || '—' }}
                </td>
                <td class="mono tn-flow-cell">{{ flowText(t) }}</td>
                <td class="mono">{{ ratioText(t.traffic_ratio) }}</td>
                <td @click.stop>
                  <label class="ch-switch" :title="t.status === 1 ? '点击停用' : '点击启用'">
                    <input
                      type="checkbox"
                      class="ch-switch-input"
                      :checked="t.status === 1"
                      :disabled="isStatusBusy(t)"
                      :data-test="`tunnel-status-toggle-${t.id}`"
                      @change="toggleStatus(t)"
                    />
                    <span class="ch-switch-slider"></span>
                  </label>
                </td>
                <td class="tn-col-act" @click.stop>
                  <div class="ch-actions">
                    <Button variant="ghost" size="sm" title="编辑线路" data-test="tunnel-edit" @click="openEdit(t)">
                      <Icon name="edit" :size="16" />
                    </Button>
                    <Button variant="ghost" size="sm" title="删除线路" data-test="tunnel-delete" @click="askDelete(t)">
                      <Icon name="trash" :size="16" />
                    </Button>
                  </div>
                </td>
              </tr>

              <tr v-if="expandedId === t.id" class="tn-expand">
                <td colspan="10">
                  <TunnelForwardsPanel :tunnel-id="t.id" />
                </td>
              </tr>
            </template>

            <tr v-if="loadError">
              <td colspan="10" class="ch-empty">
                加载失败：{{ loadError }}
                <Button variant="secondary" size="sm" @click="load">重试</Button>
              </td>
            </tr>
            <tr v-else-if="!filtered.length">
              <td colspan="10" class="ch-empty">
                <Skeleton v-if="loading" :rows="4" height="32px" />
                <template v-else-if="tunnels.length">没有符合筛选条件的线路</template>
                <template v-else>
                  还没有线路。先建一条线路，再到「转发」页添加挂在线路上的规则。
                </template>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </Card>

    <TunnelFormModal
      v-model="formOpen"
      :tunnel="editing"
      :saving="saving"
      @submit="save"
    />
    <TunnelDeleteModal
      v-model="deleteOpen"
      :tunnel="target"
      :deleting="deleting"
      @confirm="confirmDelete"
    />
  </div>
</template>

<style scoped src="@/assets/styles/pages/admin/Tunnel.css"></style>
