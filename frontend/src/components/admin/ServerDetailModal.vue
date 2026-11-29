<script setup>
/**
 * ServerDetailModal.vue — 服务器详情弹窗（对齐 FLYX 服务器详情：属性区 + 10 个操作 + 三个 tab）。
 *
 * 纯展示组件：自己不发请求、不弹 toast。按钮是否可用由 props 推导（不可用的写明原因），
 * 真正落库的动作通过 action 事件交回页面（Nodes.vue）执行。
 * 「监控 / 安装命令」两个按钮只切换本弹窗的 tab：数据已在详情快照里，无需再请求。
 *
 * 三个 tab：
 *  - 概览：属性区 + 内核信息（xray / agent 版本、已启用协议）+ 10 个操作
 *  - 监控：心跳里的实时指标做成数字卡片；有本月汇总就给本月均值/峰值。
 *          后端没有时序采样接口的不画曲线 —— 不伪造趋势。
 *  - 安装命令：xray 裸内核节点的安装命令（一键复制）
 */
import { computed, ref, watch } from 'vue'
import Modal from '@/components/ui/Modal.vue'
import Button from '@/components/ui/Button.vue'
import Badge from '@/components/ui/Badge.vue'
import Icon from '@/components/ui/Icon.vue'
import CopyButton from '@/components/ui/CopyButton.vue'
import { formatBytes, formatSpeed, formatUptime, relativeTime, usageLevel } from '@/utils/format'

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  // 列表行（先展示它，详情接口回来后再用 detail 覆盖）
  node: { type: Object, default: null },
  // GET /admin-api/nodes/:node 的 full 快照（含密钥 / 安装命令 / agent 指标）
  detail: { type: Object, default: null },
  loading: { type: Boolean, default: false },
  // 本月流量汇总（父组件从 monitor/summary 取的整行：{ up, down, total, cpu_avg, cpu_max, ... }；
  // 取不到为 null，卡片整块不渲染，不编 0）
  month: { type: Object, default: null },
  // 地区 / 绑定容量的展示文案（字典与兜底逻辑在页面层，这里只负责排版）
  regionText: { type: String, default: '—' },
  bindingText: { type: String, default: '—' },
  sourceText: { type: String, default: '—' },
})

const emit = defineEmits(['update:modelValue', 'action', 'refresh'])

/** 当前展示的 tab：概览 / 监控 / 安装命令。 */
const tab = ref('overview')
const TABS = [
  { key: 'overview', label: '概览' },
  { key: 'monitor', label: '监控' },
  { key: 'install', label: '安装命令' },
]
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

/** 已启用协议：详情 inbounds 是 {协议: [id...]}，只算启用中的入站（后端 present 已过滤）。 */
const protocols = computed(() => {
  const ib = src.value.inbounds || {}
  return Object.keys(ib)
    .map((name) => ({ name, count: Array.isArray(ib[name]) ? ib[name].length : 0 }))
    .filter((p) => p.count > 0)
})

/** 内核信息（kernels-tab 等价物）：能从详情接口拿到什么就显示什么，拿不到的写「未上报」。 */
const kernelRows = computed(() => {
  const d = src.value
  if (!isXray.value) {
    return [
      { key: 'panel', label: '面板版本', value: d.driver_version || d.version || '未上报' },
      { key: 'source', label: '配置来源', value: '3x-ui 面板（入站手工配置）' },
    ]
  }
  const out = [
    { key: 'xray', label: '内核版本', value: d.xray_version || '未上报' },
    {
      key: 'agent',
      label: 'agent 版本',
      value: d.agent_version || '未上报',
      hint: d.agent_latest
        ? d.agent_version === d.agent_latest
          ? `面板最新 ${d.agent_latest}`
          : `面板最新 ${d.agent_latest}（可升级）`
        : '面板还没拿到最新版本号',
    },
    {
      key: 'channel',
      label: '通联方式',
      value: d.ws_connected ? 'WS 长连接' : d.agent || d.agent_version ? 'HTTP 降级通道' : '未上报',
    },
  ]
  if (d.config_version != null) {
    out.push({ key: 'config', label: '配置版本', value: `v${d.config_version}` })
  }
  if (d.lag_seconds != null && d.lag_seconds > 60) {
    out.push({ key: 'lag', label: '配置滞后', value: `${d.lag_seconds}s` })
  }
  return out
})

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

