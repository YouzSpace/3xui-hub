<script setup>
import { computed, inject, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useSiteConfigStore } from '@/stores/siteConfig'
import { useThemeStore } from '@/stores/theme'
import DocIcon from '@/components/user/docs/DocIcon.vue'
import DocItemIcon from '@/components/user/docs/DocItemIcon.vue'
import {
  categoryIconName,
  excerptFromMarkdown,
  flattenTutorialGroups,
  groupTutorials,
  normalizeCategory,
  searchTutorials,
} from '@/utils/tutorialDocs'

const props = defineProps({
  docs: { type: Array, default: () => [] },
  activeId: { type: [String, Number], default: null },
  pageTitle: { type: String, default: '使用文档' },
  toc: { type: Array, default: () => [] },
  loading: { type: Boolean, default: false },
  error: { type: String, default: '' },
})

const route = useRoute()
const router = useRouter()
const siteConfig = useSiteConfigStore()
const theme = useThemeStore()
const openAnnouncementInjected = inject('openAnnouncement', null)

const groups = computed(() => groupTutorials(props.docs))
const orderedDocs = computed(() => flattenTutorialGroups(groups.value))
const activeDoc = computed(() => {
  if (props.activeId == null) return null
  return props.docs.find((doc) => Number(doc.id) === Number(props.activeId)) || null
})
const activeCategory = computed(() => (activeDoc.value ? normalizeCategory(activeDoc.value.category) : ''))
const currentIndex = computed(() => {
  if (props.activeId == null) return -1
  return orderedDocs.value.findIndex((doc) => Number(doc.id) === Number(props.activeId))
})
const prevDoc = computed(() => (currentIndex.value > 0 ? orderedDocs.value[currentIndex.value - 1] : null))
const nextDoc = computed(() => (
  currentIndex.value >= 0 && currentIndex.value < orderedDocs.value.length - 1
    ? orderedDocs.value[currentIndex.value + 1]
    : null
))

const brandTitle = computed(() => {
  const title = siteConfig.title || 'ControlHub'
  return title.endsWith('文档') ? title : `${title} 文档中心`
})
const siteTitle = computed(() => siteConfig.title || 'ControlHub')
const hasAnnouncement = computed(() => !!(siteConfig.config.announcement || '').trim())

const expandedGroups = ref(new Set())
const isGroupExpanded = (category) => expandedGroups.value.has(category)
const toggleGroup = (category) => {
  const next = new Set(expandedGroups.value)
  if (next.has(category)) next.delete(category)
  else next.add(category)
  expandedGroups.value = next
}
const ensureActiveGroup = () => {
  if (!activeCategory.value) return
  if (expandedGroups.value.has(activeCategory.value)) return
  expandedGroups.value = new Set([...expandedGroups.value, activeCategory.value])
}
watch([activeCategory, () => props.docs.length], ensureActiveGroup, { immediate: true })

const narrow = ref(false)
const sidebarCollapsed = ref(false)
const mobileMenuOpen = ref(false)

const toggleSidebar = () => {
  if (narrow.value) {
    mobileMenuOpen.value = !mobileMenuOpen.value
    return
  }
  sidebarCollapsed.value = !sidebarCollapsed.value
  try {
    localStorage.setItem('doc-shell-sidebar-collapsed', String(sidebarCollapsed.value))
  } catch (e) {
    // localStorage 不可用时仅保留本次状态
  }
}

const closeMobileMenu = () => {
  mobileMenuOpen.value = false
}

let drawerTouchStart = null
const onDrawerTouchStart = (event) => {
  const touch = event.touches?.[0]
  drawerTouchStart = touch ? { x: touch.clientX, y: touch.clientY } : null
}
const onDrawerTouchEnd = (event) => {
  if (!drawerTouchStart) return
  const touch = event.changedTouches?.[0]
  const start = drawerTouchStart
  drawerTouchStart = null
  if (!touch) return
  const dx = touch.clientX - start.x
  const dy = touch.clientY - start.y
  if (dx < -60 && Math.abs(dy) < 48) closeMobileMenu()
}

