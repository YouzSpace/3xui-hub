<script setup>
/**
 * Cloudflare Turnstile 人机验证。
 *
 * 用显式渲染（`turnstile.render()`）而不是 class 自动扫描：
 * 本项目是 SPA，页面切换后 widget 需要手动重建，隐式渲染管不了这种情况。
 *
 * 用法：
 *   <Turnstile v-if="turnstileSiteKey" v-model="turnstileToken" :site-key="turnstileSiteKey" />
 *   <button :disabled="!turnstileToken">提交</button>
 *
 * token 一次性、5 分钟过期。提交失败后调用 reset() 拿新的，
 * 否则重复提交会被 CF 判成 timeout-or-duplicate。
 */
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useThemeStore } from '@/stores/theme'

const props = defineProps({
  siteKey: { type: String, required: true },
  modelValue: { type: String, default: '' },
  /** 中国域名 widget 要换成 challenges.cloudflare-cn.com，由调用方传。 */
  baseUrl: { type: String, default: 'https://challenges.cloudflare.com' },
  size: { type: String, default: 'flexible' }, // normal | compact | flexible
})

const emit = defineEmits(['update:modelValue', 'expired', 'error'])

const theme = useThemeStore()
const container = ref(null)
const widgetId = ref(null)
let scriptPromise = null

/** 全局只加载一次脚本；多个页面各挂一个 widget 也不重复下载。 */
function loadScript() {
  if (window.turnstile) return Promise.resolve(window.turnstile)
  if (scriptPromise) return scriptPromise

  scriptPromise = new Promise((resolve, reject) => {
    const src = `${props.baseUrl}/turnstile/v0/api.js?render=explicit`
    // 已经有人插过同地址的标签就等它加载完，不重复插
    const existing = document.querySelector(`script[src="${src}"]`)
    if (existing) {
      existing.addEventListener('load', () => resolve(window.turnstile))
      existing.addEventListener('error', reject)
      return
    }
    const s = document.createElement('script')
    s.src = src
    s.async = true
    s.defer = true
    s.onload = () => resolve(window.turnstile)
    s.onerror = () => reject(new Error('turnstile script load failed'))
    document.head.appendChild(s)
  })
  return scriptPromise
}

function renderWidget() {
  if (!container.value || !window.turnstile || widgetId.value !== null) return
  widgetId.value = window.turnstile.render(container.value, {
    sitekey: props.siteKey,
    theme: theme.isDark ? 'dark' : 'light',
    size: props.size,
    callback: (token) => emit('update:modelValue', token),
    'expired-callback': () => {
      emit('update:modelValue', '')
      emit('expired')
    },
    'error-callback': () => {
      emit('update:modelValue', '')
      emit('error')
    },
  })
}

/** 提交失败后必须重置：token 已消耗，不换新的下一次必然被拒。 */
function reset() {
  emit('update:modelValue', '')
  if (window.turnstile && widgetId.value !== null) {
    window.turnstile.reset(widgetId.value)
  }
}

onMounted(async () => {
  try {
    await loadScript()
    renderWidget()
  } catch (e) {
    // 脚本挂了不能把登录页卡死：报个错，让调用方决定要不要放行
    emit('error', e)
  }
})

// 主题切换后重建 widget，否则深色页面里挂个白框
watch(
  () => theme.isDark,
  () => {
    if (!window.turnstile || widgetId.value === null) return
    window.turnstile.remove(widgetId.value)
    widgetId.value = null
    emit('update:modelValue', '')
    renderWidget()
  },
)

onBeforeUnmount(() => {
  if (window.turnstile && widgetId.value !== null) {
    window.turnstile.remove(widgetId.value)
    widgetId.value = null
  }
})

defineExpose({ reset })
</script>

<template>
  <div ref="container" class="ch-turnstile" />
</template>

<style scoped>
.ch-turnstile {
  /* widget 是 iframe，宽度由 CF 控制；这里只保证不撑破父容器 */
  max-width: 100%;
  min-height: 65px;
}
</style>
