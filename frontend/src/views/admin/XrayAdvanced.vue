<script setup>
/**
 * Admin · Xray 高级配置（容器页）。
 *
 * 把原来侧栏里四个平级菜单（入站 / 出站 / 路由 / WARP）收成一个入口，
 * 进去用顶部 Tab 切换 —— 侧栏不再被技术配置项占满。
 *
 * 四个子页面原样复用（各自带节点选择器与保存逻辑），这里只做切换，
 * 不做状态共享：切 Tab 重建组件，避免上一个 Tab 的选中节点串到下一个。
 * 当前 Tab 记在 URL（?tab=），刷新和分享都停在同一个页签。
 */
import { computed } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import XrayOutbounds from './XrayOutbounds.vue'
import XrayRouting from './XrayRouting.vue'
import XrayWarp from './XrayWarp.vue'
import TemplatePanel from './xray/TemplatePanel.vue'

const route = useRoute()
const router = useRouter()

const tabs = [
  // 入站已提成一级「节点」页（三视图 + 五维筛选 + 排序）：这里不再保留第二份，
  // 只留一个迁移引导，避免同一份入站维护两套交互。
  { key: 'inbounds', label: '入站', comp: null },
  { key: 'outbounds', label: '出站', comp: XrayOutbounds },
  { key: 'routing', label: '路由', comp: XrayRouting },
  { key: 'warp', label: 'WARP', comp: XrayWarp },
  // 配置模板：与节点无关的标准入站/出站/路由，一次套用到多台 xray 节点（#地区功能-20）
  { key: 'templates', label: '配置模板', comp: TemplatePanel },
]

const active = computed(() => {
  const key = String(route.query.tab || 'inbounds')
  return tabs.some((t) => t.key === key) ? key : 'inbounds'
})

const current = computed(() => tabs.find((t) => t.key === active.value)?.comp)
// 入站 tab 已迁移到「节点」页：保留 tab 但只给引导，不再渲染第二份入站管理。
const movedToInbounds = computed(() => active.value === 'inbounds')

const switchTab = (key) => {
  if (key === active.value) return
  // 保留其它 query（如 relay=1、node=xx）：子页面会读它们决定初始状态
  router.replace({ path: '/admin/nodes/xray', query: { ...route.query, tab: key } }).catch(() => {})
}
</script>

<template>
  <div class="xa">
    <div class="xa-tabs" role="tablist">
      <button
        v-for="t in tabs"
        :key="t.key"
        class="xa-tab"
        :class="{ 'is-active': active === t.key }"
        type="button"
        role="tab"
        :aria-selected="active === t.key"
        @click="switchTab(t.key)"
      >
        {{ t.label }}
      </button>
    </div>

    <div v-if="movedToInbounds" class="xa-moved">
      <h2 class="xa-moved-title">入站已迁移到「节点」</h2>
      <p class="xa-moved-desc">
        入站管理现在是侧栏独立的一级页面：三视图（卡片 / 表格 / 列表）、按服务器 / 地区 / 协议 /
        是否中转 / 运行状态筛选，以及按名称 / 端口排序都在那里。
      </p>
      <router-link to="/admin/inbounds" class="xa-moved-link">前往「节点」页</router-link>
    </div>
    <component :is="current" v-else :key="active" />
  </div>
</template>

<style scoped src="@/assets/styles/pages/admin/XrayAdvanced.css"></style>
