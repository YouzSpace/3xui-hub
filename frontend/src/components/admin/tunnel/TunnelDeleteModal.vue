<script setup>
/**
 * 删除线路的二次确认。
 *
 * 后端删除线路是级联的（relay_tunnelDestroy → RelayTunnelDelete 在事务里
 * 删端口 + 规则 + 线路），所以这里必须把「会连带删掉什么」讲清楚：
 * 规则数取列表行上的 forward_count，入口端口数取 entry_nodes 上挂的端口总和。
 * 拿不到明细时只说明「会连带删除」，不编造数字。
 */
import { computed } from 'vue'
import Modal from '@/components/ui/Modal.vue'
import Button from '@/components/ui/Button.vue'
import Icon from '@/components/ui/Icon.vue'

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  tunnel: { type: Object, default: null },
  deleting: { type: Boolean, default: false },
})

const emit = defineEmits(['update:modelValue', 'confirm'])

const forwardCount = computed(() => {
  const n = props.tunnel?.forward_count
  return typeof n === 'number' && n >= 0 ? n : null
})

const close = () => emit('update:modelValue', false)
</script>

<template>
  <Modal
    :model-value="modelValue"
    title="删除线路"
    width="460px"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <div class="tn-del">
      <p class="tn-del-lead">
        即将删除线路「<strong>{{ tunnel?.name || '' }}</strong>」。
      </p>
      <div class="tn-del-warn">
        <Icon name="warning" :size="16" />
        <span>
          会<strong>连带删除</strong>该线路下的所有转发规则和入口端口，删除后无法恢复。
        </span>
      </div>
      <p v-if="forwardCount" class="tn-del-count">
        该线路下现有 <strong>{{ forwardCount }}</strong> 条转发规则，删除后这些规则的入口端口会一并释放。
      </p>
      <p v-else-if="forwardCount === 0" class="tn-del-count">该线路当前没有转发规则。</p>
      <p class="tn-del-hint">只想保留线路、暂停使用？编辑线路把它设为「停用」即可。</p>
    </div>

    <template #footer>
      <Button variant="secondary" size="sm" @click="close">取消</Button>
      <Button variant="danger" size="sm" :loading="deleting" data-test="tunnel-delete-confirm" @click="emit('confirm')">
        删除线路
      </Button>
    </template>
  </Modal>
</template>

<style scoped src="@/assets/styles/pages/admin/Tunnel.css"></style>
