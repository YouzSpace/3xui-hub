<script setup>
/**
 * Modal.vue
 * - overlay + var(--bg-elevated) card
 * - var(--shadow-lg) + var(--radius-xl)
 */
import { onUnmounted, watch } from 'vue'
import Icon from '@/components/ui/Icon.vue'

/**
 * 弹窗打开时锁住背景滚动。
 *
 * 后台的实际滚动容器是布局里的 .al-content（body 本身不滚），所以两个都要锁；
 * 用模块级计数而不是每个实例自己 set/restore —— 弹窗可以叠加（详情里再开确认框），
 * 内层关掉时不能把外层还需要的锁解掉。
 */
const SCROLL_TARGETS = () => [document.body, document.querySelector('.al-content')].filter(Boolean)
const bodyOverflowLock = { count: 0, saved: [] }
const lockBody = () => {
  if (bodyOverflowLock.count === 0) {
    bodyOverflowLock.saved = SCROLL_TARGETS().map((el) => [el, el.style.overflow])
    bodyOverflowLock.saved.forEach(([el]) => (el.style.overflow = 'hidden'))
  }
  bodyOverflowLock.count += 1
}
const unlockBody = () => {
  if (bodyOverflowLock.count === 0) return
  bodyOverflowLock.count -= 1
  if (bodyOverflowLock.count === 0) {
    // 还原成原来的值（可能是空，也可能是布局自己设的 auto）
    bodyOverflowLock.saved.forEach(([el, prev]) => (el.style.overflow = prev || ''))
    bodyOverflowLock.saved = []
  }
}

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  title: { type: String, default: '' },
  persistent: { type: Boolean, default: false },
  width: { type: String, default: '480px' },
  // 叠放层级：默认 1000（普通页面弹窗）。嵌套场景（如「确认框叠在某个弹窗之上」）
  // 需要显式抬高，否则同层级下 DOM 靠后的弹窗会把确认框盖住。
  zIndex: { type: Number, default: 1000 },
})

const emit = defineEmits(['update:modelValue', 'close'])

// 打开锁滚动、关闭解锁；组件在打开状态下被卸载（路由切换）也要解
watch(
  () => props.modelValue,
  (open) => (open ? lockBody() : unlockBody()),
  { immediate: true },
)
onUnmounted(() => {
  if (props.modelValue) unlockBody()
})

const forceClose = () => {
  emit("update:modelValue", false)
  emit("close")
}

const close = () => {
  if (props.persistent) return
  emit('update:modelValue', false)
  emit('close')
}
</script>

<template>
  <Teleport to="body">
    <Transition name="ch-modal">
      <div v-if="modelValue" class="ch-modal-overlay" :style="{ zIndex }" @click.self="close">
        <div class="ch-modal-card" :style="{ maxWidth: width }" role="dialog" aria-modal="true">
          <div v-if="title || $slots.header" class="ch-modal-header">
            <slot name="header">
              <h3 class="ch-modal-title">{{ title }}</h3>
            </slot>
            <button class="ch-modal-close" type="button" aria-label="Close" @click="forceClose">
              <Icon name="x" :size="20" />
            </button>
          </div>
          <div class="ch-modal-body">
            <slot />
          </div>
          <div v-if="$slots.footer" class="ch-modal-footer">
            <slot name="footer" />
          </div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped src="@/assets/styles/components/ui/Modal.css"></style>
