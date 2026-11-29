<script setup>
/**
 * ServerDetailModal.vue — 服务器详情弹窗（对齐 FLYX 服务器详情：属性区 + 10 个操作）。
 *
 * 纯展示组件：自己不发请求、不弹 toast。按钮是否可用由 props 推导（不可用的写明原因），
 * 真正落库的动作通过 action 事件交回页面（Nodes.vue）执行。
 * 「监控 / 安装命令」两个按钮只切换本弹窗的 tab：数据已在详情快照里，无需再请求。
 */
import { computed, ref, watch } from 'vue'
import Modal from '@/components/ui/Modal.vue'
import Button from '@/components/ui/Button.vue'
import Badge from '@/components/ui/Badge.vue'
import Icon from '@/components/ui/Icon.vue'
import CopyButton from '@/components/ui/CopyButton.vue'
import { formatBytes, formatSpeed, relativeTime } from '@/utils/format'

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  // 列表行（先展示它，详情接口回来后再用 detail 覆盖）
  node: { type: Object, default: null },
  // GET /admin-api/nodes/:node 的 full 快照（含密钥 / 安装命令 / agent 指标）
  detail: { type: Object, default: null },
  loading: { type: Boolean, default: false },
  // 本月流量（父组件从 monitor/summary 取的 { up, down, total }；取不到为 null）
  month: { type: Object, default: null },
  // 地区 / 绑定容量的展示文案（字典与兜底逻辑在页面层，这里只负责排版）
  regionText: { type: String, default: '—' },
  bindingText: { type: String, default: '—' },
  sourceText: { type: String, default: '—' },
})

const emit = defineEmits(['update:modelValue', 'action', 'refresh'])

/** 当前展示的 tab：概览 / 监控 / 安装命令。 */
const tab = ref('overview')
watch(
  () => props.modelValue,
  (open) => {
    if (open) tab.value = 'overview'
  },
)

/** 详情优先，没拉到就用列表行（字段少一些，但不至于空窗）。 */
const src = computed(() => props.detail || props.node || {})
const isXray = computed(() => (props.node?.driver_type || src.value.driver_type) === 'xray')
const online = computed(() => src.value.status === 'online')

/** IP 行：IPv4/域名 + 可选 IPv6 入口地址，两个都空才显示「—」。 */
const ipText = computed(() => {
  const parts = [src.value.host, src.value.host_v6].map((v) => (v || '').trim()).filter(Boolean)
  return parts.length ? parts.join(' / ') : '—'
})

/** 版本：xray 节点看内核版本 + agent 版本；面板节点看 driver_version。 */
const versionText = computed(() => {
  if (!isXray.value) return src.value.driver_version || src.value.version || '—'
  const kernel = src.value.xray_version || '未上报'
  const agent = src.value.agent_version || '未上报'
  return `内核 ${kernel} · agent ${agent}`
})

/** 心跳 / 最近检测时间：xray 是 agent 心跳，面板节点是健康检查。 */
const heartbeatText = computed(() => {
  const at = src.value.last_check_at
  if (!at) return '—'
  return relativeTime(at)
})

const monthText = computed(() => {
  const m = props.month
  if (!m) return '—'
  const total = Number(m.total ?? (Number(m.up) || 0) + (Number(m.down) || 0))
  if (!Number.isFinite(total) || total < 0) return '—'
  return formatBytes(total)
})

/** 属性区每一行（顺序对齐 FLYX：IP → 版本 → 续费 → 运行信息）。 */
const rows = computed(() => [
  { key: 'ip', label: 'IP', value: ipText.value },
  { key: 'version', label: '版本', value: versionText.value },
  // 后端 nodes 表还没有到期/价格字段：不编日期，明写待接入
  { key: 'renewal', label: '续费', value: '到期时间：后端待接入' },
  { key: 'source', label: '配置来源', value: props.sourceText },
  { key: 'traffic', label: '本月流量', value: monthText.value },
  { key: 'heartbeat', label: isXray.value ? '心跳' : '最近检测', value: heartbeatText.value },
])