let narrowMedia = null
const syncNarrow = (event) => {
  narrow.value = event?.matches ?? narrowMedia?.matches ?? false
  if (!narrow.value) mobileMenuOpen.value = false
}

const openAnnouncement = () => {
  if (typeof openAnnouncementInjected === 'function') {
    openAnnouncementInjected()
    return
  }
  router.push({ name: 'user-announcement' })
}

const activeTocId = ref('')
const scrollToHeading = (id) => {
  const target = document.getElementById(id)
  if (target) target.scrollIntoView({ behavior: 'smooth', block: 'start' })
  activeTocId.value = id
}

let ticking = false
const updateActiveToc = () => {
  if (!props.toc.length) {
    activeTocId.value = ''
    return
  }
  if (window.innerHeight + window.scrollY >= document.documentElement.scrollHeight - 2) {
    activeTocId.value = props.toc[props.toc.length - 1].id
    return
  }
  let current = props.toc[0].id
  for (const item of props.toc) {
    const el = document.getElementById(item.id)
    if (el && el.getBoundingClientRect().top <= 112) current = item.id
  }
  activeTocId.value = current
}
const onScroll = () => {
  if (ticking) return
  ticking = true
  requestAnimationFrame(() => {
    ticking = false
    updateActiveToc()
  })
}

const searchOpen = ref(false)
const searchQuery = ref('')
const searchActiveIndex = ref(0)
const searchInputRef = ref(null)
const searchResults = computed(() => {
  const query = searchQuery.value.trim()
  if (query) return searchTutorials(props.docs, query)
  return orderedDocs.value.slice(0, 12).map((doc) => ({
    ...doc,
    excerpt: excerptFromMarkdown(doc.content, 100),
  }))
})

const openSearch = () => {
  searchOpen.value = true
  mobileMenuOpen.value = false
  searchActiveIndex.value = 0
  nextTick(() => searchInputRef.value?.focus())
}
const closeSearch = () => {
  searchOpen.value = false
  searchQuery.value = ''
  searchActiveIndex.value = 0
}
const selectSearchResult = (doc) => {
  if (!doc) return
  closeSearch()
  router.push(`/dashboard/tutorial/${doc.id}`)
}
const onSearchKeydown = (event) => {
  const total = searchResults.value.length
  if (event.key === 'ArrowDown' && total) {
    event.preventDefault()
    searchActiveIndex.value = (searchActiveIndex.value + 1) % total
  } else if (event.key === 'ArrowUp' && total) {
    event.preventDefault()
    searchActiveIndex.value = (searchActiveIndex.value - 1 + total) % total
  } else if (event.key === 'Enter' && total) {
    event.preventDefault()
    selectSearchResult(searchResults.value[searchActiveIndex.value])
  }
}
watch(searchQuery, () => {
  searchActiveIndex.value = 0
})
watch(searchResults, (results) => {
  if (searchActiveIndex.value >= results.length) searchActiveIndex.value = 0
})

const onGlobalKeydown = (event) => {
  const key = event.key.toLowerCase()
  if ((event.ctrlKey || event.metaKey) && key === 'k') {
    event.preventDefault()
    searchOpen.value ? closeSearch() : openSearch()
    return
  }
  if (event.key === 'Escape' && searchOpen.value) {
    closeSearch()
    return
  }
  if (event.key === 'Escape' && mobileMenuOpen.value) {
    closeMobileMenu()
    return
  }
  const target = event.target
  const isTyping = target instanceof HTMLElement && (
    target.tagName === 'INPUT' || target.tagName === 'TEXTAREA' || target.tagName === 'SELECT' || target.isContentEditable
  )
  if (event.key === '/' && !isTyping && !searchOpen.value) {
    event.preventDefault()
    openSearch()
  }
}

