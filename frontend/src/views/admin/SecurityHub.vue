<script setup>
/**
 * 安全：人机验证 / 限流规则 / 管理员路径。
 *
 * 二级 tab 的实现与 Email.vue 完全一致（同一套 email-tabs / email-tab 类名与样式），
 * 状态存 ?tab=，刷新 / 收藏后不丢；外层一级 tab 由 AdminHub 用 ?section=security 承载。
 * 人机验证直接复用 Captcha.vue，不复制代码。
 */
import { ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import Captcha from '@/views/admin/Captcha.vue'
import RateLimit from '@/views/admin/RateLimit.vue'
import AdminPath from '@/views/admin/AdminPath.vue'

const tabs = [
  { key: 'captcha', label: '人机验证', comp: Captcha },
  { key: 'rate', label: '限流规则', comp: RateLimit },
  { key: 'path', label: '管理员路径', comp: AdminPath },
]
const TAB_KEYS = tabs.map((t) => t.key)

const route = useRoute()
const router = useRouter()
const tab = ref(TAB_KEYS.includes(route.query.tab) ? route.query.tab : 'captcha')

const switchTab = (key) => {
  if (tab.value === key) return
  tab.value = key
  router.replace({ query: { ...route.query, tab: key } })
}
</script>

<template>
  <div class="security-hub">
    <div class="email-tabs">
      <button
        v-for="t in tabs"
        :key="t.key"
        type="button"
        class="email-tab"
        :class="{ 'email-tab--active': tab === t.key }"
        :data-test="`security-tab-${t.key}`"
        @click="switchTab(t.key)"
      >
        {{ t.label }}
      </button>
    </div>

    <component :is="tab === 'captcha' ? Captcha : tab === 'rate' ? RateLimit : AdminPath" :key="tab" />
  </div>
</template>

<style scoped>
/* 与 Email.vue 的二级 tab 同一样式（类名相同，颜色只用主题 token） */
.security-hub {
  display: flex;
  flex-direction: column;
  min-width: 0;
}
.email-tabs {
  display: flex;
  gap: var(--space-1);
  margin-bottom: var(--space-5);
  border-bottom: 1px solid var(--border-subtle);
  overflow-x: auto;
}
.email-tab {
  flex: 0 0 auto;
  padding: var(--space-2) var(--space-3);
  font-size: var(--text-sm);
  font-weight: var(--font-medium);
  color: var(--text-secondary);
  background: none;
  border: none;
  border-bottom: 2px solid transparent;
  cursor: pointer;
  white-space: nowrap;
  transition: color 0.15s, border-color 0.15s;
}
.email-tab:hover { color: var(--text-primary); }
.email-tab--active {
  color: var(--accent, #0d9488);
  border-bottom-color: var(--accent, #0d9488);
}
</style>
