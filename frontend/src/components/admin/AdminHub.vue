<script setup>
/**
 * AdminHub：一级菜单的 tab 容器。
 *
 * 为什么需要它：侧栏原本有 29 个菜单项（5 个可折叠分组），页面里又有各自的 tab，
 * 两套层级叠在一起显得乱。这里把「同一类管理动作」收进一个页面 + 横向 tab，
 * 侧栏降到 9 项，页面内的 tab 是唯一的一层层级。
 *
 * 约定：
 *   - tab 用 ?section=xxx 表示，可直接分享/收藏；非法值回落到第一个 tab
 *     刻意不用 ?tab=：Codes / Appearance / XrayAdvanced 这些子页面自己就读 ?tab=
 *     表示「页内子 tab」，两边共用同一个参数会互相踩。
 *   - tab 切换用 replace 而不是 push：避免每切一次就多一条历史记录，
 *     浏览器「后退」应该回到上一个页面而不是上一个 tab
 *   - 内容区隐藏子页面自己的页面标题（.ch-page-title / .ch-desc），
 *     标题由容器统一给，避免出现「tab 下面又一个标题」
 */
import { computed, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'

const props = defineProps({
  title: { type: String, required: true },
  // [{ key, label, comp, badge? }]
  tabs: { type: Array, required: true },
})

const route = useRoute()
const router = useRouter()

const active = computed(() => {
  const q = String(route.query.section || '')
  return props.tabs.some((t) => t.key === q) ? q : props.tabs[0].key
})

const current = computed(() => props.tabs.find((t) => t.key === active.value)?.comp || null)

// 首次进入若带了非法 tab，把地址栏纠正过来（否则刷新后仍是错的）
watch(
  () => route.query.section,
  (q) => {
    if (q && !props.tabs.some((t) => t.key === String(q))) {
      router.replace({ path: route.path, query: { ...route.query, section: props.tabs[0].key } })
    }
  },
  { immediate: true }
)

const switchTab = (key) => {
  if (key === active.value) return
  router.replace({ path: route.path, query: { ...route.query, section: key } })
}
</script>

<template>
  <div class="hub">
    <div class="hub-head">
      <h1 class="hub-title">{{ title }}</h1>
    </div>

    <div class="hub-tabs" role="tablist" :aria-label="title">
      <button
        v-for="t in tabs"
        :key="t.key"
        type="button"
        role="tab"
        class="hub-tab"
        :class="{ 'is-active': active === t.key }"
        :aria-selected="active === t.key"
        :data-test="`hub-tab-${t.key}`"
        @click="switchTab(t.key)"
      >
        {{ t.label }}
      </button>
    </div>

    <!-- 子页面自带标题，这里统一隐藏，避免 tab 下再出现一个大标题 -->
    <div class="hub-body">
      <component :is="current" v-if="current" :key="active" />
    </div>
  </div>
</template>

<style scoped src="@/assets/styles/components/admin/AdminHub.css"></style>