watch(
  () => route.fullPath,
  () => {
    mobileMenuOpen.value = false
    closeSearch()
    window.scrollTo({ top: 0, left: 0, behavior: 'auto' })
  }
)
watch(
  () => props.toc,
  () => nextTick(updateActiveToc),
  { deep: true }
)
watch([searchOpen, mobileMenuOpen], ([search, menu]) => {
  document.body.style.overflow = search || (narrow.value && menu) ? 'hidden' : ''
})

onMounted(() => {
  if (typeof window !== 'undefined' && window.matchMedia) {
    narrowMedia = window.matchMedia('(max-width: 768px)')
    syncNarrow(narrowMedia)
    if (narrowMedia.addEventListener) narrowMedia.addEventListener('change', syncNarrow)
    else narrowMedia.addListener(syncNarrow)
  }
  try {
    sidebarCollapsed.value = localStorage.getItem('doc-shell-sidebar-collapsed') === 'true'
  } catch (e) {
    sidebarCollapsed.value = false
  }
  window.addEventListener('keydown', onGlobalKeydown)
  window.addEventListener('scroll', onScroll, { passive: true })
  updateActiveToc()
  siteConfig.fetch()
})

onBeforeUnmount(() => {
  if (narrowMedia) {
    if (narrowMedia.removeEventListener) narrowMedia.removeEventListener('change', syncNarrow)
    else narrowMedia.removeListener(syncNarrow)
  }
  window.removeEventListener('keydown', onGlobalKeydown)
  window.removeEventListener('scroll', onScroll)
  document.body.style.overflow = ''
})
</script>

