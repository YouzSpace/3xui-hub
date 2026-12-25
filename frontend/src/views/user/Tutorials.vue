<script setup>
import { computed, onMounted } from 'vue'
import DocsShell from '@/components/user/docs/DocsShell.vue'
import DocIcon from '@/components/user/docs/DocIcon.vue'
import DocItemIcon from '@/components/user/docs/DocItemIcon.vue'
import { useTutorialDocsStore } from '@/stores/tutorialDocs'
import {
  categoryIconName,
  excerptFromMarkdown,
  formatTutorialDate,
  slugifyHeading,
} from '@/utils/tutorialDocs'

const store = useTutorialDocsStore()

const docs = computed(() => store.docs)
const loading = computed(() => !store.loaded && store.loading)
const shellError = computed(() => (!store.loaded ? store.error : ''))

const groupEntries = computed(() => store.groups.map((group, index) => ({
  ...group,
  anchor: `doc-category-${index + 1}-${slugifyHeading(group.label) || 'group'}`,
})))

const totalDocs = computed(() => docs.value.length)
const totalGroups = computed(() => groupEntries.value.length)

const toc = computed(() => {
  if (!groupEntries.value.length) return []
  return [
    { id: 'tutorials-overview', text: '使用文档', level: 2 },
    ...groupEntries.value.map((group) => ({
      id: group.anchor,
      text: group.label,
      level: 2,
    })),
  ]
})

const load = () => store.load().catch(() => {})
onMounted(load)
</script>

<template>
  <DocsShell
    :docs="docs"
    :page-title="'使用文档'"
    :toc="toc"
    :loading="loading"
    :error="shellError"
  >
    <div v-if="groupEntries.length" class="tdh">
      <header class="tdh-head">
        <h1 id="tutorials-overview" class="doc-article-title">使用文档</h1>
        <div class="tdh-summary">
          <span>{{ totalGroups }} 个分类</span>
          <span aria-hidden="true">·</span>
          <span>{{ totalDocs }} 篇文档</span>
        </div>
      </header>

      <section
        v-for="group in groupEntries"
        :id="group.anchor"
        :key="group.label"
        class="tdh-section"
      >
        <div class="tdh-section-head">
          <span class="tdh-section-icon">
            <DocIcon :name="categoryIconName(group.label)" :size="22" colorful />
          </span>
          <h2 class="tdh-section-title">{{ group.label }}</h2>
          <span class="tdh-section-count">{{ group.items.length }}</span>
        </div>

        <div class="tdh-grid">
          <RouterLink
            v-for="doc in group.items"
            :key="doc.id"
            :to="`/dashboard/tutorial/${doc.id}`"
            class="tdh-card"
          >
            <span class="tdh-card-icon">
              <DocItemIcon :doc="doc" :size="26" colorful />
            </span>
            <span class="tdh-card-main">
              <span class="tdh-card-title-row">
                <strong class="tdh-card-title">{{ doc.title }}</strong>
                <DocIcon name="arrowRight" :size="16" class="tdh-card-arrow" />
              </span>
              <span v-if="excerptFromMarkdown(doc.content, 92)" class="tdh-card-excerpt">
                {{ excerptFromMarkdown(doc.content, 92) }}
              </span>
              <span v-if="formatTutorialDate(doc.created_at)" class="tdh-card-meta">
                <DocIcon name="clock" :size="13" />
                {{ formatTutorialDate(doc.created_at) }}
              </span>
            </span>
          </RouterLink>
        </div>
      </section>
    </div>

    <div v-else class="tdh-empty">暂无文档，敬请期待。</div>
  </DocsShell>
</template>

<style scoped src="@/assets/styles/pages/user/Tutorials.css"></style>
