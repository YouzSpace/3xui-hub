<script setup>
/**
 * RelayViewSwitch.vue — 中转页三视角切换（链路流 / 按入口 / 按落地）。
 *
 * 纯展示 + v-model，不发请求。选择由父页面持久化到 localStorage。
 */
import Icon from '@/components/ui/Icon.vue'

defineProps({
  modelValue: { type: String, default: 'flow', validator: (v) => ['flow', 'byEntry', 'byLanding'].includes(v) },
})

const emit = defineEmits(['update:modelValue'])

const MODES = [
  { key: 'flow', label: '链路流', icon: 'layers' },
  { key: 'byEntry', label: '按入口', icon: 'server' },
  { key: 'byLanding', label: '按落地', icon: 'globe' },
]
</script>

<template>
  <div class="rl-viewswitch" role="group" aria-label="视角切换">
    <button
      v-for="m in MODES"
      :key="m.key"
      type="button"
      class="rl-vbtn"
      :class="{ active: modelValue === m.key }"
      :aria-pressed="modelValue === m.key"
      @click="emit('update:modelValue', m.key)"
    >
      <Icon :name="m.icon" :size="15" /> {{ m.label }}
    </button>
  </div>
</template>

<style scoped src="@/assets/styles/components/admin/relay/RelayViewSwitch.css"></style>
