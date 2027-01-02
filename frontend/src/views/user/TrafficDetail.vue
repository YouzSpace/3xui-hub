<script setup>
/**
 * 流量详情（懒加载二级页）：我的 → 服务与支持 → 流量详情。
 * 只有路由真正进入本组件后才请求 /api/me/traffic-history，不在「我的」页预取。
 * 首屏只渲染柱图；下一帧再渲染节点排行与套餐周期，避免一次性渲染过多节点。
 */
import { computed, nextTick, onBeforeUnmount, onMounted, ref } from 'vue'
import { userApi } from '@/api/user'
import TrafficHistoryChart from '@/components/user/TrafficHistoryChart.vue'
import {
  beijingShortDate,
  completedAverageBytes,
  formatGB,
  formatGBUnit,
  formatPercent,
  peakDay,
  shortDate,
  toGBAmount,
} from '@/utils/traffic'

const loading = ref(true)
const error = ref('')
const data = ref(null)
const phase = ref(1)

let requestVersion = 0
let firstFrame = 0
let secondFrame = 0
let disposed = false

const daily = computed(() => data.value?.daily || [])
const nodes = computed(() => data.value?.nodes || [])
const totals = computed(() => data.value?.totals || {})
const cycle = computed(() => data.value?.cycle || { kind: 'none' })
const range = computed(() => data.value?.range || { from: '', to: '' })
const rangeLabel = computed(() => `${shortDate(range.value.from) || '—'} — ${shortDate(range.value.to) || '—'}`)

const averageBytes = computed(() => completedAverageBytes(daily.value))
const averageNote = computed(() => {
  if (daily.value.length <= 1) return '暂无完整日期'
  return `${shortDate(daily.value[0].date)} 至 ${shortDate(daily.value[daily.value.length - 2].date)}`
})
const peak = computed(() => peakDay(daily.value))
const peakNote = computed(() => (peak.value ? shortDate(peak.value.date) : '—'))
const today = computed(() => (daily.value.length ? daily.value[daily.value.length - 1] : null))

const cycleKnown = computed(() => cycle.value.kind === 'period' || cycle.value.kind === 'total')
const cycleLimit = computed(() => Math.max(0, Number(cycle.value.limit_bytes || 0)))
const cycleUsed = computed(() => Math.max(0, Number(cycle.value.used_bytes || 0)))
const cyclePercent = computed(() => (
  cycleLimit.value > 0 ? Math.min(100, (cycleUsed.value / cycleLimit.value) * 100) : 0
))
const cycleRemaining = computed(() => Math.max(0, cycleLimit.value - cycleUsed.value))
const cycleKindLabel = computed(() => {
  if (cycle.value.kind === 'period') return '当前自然月'
  if (cycle.value.kind === 'total') return '当前套餐总量'
  return '未设置套餐周期'
})
const cycleLimitText = computed(() => {
  const gb = toGBAmount(cycleLimit.value)
  return formatGB(cycleLimit.value, Number.isInteger(gb) ? 0 : 1)
})
const cycleReset = computed(() => (cycle.value.reset_at ? beijingShortDate(cycle.value.reset_at) : ''))

function nodeColorClass(index) {
  return `td-node-c${index % 6}`
}

function normalize(payload) {
  return {
    timezone: payload?.timezone || 'Asia/Shanghai',
    range: payload?.range || { from: '', to: '' },
    data_start: payload?.data_start ?? null,
    daily: Array.isArray(payload?.daily) ? payload.daily : [],
    nodes: Array.isArray(payload?.nodes) ? payload.nodes : [],
    totals: payload?.totals || { up_bytes: 0, down_bytes: 0, weighted_bytes: 0 },
    cycle: payload?.cycle || { kind: 'none', used_bytes: 0, limit_bytes: 0, reset_at: null },
  }
}

function cancelFrames() {
  cancelAnimationFrame(firstFrame)
  cancelAnimationFrame(secondFrame)
  firstFrame = 0
  secondFrame = 0
}

function reveal(payload) {
  data.value = normalize(payload)
  loading.value = false
  error.value = ''
  phase.value = 1
  cancelFrames()
  nextTick(() => {
    if (disposed) return
    firstFrame = requestAnimationFrame(() => {
      if (disposed) return
      secondFrame = requestAnimationFrame(() => {
        if (!disposed) phase.value = 2
      })
    })
  })
}

async function load() {
  const version = ++requestVersion
  error.value = ''
  loading.value = true
  data.value = null
  phase.value = 1
  cancelFrames()
  try {
    const payload = await userApi.trafficHistory()
    if (disposed || version !== requestVersion) return
    reveal(payload)
  } catch (err) {
    if (disposed || version !== requestVersion) return
    loading.value = false
    error.value = err?.message || '流量记录加载失败，请稍后重试'
  }
}

onMounted(() => {
  void load()
})

onBeforeUnmount(() => {
  disposed = true
  requestVersion += 1
  cancelFrames()
})
</script>