// ── 监控 tab：实时指标数字卡片 ─────────────────────────────────
/** 详情里的 agent 快照（xray 心跳原样回传；面板节点没有）。 */
const agent = computed(() => props.detail?.agent || null)
/** 展示用指标：xray 走 agent，面板节点退回 metrics（只有 cpu / mem）。 */
const metrics = computed(() => agent.value || props.detail?.metrics || null)
const hasMetrics = computed(() => Boolean(metrics.value))

const numOrNull = (v) => {
  if (v == null || v === '') return null
  const n = Number(v)
  return Number.isFinite(n) ? n : null
}
const pctText = (v) => {
  const n = numOrNull(v)
  return n == null ? '—' : `${n.toFixed(1)}%`
}
const intText = (v) => {
  const n = numOrNull(v)
  return n == null ? '—' : Math.round(n).toLocaleString()
}
const speedText = (v) => {
  const n = numOrNull(v)
  return n == null ? '—' : formatSpeed(n)
}

/** 实时卡片：数据全来自心跳，缺哪项就显示「—」，不补 0。 */
const kpis = computed(() => {
  const m = metrics.value
  if (!m) return []
  const cpu = numOrNull(m.cpu)
  const mem = numOrNull(m.mem)
  const a = agent.value
  return [
    { key: 'cpu', label: 'CPU', value: pctText(m.cpu), level: usageLevel(cpu) },
    { key: 'mem', label: '内存', value: pctText(m.mem), level: usageLevel(mem) },
    { key: 'conns', label: '连接数', value: intText(m.conns) },
    { key: 'users', label: '活跃用户', value: intText(m.active_users) },
    { key: 'up', label: '↑ 上行', value: speedText(m.up_speed), tone: 'up' },
    { key: 'down', label: '↓ 下行', value: speedText(m.down_speed), tone: 'down' },
    // 运行时间只有 xray agent 心跳带；面板节点没有这一项，直接不显示这张卡。
    ...(a && numOrNull(a.uptime) != null
      ? [{ key: 'uptime', label: '运行时间', value: formatUptime(Number(a.uptime)) }]
      : []),
  ]
})

