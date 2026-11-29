<script setup>
/**
 * RelayFilterBar.vue — 中转页的筛选条（全部线路 / 异常或暂停 / 未中转节点）+ 汇总。
 *
 * 纯展示：计数与当前值由页面传进来，点击只 emit。胶囊样式与 FLYX 的 FilterPills 对齐。
 */
defineProps({
  value: { type: String, default: 'all', validator: (v) => ['all', 'broken', 'unrelayed'].includes(v) },
  summary: { type: Object, default: () => ({ total: 0, ok: 0, broken: 0, coveredNodes: 0, unrelayed: 0 }) },
})

const emit = defineEmits(['update:value'])
</script>

<template>
  <div class="rl-filterbar">
    <div class="rl-pills" role="group" aria-label="筛选线路">
      <button
        type="button"
        class="rl-pill"
        :class="{ active: value === 'all' }"
        :aria-pressed="value === 'all'"
        @click="emit('update:value', 'all')"
      >
        全部线路 <strong>{{ summary.total }}</strong>
      </button>
      <button
        v-if="summary.broken > 0"
        type="button"
        class="rl-pill rl-pill--warn"
        :class="{ active: value === 'broken' }"
        :aria-pressed="value === 'broken'"
        @click="emit('update:value', 'broken')"
      >
        异常 / 暂停 <strong>{{ summary.broken }}</strong>
      </button>
      <button
        type="button"
        class="rl-pill"
        :class="{ active: value === 'unrelayed' }"
        :aria-pressed="value === 'unrelayed'"
        @click="emit('update:value', 'unrelayed')"
      >
        未中转节点 <strong>{{ summary.unrelayed }}</strong>
      </button>
    </div>
    <span v-if="summary.total > 0 && value !== 'unrelayed'" class="rl-filter-summary">
      {{ summary.ok }} 条正常 · 覆盖 {{ summary.coveredNodes }} 个入口节点
    </span>
  </div>
</template>

<style scoped src="@/assets/styles/components/admin/relay/RelayFilterBar.css"></style>
