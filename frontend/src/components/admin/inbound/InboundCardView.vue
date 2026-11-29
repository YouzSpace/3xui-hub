<script setup>
/**
 * 节点页 · 卡片视图（按服务器分组）。
 *
 * 纯展示：分组、勾选集合、动作都由页面容器持有，这里只按组渲染卡片并上抛事件。
 * 状态/协议/下发目标的显示口径来自 inboundDisplay.js，与表格、列表视图一致。
 */
import Badge from '@/components/ui/Badge.vue'
import Button from '@/components/ui/Button.vue'
import Icon from '@/components/ui/Icon.vue'
import {
  hopBadge,
  protocolLabel,
  protocolVariant,
  securityLabel,
  securityVariant,
  statusOf,
  targetLabel,
} from '@/components/admin/inbound/inboundDisplay'
import { displayName } from '@/composables/inboundGroups'

defineProps({
  groups: { type: Array, default: () => [] },
  selectedKeys: { type: Array, default: () => [] },
  hopMinAgentVersion: { type: String, default: '1.0.7' },
  togglingKey: { type: String, default: '' },
  // (ib) => 该行所在服务器是否支持端口跳跃
  hopSupportedFor: { type: Function, default: () => true },
})

const emit = defineEmits(['toggle-row', 'toggle-enabled', 'edit', 'delete', 'hop', 'relay', 'share'])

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
    <div class="ib-cards">
      <div
        v-for="ib in g.items"
        :key="keyOf(ib)"
        class="ib-card"
        :class="{ 'ib-card--selected': selectedKeys.includes(keyOf(ib)) }"
      >
        <div class="ib-card-top">
          <input
            type="checkbox"
            class="ib-card-check"
            :checked="selectedKeys.includes(keyOf(ib))"
            @change="emit('toggle-row', ib)"
          />
          <span class="ib-card-name" :title="nameOf(ib)">{{ nameOf(ib) }}</span>
          <Badge :variant="statusOf(ib).variant" dot>{{ statusOf(ib).label }}</Badge>
        </div>
        <div class="ib-card-meta">
          <Badge :variant="protocolVariant(ib.protocol)">{{ protocolLabel(ib.protocol) }}</Badge>
          <span class="mono">:{{ ib.port }}</span>
          <span class="ib-dim">{{ ib.network }}</span>
          <Badge :variant="securityVariant(ib.security)">{{ securityLabel(ib.security) }}</Badge>
        </div>
        <div class="ib-card-tags">
          <span class="ib-tag">{{ targetLabel(ib) }}</span>
          <span v-if="ib.__regionName" class="ib-tag">{{ ib.__regionName }}</span>
          <span v-if="ib.__relayed" class="ib-tag ib-tag--relay">中转</span>
          <span v-if="hopBadge(ib)" class="ib-tag">{{ hopBadge(ib) }}</span>
        </div>
        <div class="ib-card-foot">
          <span class="ib-dim">{{ ib.tag }}</span>
          <div class="ch-actions">
            <label class="ch-switch an-toggle" :title="ib.enabled ? '停用' : '启用'">
              <input
                type="checkbox"
                class="ch-switch-input"
                :checked="ib.enabled"
                :disabled="togglingKey === keyOf(ib)"
                @change="emit('toggle-enabled', ib)"
              />
              <span class="ch-switch-slider"></span>
            </label>
            <Button
              v-if="ib.protocol === 'hysteria'"
              size="sm"
              variant="ghost"
              :title="hopSupportedFor(ib) ? '端口跳跃（节点侧防火墙）' : `需升级 agent（≥ ${hopMinAgentVersion}）`"
              :disabled="!hopSupportedFor(ib)"
              @click="emit('hop', ib)"
            >
              <Icon name="activity" :size="16" />
            </Button>
            <Button
              size="sm"
              variant="ghost"
              title="给这条入站配中转转发"
              @click="emit('relay', ib)"
            >
              <Icon name="send" :size="16" />
            </Button>
            <Button size="sm" variant="ghost" title="分享连接参数" @click="emit('share', ib)">
              <Icon name="copy" :size="16" />
            </Button>
            <Button size="sm" variant="ghost" title="编辑" @click="emit('edit', ib)">
              <Icon name="edit" :size="16" />
            </Button>
            <Button size="sm" variant="ghost" title="删除" @click="emit('delete', ib)">
              <Icon name="trash" :size="16" />
            </Button>
          </div>
        </div>
      </div>
    </div>
  </div>
</div>
</template>

<style scoped src="@/assets/styles/pages/admin/Inbounds.css"></style>
