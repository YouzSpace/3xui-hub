<script setup>
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { userApi } from '@/api/user'
import { useTutorialDocsStore } from '@/stores/tutorialDocs'
import DocsShell from '@/components/user/docs/DocsShell.vue'
import DocIcon from '@/components/user/docs/DocIcon.vue'
import DocItemIcon from '@/components/user/docs/DocItemIcon.vue'
import { formatTutorialDate, normalizeCategory, renderTutorialMarkdown } from '@/utils/tutorialDocs'

const route = useRoute()
const store = useTutorialDocsStore()
const tutorial = ref(null)
const loading = ref(true)

const rendered = computed(() => renderTutorialMarkdown(tutorial.value?.content || '', {
  omitLeadingTitle: tutorial.value?.title || '',
}))
const pageTitle = computed(() => tutorial.value?.title || '使用文档')

const activeDoc = computed(() => store.findById(route.params.id))
const activeCategory = computed(() => {
  const category = tutorial.value?.category || activeDoc.value?.category
  return category ? normalizeCategory(category) : ''
})

const toc = computed(() => {
  if (!tutorial.value) return []
  return [
    { id: 'tutorial-page-title', text: tutorial.value.title, level: 2 },
    ...rendered.value.headings,
  ]
})

const shellError = computed(() => (!loading.value && !tutorial.value ? '教程不存在或已下架' : ''))

const loadTutorial = async (id) => {
  loading.value = true
  tutorial.value = null
  try {
    tutorial.value = await userApi.tutorial(id)
  } catch (e) {
    tutorial.value = null
  } finally {
    loading.value = false
  }
}

watch(
  () => route.params.id,
  (id) => {
    if (id != null) loadTutorial(id)
  },
  { immediate: true }
)

onMounted(() => {
  store.load().catch(() => {})
})
</script>

<template>
  <DocsShell
    :docs="store.docs"
    :active-id="route.params.id"
    :page-title="pageTitle"
    :toc="toc"
    :loading="loading"
    :error="shellError"
  >
    <article v-if="tutorial" class="tut-doc">
      <h1 id="tutorial-page-title" class="doc-article-title">
        <DocItemIcon
          v-if="tutorial.icon"
          :doc="tutorial"
          :size="32"
          colorful
          class="doc-article-title-icon"
        />
        <span>{{ tutorial.title }}</span>
      </h1>
      <div v-if="formatTutorialDate(tutorial.created_at) || activeCategory" class="doc-article-meta">
        <DocIcon name="clock" :size="14" />
        <span v-if="formatTutorialDate(tutorial.created_at)">
          {{ formatTutorialDate(tutorial.created_at) }}
        </span>
        <template v-if="activeCategory">
          <span aria-hidden="true">·</span>
          <DocIcon name="folder" :size="14" />
          <span>{{ activeCategory }}</span>
        </template>
      </div>
      <div class="doc-markdown" v-html="rendered.html"></div>
    </article>
  </DocsShell>
</template>

<style scoped src="@/assets/styles/pages/user/TutorialDetail.css"></style>