/** 10 个操作（顺序对齐 FLYX 详情）。 */
const ACTIONS = [
  { key: 'monitor', label: '监控', icon: 'activity' },
  { key: 'install', label: '安装命令', icon: 'copy' },
  { key: 'tune', label: '调优', icon: 'settings' },
  { key: 'port-mux', label: '443 端口复用', icon: 'layers' },
  { key: 'edit', label: '编辑', icon: 'edit' },
  { key: 'billing', label: '价格与到期', icon: 'payment' },
  { key: 'test', label: '测试点', icon: 'globe' },
  { key: 'upgrade', label: '升级', icon: 'package' },
  { key: 'rollback', label: '回退', icon: 'refresh' },
  { key: 'delete', label: '删除', icon: 'trash', danger: true },
]

/**
 * 每个操作的不可用原因（空串 = 可用）。
 * 不可用的按钮不置 disabled 属性（原生 disabled 在部分浏览器不弹 title），
 * 改成 aria-disabled + 点击拦截，保证「为什么不能点」一定看得到。
 */
const reasons = computed(() => {
  const d = src.value
  const xray = isXray.value
  const live = online.value
  const upgradeReason = !xray
    ? '仅 xray 裸内核节点有 agent 可升级'
    : d.agent_upgrade_pending
      ? '已下发升级指令，等待服务器取走执行'
      : d.agent_latest && d.agent_version === d.agent_latest
        ? `已是最新版本（${d.agent_latest}）`
        : ''
  return {
    'port-mux': '后端待接入：服务器还没有 443 端口复用接口',
    rollback: '后端待接入：服务器还没有版本回退接口',
    install: xray ? '' : '3x-ui 面板节点没有安装命令（入站在面板里手工配置）',
    tune: !xray ? '仅 xray 裸内核节点支持系统调优' : live ? '' : '服务器离线，无法下发调优指令',
    upgrade: upgradeReason,
  }
})

const reasonOf = (key) => reasons.value[key] || ''
const disabled = (key) => Boolean(reasonOf(key))

const onAction = (key) => {
  if (disabled(key)) return
  // 监控 / 安装命令数据都在详情快照里，直接切 tab，不必回页面
  if (key === 'monitor') {
    tab.value = 'monitor'
    return
  }
  if (key === 'install') {
    tab.value = 'install'
    return
  }
  emit('action', key)
}

/** 监控 tab 的实时指标（xray 来自 agent 心跳，面板节点只有 cpu/mem）。 */
const agent = computed(() => props.detail?.agent || null)
const metrics = computed(() => agent.value || props.detail?.metrics || null)
const hasMetrics = computed(() => Boolean(metrics.value))

const bbr = computed(() => (isXray.value ? props.detail?.bbr || null : null))
const bbrText = (v, fallback = '未上报') => (v == null || v === '' ? fallback : String(v))

const installCommand = computed(() => props.detail?.install_command || '')
</script>