<template>
  <div
    class="doc-shell"
    :class="{
      'doc-shell--collapsed': sidebarCollapsed,
      'doc-shell--mobile-open': mobileMenuOpen,
    }"
  >
    <a href="#doc-main-content" class="doc-skip-link">跳到正文</a>

    <aside class="doc-sidebar" aria-label="文档导航">
      <div class="doc-sidebar-header">
        <RouterLink to="/dashboard/tutorials" class="doc-brand">
          <span class="doc-brand-mark">
            <img v-if="siteConfig.logo" :src="siteConfig.logo" alt="" class="doc-brand-img" />
            <DocIcon v-else name="bookOpen" :size="18" />
          </span>
          <span>{{ brandTitle }}</span>
        </RouterLink>
        <button
          type="button"
          class="doc-mobile-menu-btn"
          :aria-label="mobileMenuOpen ? '关闭文档导航' : '打开文档导航'"
          :aria-expanded="mobileMenuOpen"
          @click="toggleSidebar"
        >
          <DocIcon :name="mobileMenuOpen ? 'x' : 'menu'" :size="20" />
        </button>
      </div>

      <div
        class="doc-sidebar-body"
        @touchstart.passive="onDrawerTouchStart"
        @touchend.passive="onDrawerTouchEnd"
      >
        <div class="doc-drawer-head">
          <RouterLink to="/dashboard/tutorials" class="doc-brand" @click="closeMobileMenu">
            <span class="doc-brand-mark">
              <img v-if="siteConfig.logo" :src="siteConfig.logo" alt="" class="doc-brand-img" />
              <DocIcon v-else name="bookOpen" :size="18" />
            </span>
            <span>{{ brandTitle }}</span>
          </RouterLink>
          <button
            type="button"
            class="doc-drawer-close"
            aria-label="关闭文档导航"
            @click="closeMobileMenu"
          >
            <DocIcon name="x" :size="20" />
          </button>
        </div>

        <div class="doc-sidebar-options">
          <button type="button" class="doc-search-trigger" aria-label="搜索文档" @click="openSearch">
            <DocIcon name="search" :size="15" />
            <span class="doc-search-label">搜索</span>
            <span class="doc-search-keys"><kbd>Ctrl</kbd><kbd>K</kbd></span>
          </button>
        </div>

        <nav class="doc-sidebar-nav" aria-label="文档分类">
          <ul>
            <li>
              <RouterLink
                to="/dashboard/tutorials"
                class="doc-nav-item doc-nav-home"
                :class="{ active: activeId == null }"
              >
                <DocIcon name="home" :size="18" colorful />
                <span class="doc-nav-title">文档首页</span>
              </RouterLink>
            </li>
            <li
              v-for="group in groups"
              :key="group.label"
              class="doc-nav-group"
              :class="{ expanded: isGroupExpanded(group.label), 'has-active': activeCategory === group.label }"
            >
              <button
                type="button"
                class="doc-nav-label"
                :aria-expanded="isGroupExpanded(group.label)"
                @click="toggleGroup(group.label)"
              >
                <DocIcon :name="categoryIconName(group.label)" :size="18" colorful />
                <span class="doc-nav-title">{{ group.label }}</span>
                <span class="doc-nav-chevron">
                  <DocIcon name="chevronRight" :size="14" />
                </span>
              </button>
              <ul v-show="isGroupExpanded(group.label)" class="doc-submenu">
                <li v-for="doc in group.items" :key="doc.id">
                  <RouterLink
                    :to="`/dashboard/tutorial/${doc.id}`"
                    class="doc-nav-item doc-nav-child"
                    :class="{ active: Number(activeId) === Number(doc.id) }"
                  >
                    <DocItemIcon :doc="doc" :size="16" colorful />
                    <span class="doc-nav-title">{{ doc.title }}</span>
                  </RouterLink>
                </li>
              </ul>
            </li>
          </ul>
        </nav>

        <div class="doc-sidebar-bottom">
          <RouterLink to="/dashboard" class="doc-nav-item doc-nav-back">
            <DocIcon name="logOut" :size="17" />
            <span class="doc-nav-title">返回 {{ siteTitle }} 控制台</span>
            <DocIcon name="externalLink" :size="14" />
          </RouterLink>
        </div>
      </div>
    </aside>

    <div
      v-if="narrow && mobileMenuOpen"
      class="doc-drawer-backdrop"
      aria-hidden="true"
      @click="closeMobileMenu"
    ></div>

    <div class="doc-main-wrapper">
      <header class="doc-page-header">
        <div class="doc-header-left">
          <button
            type="button"
            class="doc-sidebar-toggle"
            :aria-label="narrow ? (mobileMenuOpen ? '关闭导航' : '打开导航') : (sidebarCollapsed ? '展开侧栏' : '折叠侧栏')"
            :title="narrow ? '导航' : (sidebarCollapsed ? '展开侧栏' : '折叠侧栏')"
            @click="toggleSidebar"
          >
            <DocIcon
              :name="narrow ? 'menu' : 'chevronLeft'"
              :size="17"
            />
          </button>
          <div class="doc-header-titles">
            <span class="doc-header-title">{{ pageTitle }}</span>
          </div>
        </div>
        <div class="doc-header-right">
          <button
            type="button"
            class="doc-header-icon-btn"
            :aria-label="theme.isDark ? '切换浅色主题' : '切换深色主题'"
            :title="theme.isDark ? '切换浅色主题' : '切换深色主题'"
            @click="theme.toggle()"
          >
            <DocIcon :name="theme.isDark ? 'sun' : 'moon'" :size="17" />
          </button>
          <button
            v-if="hasAnnouncement"
            type="button"
            class="doc-header-icon-btn"
            aria-label="查看公告"
            title="查看公告"
            @click="openAnnouncement"
          >
            <DocIcon name="bell" :size="17" />
          </button>
          <RouterLink to="/dashboard" class="doc-header-console-btn">
            返回控制台
          </RouterLink>
        </div>
      </header>

      <div class="doc-content-area">
        <div class="doc-content-layout">
          <main id="doc-main-content" class="doc-main-content">
            <div class="doc-breadcrumbs-row">
              <nav class="doc-breadcrumbs" aria-label="面包屑">
                <RouterLink to="/dashboard/tutorials">文档</RouterLink>
                <template v-if="activeCategory">
                  <span class="doc-breadcrumb-sep">/</span>
                  <span>{{ activeCategory }}</span>
                </template>
                <span class="doc-breadcrumb-sep">/</span>
                <span class="active">{{ pageTitle }}</span>
              </nav>
            </div>

            <div v-if="loading" class="doc-state">
              <span class="doc-state-spinner" aria-hidden="true"></span>
              <span>加载中...</span>
            </div>
            <div v-else-if="error" class="doc-state doc-state--error">{{ error }}</div>
            <slot v-else></slot>

            <nav v-if="prevDoc || nextDoc" class="doc-pagination" aria-label="相邻文档">
              <RouterLink
                v-if="prevDoc"
                :to="`/dashboard/tutorial/${prevDoc.id}`"
                class="doc-page-nav doc-page-nav--prev"
              >
                <span class="doc-page-nav-label">上一篇</span>
                <span class="doc-page-nav-title">
                  <DocIcon name="chevronLeft" :size="15" />
                  {{ prevDoc.title }}
                </span>
              </RouterLink>
              <span v-else></span>
              <RouterLink
                v-if="nextDoc"
                :to="`/dashboard/tutorial/${nextDoc.id}`"
                class="doc-page-nav doc-page-nav--next"
              >
                <span class="doc-page-nav-label">下一篇</span>
                <span class="doc-page-nav-title">
                  {{ nextDoc.title }}
                  <DocIcon name="chevronRight" :size="15" />
                </span>
              </RouterLink>
            </nav>
          </main>

          <aside v-if="toc.length" class="doc-toc">
            <div class="doc-toc-title">本页目录</div>
            <nav class="doc-toc-list" aria-label="本页目录">
              <a
                v-for="item in toc"
                :key="item.id"
                :href="`#${item.id}`"
                class="doc-toc-link"
                :class="[
                  `doc-toc-level-${Math.min(item.level || 2, 4)}`,
                  { active: activeTocId === item.id },
                ]"
                @click.prevent="scrollToHeading(item.id)"
              >
                {{ item.text }}
              </a>
            </nav>
          </aside>
        </div>
      </div>
    </div>

    <Teleport to="body">
      <div v-if="searchOpen" class="doc-search-modal" role="dialog" aria-modal="true" aria-label="搜索文档" @click.self="closeSearch">
        <div class="doc-search-panel">
          <div class="doc-search-input-row">
            <DocIcon name="search" :size="20" />
            <input
              ref="searchInputRef"
              v-model="searchQuery"
              type="search"
              class="doc-search-input"
              placeholder="搜索文档标题、分类或正文…"
              autocomplete="off"
              @keydown="onSearchKeydown"
            />
            <button type="button" class="doc-search-close" aria-label="关闭搜索" @click="closeSearch">
              <DocIcon name="x" :size="18" />
            </button>
          </div>
          <div class="doc-search-results">
            <button
              v-for="(doc, index) in searchResults"
              :key="doc.id"
              type="button"
              class="doc-search-result"
              :class="{ active: index === searchActiveIndex }"
              @mouseenter="searchActiveIndex = index"
              @click="selectSearchResult(doc)"
            >
              <span class="doc-search-result-icon">
                <DocItemIcon :doc="doc" :size="20" colorful />
              </span>
              <span class="doc-search-result-main">
                <span class="doc-search-result-head">
                  <strong>{{ doc.title }}</strong>
                  <small>{{ normalizeCategory(doc.category) }}</small>
                </span>
                <span class="doc-search-result-excerpt">{{ doc.excerpt }}</span>
              </span>
              <DocIcon name="chevronRight" :size="16" />
            </button>
            <div v-if="!searchResults.length" class="doc-search-empty">
              {{ searchQuery ? '没有找到匹配的文档' : '暂无文档' }}
            </div>
          </div>
          <div class="doc-search-foot">
            <span><kbd>↑</kbd><kbd>↓</kbd> 选择</span>
            <span><kbd>Enter</kbd> 打开</span>
            <span><kbd>Esc</kbd> 关闭</span>
          </div>
        </div>
      </div>
    </Teleport>
  </div>
</template>

<style src="@/assets/styles/pages/user/DocsShell.css"></style>
