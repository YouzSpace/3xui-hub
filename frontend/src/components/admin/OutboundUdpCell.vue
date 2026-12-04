<script setup>
/**
 * OutboundUdpCell.vue — 出站列表「UDP」列。
 *
 * socks 出站是三态（依据后端 udp_support + udp_probe_stale）：
 *   - 支持（绿）：udp_support=true 且指纹匹配
 *   - 不支持（灰）：udp_support=false 且指纹匹配
 *   - 未探测 / 已失效（黄）：udp_support=null 或探测目标指纹已变
 * http 出站固定标注「内核不支持 UDP（无法绕过）」，不给按钮。
 * 其它协议没有探测语义，显示「—」。
 *
 * 「检测 UDP 支持」按钮 + 上次探测时间；点击后 loading，完成 toast 显示 note 原文。
 */
import { computed } from 'vue'
import Badge from '@/components/ui/Badge.vue'
import Button from '@/components/ui/Button.vue'

const props = defineProps({
  ob: { type: Object, required: true },
  probing: { type: Boolean, default: false },
})
const emit = defineEmits(['probe'])

const isSocks = computed(() => props.ob.protocol === 'socks')
const isHTTP = computed(() => props.ob.protocol === 'http')

/**
 * 三态判定：返回 'supported' | 'unsupported' | 'unknown'。
 * @returns {'supported'|'unsupported'|'unknown'}
 */
const state = computed(() => {
  if (!isSocks.value) return 'unknown'
  if (props.ob.udp_support === true && !props.ob.udp_probe_stale) return 'supported'
  if (props.ob.udp_support === false && !props.ob.udp_probe_stale) return 'unsupported'
  return 'unknown'
})

const badgeVariant = computed(() => ({ supported: 'success', unsupported: 'info', unknown: 'warning' }[state.value]))
const badgeLabel = computed(() => ({ supported: 'UDP 支持', unsupported: 'UDP 不支持', unknown: '未探测' }[state.value]))

// 探测过但目标已变更：探测结果失效，提示重测。
const staleHint = computed(() => isSocks.value && props.ob.udp_probe_stale)

/** 上次探测时间 → 本地可读（后端给 ISO8601）。 */
const probedAtLabel = computed(() => {
  if (!props.ob.udp_probe_at) return ''
  const d = new Date(props.ob.udp_probe_at)
  if (Number.isNaN(d.getTime())) return props.ob.udp_probe_at
  return d.toLocaleString()
})

const probe = () => emit('probe', props.ob)
</script>

<template>
  <div class="udp-cell">
    <template v-if="isHTTP">
      <span class="udp-fixed">内核不支持 UDP（无法绕过）</span>
    </template>
    <template v-else-if="isSocks">
      <Badge :variant="badgeVariant" dot>{{ badgeLabel }}</Badge>
      <p v-if="staleHint" class="udp-hint udp-hint--stale">目标已变更，探测结果失效，请重新检测</p>
      <Button size="sm" variant="secondary" :loading="probing" @click="probe">检测 UDP 支持</Button>
      <span v-if="probedAtLabel" class="udp-at">上次检测：{{ probedAtLabel }}</span>
    </template>
    <span v-else class="udp-na">—</span>
  </div>
</template>

<style scoped src="@/assets/styles/components/admin/OutboundUdpCell.css"></style>
