import { computed, ref } from 'vue'
import { defineStore } from 'pinia'
import { userApi } from '@/api/user'
import { flattenTutorialGroups, groupTutorials } from '@/utils/tutorialDocs'

export const useTutorialDocsStore = defineStore('tutorialDocs', () => {
  const docs = ref([])
  const loading = ref(false)
  const loaded = ref(false)
  const error = ref('')
  let pending = null

  const groups = computed(() => groupTutorials(docs.value))
  const orderedDocs = computed(() => flattenTutorialGroups(groups.value))

  const load = async (force = false) => {
    if (loaded.value && !force) return docs.value
    if (pending && !force) return pending
    loading.value = true
    error.value = ''
    pending = userApi.tutorials()
      .then((list) => {
        docs.value = Array.isArray(list) ? list : []
        loaded.value = true
        return docs.value
      })
      .catch((e) => {
        error.value = e?.message || '文档加载失败'
        if (!loaded.value) docs.value = []
        throw e
      })
      .finally(() => {
        loading.value = false
        pending = null
      })
    return pending
  }

  const invalidate = () => {
    loaded.value = false
    pending = null
  }

  const findById = (id) => docs.value.find((doc) => Number(doc.id) === Number(id)) || null

  return { docs, loading, loaded, error, groups, orderedDocs, load, invalidate, findById }
})