<template>
  <div class="td-page">
    <div class="td-page-heading">
      <div class="td-page-heading-eyebrow">
        用量报告 <span class="td-tz-chip">北京时间 UTC+8</span>
      </div>
      <h1>近 30 天流量</h1>
      <p>按计费流量统计，已乘节点倍率。</p>
    </div>

    <div
      v-if="loading"
      class="td-skeleton-layout"
      aria-live="polite"
      aria-label="正在加载流量详情"
    >
      <div class="td-skeleton-card">
        <span class="td-sk td-sk-kicker"></span>
        <span class="td-sk td-sk-title"></span>
        <span class="td-sk td-sk-metrics"></span>
        <span class="td-sk td-sk-chart"></span>
      </div>
      <div class="td-sk-lower">
        <span class="td-sk"></span>
        <span class="td-sk"></span>
      </div>
    </div>

    <article v-else-if="error" class="td-overview td-state-card" role="alert">
      <strong>流量记录没有加载出来</strong>
      <p>{{ error }}</p>
      <button type="button" class="td-primary-btn" @click="load">重新加载</button>
    </article>

    <template v-else-if="data">
      <article class="td-overview">
        <div class="td-overview-top">
          <div class="td-summary-copy">
            <span class="td-summary-kicker">
              用量概览 <span class="td-tz-chip">{{ rangeLabel }}</span>
            </span>
            <h2>每天用了多少</h2>
            <p>总览最近 30 天的每日趋势与节点分布</p>
          </div>
          <div class="td-summary-total">
            <span class="td-label">30 天合计</span>
            <strong>{{ formatGB(totals.weighted_bytes) }}<small>GB</small></strong>
            <span class="td-range">计费流量 · 今天为部分数据</span>
          </div>
        </div>

        <div class="td-metrics">
          <div class="td-metric">
            <span class="td-metric-label">完整日均</span>
            <strong class="td-metric-value">{{ formatGBUnit(averageBytes) }}</strong>
            <span class="td-metric-note">{{ averageNote }}</span>
          </div>
          <div class="td-metric">
            <span class="td-metric-label">单日最高</span>
            <strong class="td-metric-value">{{ formatGBUnit(peak?.weighted_bytes) }}</strong>
            <span class="td-metric-note">{{ peakNote }}</span>
          </div>
          <div class="td-metric">
            <span class="td-metric-label">今天</span>
            <strong class="td-metric-value">{{ formatGBUnit(today?.weighted_bytes) }}</strong>
            <span class="td-metric-note is-today">截至当前</span>
          </div>
        </div>

        <TrafficHistoryChart :daily="daily" />
      </article>

      <div v-if="phase === 2" class="td-lower-grid">
        <section class="td-ranking" aria-labelledby="td-node-title">
          <div class="td-card-head">
            <div>
              <h3 id="td-node-title">节点用量排行</h3>
              <p>近 30 天计费流量 · 删除节点仍保留记录</p>
            </div>
            <span class="td-soft-chip">{{ nodes.length }} 个节点</span>
          </div>

          <template v-if="nodes.length">
            <div class="td-allocation" aria-hidden="true">
              <span
                v-for="(node, index) in nodes"
                :key="node.id"
                :class="nodeColorClass(index)"
                :style="{ width: `${Math.min(100, Math.max(0, Number(node.share || 0) * 100))}%` }"
              ></span>
            </div>
            <ol class="td-node-list">
              <li v-for="(node, index) in nodes" :key="node.id" class="td-node-row">
                <i class="td-node-dot" :class="nodeColorClass(index)"></i>
                <div class="td-node-main">
                  <div class="td-node-top">
                    <span class="td-node-name">{{ node.name }}</span>
                    <span v-if="node.deleted" class="td-node-tag">已删除 · 记录保留</span>
                  </div>
                  <div class="td-node-bar">
                    <span
                      :class="nodeColorClass(index)"
                      :style="{ width: `${Math.min(100, Math.max(0, Number(node.share || 0) * 100))}%` }"
                    ></span>
                  </div>
                </div>
                <div class="td-node-figure">
                  <b>{{ formatGBUnit(node.weighted_bytes) }}</b>
                  <small>{{ formatPercent(node.share) }}</small>
                </div>
              </li>
            </ol>
          </template>
          <p v-else class="td-empty">这 30 天还没有节点流量记录。</p>
        </section>

        <aside class="td-cycle" aria-labelledby="td-cycle-title">
          <div class="td-card-head">
            <div>
              <h3 id="td-cycle-title">套餐周期</h3>
              <p>{{ cycleKindLabel }}</p>
            </div>
            <span class="td-soft-chip">独立口径</span>
          </div>
          <div class="td-cycle-scope">
            <div class="td-cycle-used">
              <template v-if="cycleKnown">
                <strong>{{ formatGB(cycleUsed) }}<small>GB</small></strong>
                <span v-if="cycleLimit > 0">/ {{ cycleLimitText }} GB</span>
                <span v-else>/ 不限量</span>
              </template>
              <template v-else>
                <strong>—</strong>
                <span>暂无周期流量</span>
              </template>
            </div>
            <div
              class="td-cycle-track"
              :aria-label="cycleLimit > 0 ? `套餐周期已用 ${cyclePercent.toFixed(1)}%` : '套餐周期未设置限额'"
            >
              <span :style="{ width: `${cyclePercent}%` }"></span>
            </div>
            <div class="td-cycle-meta">
              <span>
                已用 <b>{{ cycleKnown ? (cycleLimit > 0 ? `${cyclePercent.toFixed(1)}%` : '不限量') : '—' }}</b>
              </span>
              <span v-if="cycleKnown && cycleLimit > 0">剩余 <b>{{ formatGBUnit(cycleRemaining) }}</b></span>
              <span v-else>剩余 <b>{{ cycleKnown ? '不限额' : '—' }}</b></span>
            </div>
          </div>
          <p class="td-cycle-note">
            这里显示当前套餐周期，不是上面的近 30 天合计。
            <template v-if="cycleReset"><br />下次重置：{{ cycleReset }}（北京时间）。</template>
          </p>
        </aside>
      </div>
    </template>
  </div>
</template>

<style scoped src="@/assets/styles/pages/user/TrafficDetail.css"></style>
