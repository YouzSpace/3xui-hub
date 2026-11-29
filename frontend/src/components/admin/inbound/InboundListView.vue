<script setup>
/**
 * 节点页 · 紧凑列表视图（按服务器分组）。
 *
 * 比卡片更密：一行一条入站，突出名字 / 协议端口 / 下发目标 / 状态点。
 * 纯展示 + 事件上抛；状态与下发目标的显示口径来自 inboundDisplay.js。
 */
import Button from '@/components/ui/Button.vue'
import Icon from '@/components/ui/Icon.vue'
import { protocolLabel, statusOf, targetLabel } from '@/components/admin/inbound/inboundDisplay'
import { displayName } from '@/composables/inboundGroups'

defineProps({
  groups: { type: Array, default: () => [] },
  selectedKeys: { type: Array, default: () => [] },
})

const emit = defineEmits(['toggle-row', 'edit', 'delete', 'relay', 'share'])

const keyOf = (ib) => `${ib.__nodeId}:${ib.id}`
const nameOf = (ib) => displayName(ib) || ib.tag
</script>

<template>
<div>
  <div v-for="g in groups" :key="g.key" class="ib-group">
    <div class="an-group-head">
      <span class="an-group-name">{{ g.node }}</span>
      <span class="an-group-count">{{ g.items.length }} 条</span>
    </div>
    <div class="ib-list">
      <div
        v-for="ib in g.items"
        :key="keyOf(ib)"
        class="ib-listrow"
        :class="{ 'ib-card--selected': selectedKeys.includes(keyOf(ib)) }"
      >
        <input
          type="checkbox"
          class="ib-card-check"
          :checked="selectedKeys.includes(keyOf(ib))"
          @change="emit('toggle-row', ib)"
        />
        <span class="ib-dot" :class="`ib-dot--${statusOf(ib).key}`" :title="statusOf(ib).label"></span>
        <span class="ib-listname">{{ nameOf(ib) }}</span>
        <span class="ib-listaddr mono">{{ protocolLabel(ib.protocol) }} · :{{ ib.port }}</span>
        <span class="ib-dim ib-listtarget">{{ targetLabel(ib) }}</span>
        <span v-if="ib.__relayed" class="ib-tag ib-tag--relay">中转</span>
        <div class="ch-actions ib-listactions">
          <Button size="sm" variant="ghost" title="配中转" @click="emit('relay', ib)">
            <Icon name="send" :size="15" />
          </Button>
          <Button size="sm" variant="ghost" title="分享" @click="emit('share', ib)">
            <Icon name="copy" :size="15" />
          </Button>
          <Button size="sm" variant="ghost" title="编辑" @click="emit('edit', ib)">
            <Icon name="edit" :size="15" />
          </Button>
          <Button size="sm" variant="ghost" title="删除" @click="emit('delete', ib)">
            <Icon name="trash" :size="15" />
          </Button>
        </div>
      </div>
    </div>
  </div>
</div>
</template>