<template>
  <Modal
    :model-value="modelValue"
    width="580px"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <template #header>
      <div class="sv-head">
        <h3 class="ch-modal-title">{{ src.name || '服务器详情' }}</h3>
        <Badge :variant="online ? 'success' : 'danger'" dot>{{ online ? '在线' : '离线' }}</Badge>
      </div>
    </template>

    <div class="sv-body">
      <!-- 属性区：IP / 版本 / 续费 / 本月流量 / 心跳 -->
      <div class="sv-rows">
        <div v-for="r in rows" :key="r.key" class="sv-row">
          <span class="sv-row-key">{{ r.label }}</span>
          <span class="sv-row-val">{{ r.value }}</span>
        </div>
      </div>

      <!-- 10 个操作：宽屏 5 列 × 2 行，窄屏 2 列自动换行 -->
      <div class="sv-actions" data-test="server-actions">
        <button
          v-for="a in ACTIONS"
          :key="a.key"
          type="button"
          class="sv-action"
          :class="{ 'is-disabled': disabled(a.key), 'is-danger': a.danger }"
          :aria-disabled="disabled(a.key) ? 'true' : 'false'"
          :title="reasonOf(a.key) || a.label"
          :data-action="a.key"
          @click="onAction(a.key)"
        >
          <Icon :name="a.icon" :size="16" />
          <span>{{ a.label }}</span>
        </button>
      </div>

      <!-- 详情子视图 -->
      <div class="sv-tabs" role="tablist">
        <button
          v-for="t in [
            { key: 'overview', label: '概览' },
            { key: 'monitor', label: '监控' },
            { key: 'install', label: '安装命令' },
          ]"
          :key="t.key"
          type="button"
          class="sv-tab"
          :class="{ 'is-active': tab === t.key }"
          role="tab"
          :aria-selected="tab === t.key ? 'true' : 'false'"
          @click="tab = t.key"
        >
          {{ t.label }}
        </button>
        <Button
          v-if="tab === 'monitor'"
          variant="ghost"
          size="sm"
          class="sv-refresh"
          :loading="loading"
          @click="emit('refresh')"
        >
          <Icon name="refresh" :size="14" /> 刷新
        </Button>
      </div>

      <div v-if="tab === 'overview'" class="sv-panel">
        <p v-if="loading && !detail" class="sv-muted">正在读取服务器详情…</p>
        <template v-else>
          <p class="sv-line">
            类型：{{ isXray ? 'xray 裸内核（agent）' : '3x-ui 面板（手工配置）' }}
          </p>
          <p class="sv-line">地区：{{ regionText }}</p>
          <p class="sv-line">绑定用户 / 容量：{{ bindingText }}</p>
          <p class="sv-line">入站：{{ src.inbounds && Object.keys(src.inbounds).length ? Object.keys(src.inbounds).join(' / ') : '未配置' }}</p>
          <p class="sv-line" v-if="isXray && src.ws_connected">通联方式：WS 长连接</p>
          <p class="sv-line" v-else-if="isXray">通联方式：HTTP 降级通道</p>
          <p class="sv-muted">点上方按钮进入安装命令、监控等操作。</p>
        </template>
      </div>

      <div v-else-if="tab === 'monitor'" class="sv-panel">
        <p v-if="loading && !detail" class="sv-muted">正在读取监控数据…</p>
        <template v-else-if="hasMetrics && metrics">
          <div class="sv-metrics">
            <span>CPU {{ metrics.cpu != null ? Math.round(Number(metrics.cpu)) + '%' : '—' }}</span>
            <span>内存 {{ metrics.mem != null ? Math.round(Number(metrics.mem)) + '%' : '—' }}</span>
            <span>连接 {{ metrics.conns ?? '—' }}</span>
            <span>活跃用户 {{ metrics.active_users ?? '—' }}</span>
            <span>↑ {{ formatSpeed(Number(metrics.up_speed)) }}</span>
            <span>↓ {{ formatSpeed(Number(metrics.down_speed)) }}</span>
          </div>
          <p class="sv-muted">数据来自节点心跳（xray agent 约 5 秒上报一次，面板节点是健康检查）。</p>
          <div v-if="bbr" class="sv-bbr">
            <span>拥塞控制 {{ bbrText(bbr.tcp_congestion_control) }}</span>
            <span>队列规则 {{ bbrText(bbr.default_qdisc) }}</span>
            <span>tcp_bbr 模块 {{ bbr.bbr_module == null ? '未上报' : bbr.bbr_module ? '已加载' : '未加载' }}</span>
            <span>conntrack 上限 {{ bbr.conntrack_max == null ? '未上报' : Number(bbr.conntrack_max).toLocaleString() }}</span>
          </div>
          <p class="sv-muted">
            更长的历史趋势（近 24 小时 / 7 天）请到「仪表盘」看节点监控。
          </p>
        </template>
        <p v-else class="sv-muted">
          还没有监控数据：{{ online ? '节点刚上线，心跳还没上报' : '节点离线，agent 没有连上面板' }}。
        </p>
      </div>

      <div v-else class="sv-panel">
        <template v-if="isXray">
          <p class="sv-line">在新 VPS 上以 root 粘贴执行，装完自动注册上线：</p>
          <textarea
            class="sv-cmd"
            readonly
            rows="3"
            :value="installCommand || '正在读取安装命令…'"
            data-test="install-command"
          ></textarea>
          <div class="sv-install-actions">
            <CopyButton v-if="installCommand" :text="installCommand" label="复制安装命令" />
            <span v-else class="sv-muted">详情接口还没返回安装命令</span>
          </div>
          <p class="sv-muted">命令里带节点名与密钥；换机器重装请重新从面板复制。</p>
        </template>
        <p v-else class="sv-muted">
          3x-ui 面板节点没有安装命令：入站在面板里配置，面板再通过 API 纳管。
        </p>
      </div>
    </div>

    <template #footer>
      <Button variant="secondary" size="sm" @click="emit('update:modelValue', false)">关闭</Button>
    </template>
  </Modal>
</template>

<style scoped src="@/assets/styles/components/admin/ServerDetailModal.css"></style>