/** 指标采集时刻：xray 是 unix 秒，面板节点是 ISO 字符串。 */
const metricsAtText = computed(() => {
  const at = metrics.value?.at
  if (at == null || at === '') return ''
  const raw = String(at)
  if (/^\d+$/.test(raw)) {
    const diff = Math.max(0, Math.floor(Date.now() / 1000) - Number(raw))
    if (diff < 5) return '刚刚'
    if (diff < 60) return `${diff} 秒前`
    if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`
    return `${Math.floor(diff / 3600)} 小时前`
  }
  const rel = relativeTime(raw)
  return rel === '—' ? '' : rel
})

/** 本月汇总卡片：monitor/summary 真给了才显示，没有就整块不渲染（不画趋势）。 */
const monthCards = computed(() => {
  const m = props.month
  if (!m) return []
  const list = []
  const total = Number(m.total ?? (Number(m.up) || 0) + (Number(m.down) || 0))
  if (Number.isFinite(total) && total >= 0) list.push({ key: 'traffic', label: '本月流量', value: formatBytes(total) })
  if (numOrNull(m.cpu_avg) != null) list.push({ key: 'cpu-avg', label: 'CPU 均值', value: pctText(m.cpu_avg) })
  if (numOrNull(m.cpu_max) != null) list.push({ key: 'cpu-max', label: 'CPU 峰值', value: pctText(m.cpu_max) })
  if (numOrNull(m.mem_avg) != null) list.push({ key: 'mem-avg', label: '内存均值', value: pctText(m.mem_avg) })
  if (numOrNull(m.mem_max) != null) list.push({ key: 'mem-max', label: '内存峰值', value: pctText(m.mem_max) })
  if (numOrNull(m.peak_rate) != null) list.push({ key: 'peak', label: '峰值速率', value: speedText(m.peak_rate) })
  return list
})

const bbr = computed(() => (isXray.value ? props.detail?.bbr || null : null))
const bbrText = (v, fallback = '未上报') => (v == null || v === '' ? fallback : String(v))

const installCommand = computed(() => props.detail?.install_command || '')
</script>

<template>
  <Modal
    :model-value="modelValue"
    width="640px"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <template #header>
      <div class="sv-head">
        <h3 class="ch-modal-title">{{ src.name || '服务器详情' }}</h3>
        <Badge :variant="online ? 'success' : 'danger'" dot>{{ online ? '在线' : '离线' }}</Badge>
        <Badge variant="info">{{ isXray ? 'xray' : '3x-ui' }}</Badge>
      </div>
    </template>

    <div class="sv-body">
      <!-- 10 个操作：宽屏 5 列 × 2 行，窄屏 2 列自动换行（始终可见，切 tab 不丢） -->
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

      <!-- 详情子视图 tab -->
      <div class="sv-tabs" role="tablist">
        <button
          v-for="t in TABS"
          :key="t.key"
          type="button"
          class="sv-tab"
          :class="{ 'is-active': tab === t.key }"
          role="tab"
          :aria-selected="tab === t.key ? 'true' : 'false'"
          :data-tab="t.key"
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

      <!-- 概览 -->
      <div v-if="tab === 'overview'" class="sv-panel" data-test="detail-overview">
        <p v-if="loading && !detail" class="sv-muted">正在读取服务器详情…</p>
        <template v-else>
          <!-- 属性区：IP / 版本 / 续费 / 配置来源 / 本月流量 / 心跳 -->
          <div class="sv-rows">
            <div v-for="r in rows" :key="r.key" class="sv-row">
              <span class="sv-row-key">{{ r.label }}</span>
              <span class="sv-row-val">{{ r.value }}</span>
            </div>
          </div>

          <p class="sv-line">类型：{{ isXray ? 'xray 裸内核（agent）' : '3x-ui 面板（手工配置）' }}</p>
          <p class="sv-line">地区：{{ regionText }}</p>
          <p class="sv-line">绑定用户 / 容量：{{ bindingText }}</p>

          <!-- 内核信息：xray 版本 / agent 版本 / 配置版本 / 已启用协议 -->
          <section class="sv-section" data-test="kernel-info">
            <h4 class="sv-section-title"><Icon name="package" :size="14" /> 内核信息</h4>
            <div class="sv-kernel">
              <div v-for="k in kernelRows" :key="k.key" class="sv-kernel-row">
                <span class="sv-kernel-key">{{ k.label }}</span>
                <span class="sv-kernel-val">
                  <span class="mono">{{ k.value }}</span>
                  <span v-if="k.hint" class="sv-kernel-hint">{{ k.hint }}</span>
                </span>
              </div>
              <div class="sv-kernel-row">
                <span class="sv-kernel-key">已启用协议</span>
                <span v-if="protocols.length" class="sv-proto-list">
                  <Badge v-for="p in protocols" :key="p.name" variant="info">
                    {{ p.name }} ×{{ p.count }}
                  </Badge>
                </span>
                <span v-else class="sv-kernel-val sv-muted">未配置</span>
              </div>
            </div>
          </section>

          <p class="sv-muted">点上方按钮进入安装命令、监控等操作。</p>
        </template>
      </div>

      <!-- 监控 -->
      <div v-else-if="tab === 'monitor'" class="sv-panel" data-test="detail-monitor">
        <p v-if="loading && !detail" class="sv-muted">正在读取监控数据…</p>
        <template v-else-if="hasMetrics && metrics">
          <div class="sv-kpis">
            <div
              v-for="k in kpis"
              :key="k.key"
              class="sv-kpi"
              :class="{ 'is-warn': k.level === 'warn', 'is-danger': k.level === 'critical', 'is-up': k.tone === 'up', 'is-down': k.tone === 'down' }"
              :data-kpi="k.key"
            >
              <span class="sv-kpi-label">{{ k.label }}</span>
              <span class="sv-kpi-value">{{ k.value }}</span>
            </div>
          </div>
          <p v-if="metricsAtText" class="sv-muted">数据采集于 {{ metricsAtText }}。</p>
          <p v-else class="sv-muted">数据来自节点心跳（xray agent 约 5 秒上报一次，面板节点是健康检查）。</p>

          <section v-if="monthCards.length" class="sv-section" data-test="month-summary">
            <h4 class="sv-section-title"><Icon name="traffic" :size="14" /> 本月汇总</h4>
            <div class="sv-kpis sv-kpis--compact">
              <div v-for="k in monthCards" :key="k.key" class="sv-kpi">
                <span class="sv-kpi-label">{{ k.label }}</span>
                <span class="sv-kpi-value">{{ k.value }}</span>
              </div>
            </div>
          </section>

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

      <!-- 安装命令 -->
      <div v-else class="sv-panel" data-test="detail-install">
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
