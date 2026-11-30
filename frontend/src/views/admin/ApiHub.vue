<script setup>
/**
 * API 页（两层 tab，都是页面内切换，和「设置」那页同一套 AdminHub 样式）。
 *
 * 第一排：平台（独角兽 / 通用 OpenAPI / 以后加的）
 * 第二排：该平台的子页（对接方 / 订单 / 接口文档）
 *
 * 平台列表从后端读，后端加一个平台前台自动多一张卡，不用改这里。
 */
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import Icon from '@/components/ui/Icon.vue'
import { adminApi } from '@/api/admin'
import ApiClients from '@/views/admin/ApiClients.vue'
import ApiOrders from '@/views/admin/ApiOrders.vue'
import ApiDocs from '@/views/admin/ApiDocs.vue'

const route = useRoute()
const router = useRouter()

const platforms = ref([])
const loading = ref(true)

const SECTIONS = [
  { key: 'clients', label: '对接方', comp: ApiClients },
  { key: 'orders', label: '订单', comp: ApiOrders },
  { key: 'docs', label: '接口文档', comp: ApiDocs },
]

const activePlatform = computed(() => {
  const q = String(route.query.platform || '')
  return platforms.value.some((p) => p.key === q) ? q : (platforms.value[0]?.key || '')
})

const activeSection = computed(() => {
  const q = String(route.query.section || '')
  return SECTIONS.some((s) => s.key === q) ? q : SECTIONS[0].key
})

const currentPlatform = computed(() => platforms.value.find((p) => p.key === activePlatform.value) || null)
const currentComp = computed(() => SECTIONS.find((s) => s.key === activeSection.value)?.comp || null)

function switchPlatform(key) {
  // 切平台时子页回到第一个，避免「订单」tab 在没订单的平台上空着
  router.replace({ path: route.path, query: { ...route.query, platform: key, section: SECTIONS[0].key } })
}

function switchSection(key) {
  router.replace({ path: route.path, query: { ...route.query, section: key } })
}

async function load() {
  loading.value = true
  try {
    const data = await adminApi.apiPlatforms()
    platforms.value = Array.isArray(data) ? data : []
    // 地址栏里的平台非法时纠正过来
    const q = String(route.query.platform || '')
    if (platforms.value.length && !platforms.value.some((p) => p.key === q)) {
      router.replace({
        path: route.path,
        query: { ...route.query, platform: platforms.value[0].key, section: activeSection.value },
      })
    }
  } catch (e) {
    platforms.value = []
  } finally {
    loading.value = false
  }
}

onMounted(load)
watch(() => route.query.platform, (v) => { if (v) load() }, { immediate: false })
</script>

<template>
  <div class="hub api-hub">
    <div class="hub-head">
      <h1 class="hub-title">API</h1>
    </div>

    <!-- 第一排：平台 -->
    <div class="hub-tabs" role="tablist" aria-label="API 平台">
      <button
        v-for="p in platforms"
        :key="p.key"
        type="button"
        role="tab"
        class="hub-tab"
        :class="{ 'is-active': activePlatform === p.key }"
        :aria-selected="activePlatform === p.key"
        :data-test="`api-platform-${p.key}`"
        @click="switchPlatform(p.key)"
      >
        {{ p.label }}
        <span v-if="p.clients" class="api-hub-count">{{ p.clients }}</span>
      </button>
    </div>

    <!-- 第二排：该平台的子页（视觉上弱一级） -->
    <div v-if="currentPlatform" class="hub-tabs api-hub-sub" role="tablist" :aria-label="currentPlatform.label">
      <button
        v-for="s in SECTIONS"
        :key="s.key"
        type="button"
        role="tab"
        class="hub-tab"
        :class="{ 'is-active': activeSection === s.key }"
        :aria-selected="activeSection === s.key"
        :data-test="`api-section-${s.key}`"
        @click="switchSection(s.key)"
      >
        {{ s.label }}
      </button>
    </div>

    <div v-if="currentPlatform" class="api-hub-desc">
      <Icon name="info" :size="14" />
      <span>{{ currentPlatform.description }}</span>
    </div>

    <div class="hub-body">
      <component
        :is="currentComp"
        v-if="currentComp && currentPlatform"
        :key="activePlatform + ':' + activeSection"
        :platform="currentPlatform"
      />
      <p v-else-if="!loading" class="api-empty">还没有可用的平台</p>
    </div>
  </div>
</template>

<style scoped src="@/assets/styles/components/admin/AdminHub.css"></style>

<style scoped>
/*
  第二排是「当前平台内的子页」，必须一眼看出它从属于第一排：
  去掉第二条分隔线、缩小一档、整体缩进一点，只保留文字颜色和下划线表达选中。
*/
.api-hub-sub {
  margin-top: calc(var(--space-3) * -1);
  margin-bottom: var(--space-3);
  padding-left: 8px;
  border-bottom: 0;
}
.api-hub-sub .hub-tab {
  padding: 6px 10px;
  font-size: var(--text-xs);
  color: var(--text-muted);
}
.api-hub-sub .hub-tab.is-active {
  color: var(--text-primary);
  font-weight: 500;
}
.api-hub-count {
  margin-left: 4px;
  padding: 0 5px;
  border-radius: 999px;
  background: var(--bg-elevated);
  font-size: 11px;
  color: var(--text-muted);
}
.api-hub-desc {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 0 0 var(--space-2);
  font-size: var(--text-xs);
  color: var(--text-muted);
}
.api-empty {
  padding: var(--space-6) 0;
  text-align: center;
  color: var(--text-muted);
  font-size: var(--text-sm);
}
</style>
