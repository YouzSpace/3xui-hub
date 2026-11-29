<script setup>
/**
 * RelayGroupCard.vue — 按入口 / 按落地视角下的一张分组卡片。
 *
 * 头部：组名（入口节点名 / 落地 host）+ 该组链路数与异常数；
 * 主体：组内的链路行（复用 RelayLineItem 的 row 排版）。
 */
import { computed } from 'vue'
import RelayLineItem from './RelayLineItem.vue'

const props = defineProps({
  group: { type: Object, required: true },
  probingKey: { type: String, default: '' },
})

const emit = defineEmits(['open', 'probe'])

const issueCount = computed(() => props.group.items.filter((l) => l.issue).length)
</script>

<template>
  <section class="rl-group">
    <header class="rl-group-head">
      <div class="rl-group-title-wrap">
        <span class="rl-group-title">{{ group.title }}</span>
        <span v-if="group.host" class="rl-group-host">{{ group.host }}</span>
      </div>
      <div class="rl-group-meta">
        <span v-if="issueCount" class="rl-group-bad">{{ issueCount }} 异常</span>
        <span>{{ group.items.length }} 条</span>
      </div>
    </header>
    <div class="rl-group-body">
      <RelayLineItem
        v-for="line in group.items"
        :key="`${group.key}-${line.key}`"
        :line="line"
        variant="row"
        :probing="probingKey === line.key"
        :focus-node-id="group.nodeId ?? null"
        @open="emit('open', $event)"
        @probe="emit('probe', $event)"
      />
    </div>
  </section>
</template>

<style scoped src="@/assets/styles/components/admin/relay/RelayGroupCard.css"></style>
