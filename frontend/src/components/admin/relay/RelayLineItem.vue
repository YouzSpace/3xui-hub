<script setup>
/**
 * RelayLineItem.vue — 一条中转链路（入口节点:端口 → 线路 → 落地地址）。
 *
 * 两种排版：
 *   - variant="flow"：三段落横向流（入口 / 线路桥 / 落地），链路流视角用；
 *   - variant="row"：分组卡片里的一行，按入口 / 按落地视角用。
 *
 * 只读：整行可点，点击时 emit('open')，由页面跳去「转发」页对应的规则（不在这里改规则）。
 * 延迟：后端没有探测接口，单元格只在行上带了 latencyMs 时显示数字，否则显示「—」；
 * 「测延迟」按钮 emit('probe')，页面负责提示「未实现」。
 */
import { computed } from 'vue'
import Icon from '@/components/ui/Icon.vue'
import Badge from '@/components/ui/Badge.vue'
import { endpointOf } from './relayLines'

const props = defineProps({
  line: { type: Object, required: true },
  variant: { type: String, default: 'flow', validator: (v) => ['flow', 'row'].includes(v) },
  probing: { type: Boolean, default: false },
  // 按入口视角：组是某台入口机，行里优先显示这条规则在「该机器」上的端口
  focusNodeId: { type: Number, default: null },
})

const emit = defineEmits(['open', 'probe'])

const focusPort = computed(() =>
  props.focusNodeId == null
    ? null
    : (props.line.entryPorts || []).find((p) => p.nodeId === props.focusNodeId) || null,
)

/** 分组行的主标题：按入口时是「本机 host:port」，按落地时是入口节点名。 */
const rowTitle = computed(() => {
  if (props.focusNodeId != null) {
    if (focusPort.value) return endpointOf(focusPort.value)
    return props.line.entryPorts.length ? props.line.entryLabel : '未配置入口'
  }
  return props.line.entryLabel
})

const statusText = () => {
  if (!props.line.tunnel) return '线路缺失'
  if (Number(props.line.tunnel.status) !== 1) return '线路停用'
  if (Number(props.line.forward.status) !== 1) return '规则暂停'
  if (!props.line.entryPorts.length) return '无入口端口'
  return '正常'
}

const latencyText = () => {
  const v = props.line.latencyMs
  return Number.isFinite(v) ? `${v} ms` : '—'
}
</script>

<template>
  <!-- 链路流：入口 → 线路 → 落地 三段 -->
  <div
    v-if="variant === 'flow'"
    class="rl-line"
    :class="{ 'is-issue': line.issue }"
    role="button"
    tabindex="0"
    @click="emit('open', line)"
    @keydown.enter.prevent="emit('open', line)"
    @keydown.space.prevent="emit('open', line)"
  >
    <div class="rl-line-grid">
      <!-- 入口 -->
      <div class="rl-seg rl-seg--entry">
        <span class="rl-dot" :class="line.issue ? 'rl-dot--warn' : 'rl-dot--ok'" :title="statusText()" />
        <div class="rl-seg-body">
          <div class="rl-seg-title">{{ line.entryLabel }}</div>
          <div class="rl-seg-sub">
            <span v-for="p in line.entryPorts" :key="`${p.nodeId}:${p.port}`" class="rl-endpoint">
              {{ endpointOf(p) }}
            </span>
            <span v-if="!line.entryPorts.length" class="rl-muted">未配置入口端口</span>
          </div>
        </div>
      </div>

      <!-- 中间：线路桥 -->
      <div class="rl-seg rl-seg--bridge">
        <span class="rl-bridge-h" />
        <span class="rl-bridge">{{ line.tunnel?.name || line.forward.tunnel_name || '线路缺失' }}</span>
        <span class="rl-bridge-h" />
        <Icon name="chevron-right" :size="14" class="rl-bridge-arrow" />
      </div>

      <!-- 落地 + 延迟 -->
      <div class="rl-seg rl-seg--landing">
        <div class="rl-seg-body">
          <div class="rl-seg-title">{{ line.landingLabel }}</div>
          <div class="rl-seg-sub">
            <span class="rl-endpoint">{{ line.forward.remote_addr || '—' }}</span>
          </div>
        </div>
        <div class="rl-latency" @click.stop>
          <Badge v-if="line.issue" variant="warning">{{ statusText() }}</Badge>
          <button
            v-else
            type="button"
            class="rl-lat-btn"
            :disabled="probing"
            title="测延迟"
            @click="emit('probe', line)"
          >
            <span class="rl-lat-val">{{ probing ? '测延迟中…' : latencyText() }}</span>
            <Icon name="activity" :size="13" />
          </button>
        </div>
      </div>
    </div>
  </div>

  <!-- 分组行：一张分组卡片里的一行 -->
  <div
    v-else
    class="rl-row"
    role="button"
    tabindex="0"
    @click="emit('open', line)"
    @keydown.enter.prevent="emit('open', line)"
    @keydown.space.prevent="emit('open', line)"
  >
    <span class="rl-dot" :class="line.issue ? 'rl-dot--warn' : 'rl-dot--ok'" :title="statusText()" />
    <div class="rl-row-main">
      <div class="rl-row-title">{{ rowTitle }}</div>
      <div class="rl-row-sub">
        <span>{{ line.landingLabel }}</span>
        <span class="rl-sep">·</span>
        <span class="rl-mono">{{ line.forward.remote_addr || '—' }}</span>
        <span class="rl-sep">·</span>
        <span>{{ line.tunnel?.name || line.forward.tunnel_name || '线路缺失' }}</span>
      </div>
    </div>
    <div class="rl-row-right" @click.stop>
      <Badge v-if="line.issue" variant="warning">{{ statusText() }}</Badge>
      <span v-else class="rl-row-lat">{{ latencyText() }}</span>
    </div>
  </div>
</template>

<style scoped src="@/assets/styles/components/admin/relay/RelayLineItem.css"></style>
