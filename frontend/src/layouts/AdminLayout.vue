<script setup>
/**
 * AdminLayout — 后台外壳：侧栏（展开 256px / 折叠 64px）+ 顶栏 + 主区。
 * 排版对齐参考项目的 admin layout：
 *   侧栏 sticky h-screen，折叠态 w-16、展开 w-64，宽度过渡 300ms；
 *   品牌区 py-6 px-6（折叠态 px-2），标题 20px semibold + 12px muted 副标题；
 *   导航区 px-3，菜单项 px-3 py-2 / 圆角 8px / 14px，图标 16px（子项 14px）；
 *   分组按钮可折叠，子项缩进 pl-9（36px）；
 *   底部 border-t + 版本行 + 折叠按钮；
 *   顶栏 px-4/8 py-3/4 border-b，主区 px-4 py-4 / md:px-8 md:py-6；
 *   窗口 < 1280px 自动折叠（用户手动切换过则以用户选择为准）。
 * Toast provide 在此（design M12.2）。
 */
import { ref, computed, provide, onMounted, onBeforeUnmount } from 'vue'
import { RouterLink, useRouter, useRoute } from 'vue-router'
import Icon from '@/components/ui/Icon.vue'
import Button from '@/components/ui/Button.vue'
import ThemeToggle from '@/components/ui/ThemeToggle.vue'
import { useToast } from '@/components/ui/Toast.vue'
import { useAdminStore } from '@/stores/admin'
import { useSiteConfigStore } from '@/stores/siteConfig'
import { adminApi } from '@/api/admin'
import { applyPanelColors, clearPanelColors } from '@/utils/panelColors'
import { adminUrl } from '@/utils/adminPath'
import { useNavPill } from '@/composables/useNavPill'

provide('toast', useToast())

const admin = useAdminStore()
const siteConfig = useSiteConfigStore()
const router = useRouter()
const route = useRoute()
// 侧栏滑动选中块：一个色块跟着当前菜单滑动，而不是每项各画一块
const { listRef: navListRef, pill: navPill, indicatorState: navIndicatorState } = useNavPill()

const open = ref(false)
const sidebarCollapsed = ref(false)
const sidebarUserToggled = ref(false)
// 移动端（<768px）侧栏是抽屉，必须显示文字；收起态只在桌面生效
const isNarrow = ref(false)

const NAV_EXPANDED_KEY = 'admin_nav_group_expanded'
const SIDEBAR_COLLAPSED_KEY = 'admin_sidebar_collapsed'
// 参考项目在 <1280px 自动折叠侧栏
const SIDEBAR_AUTO_COLLAPSE_WIDTH = 1280

// ===== 菜单信息架构 =====
// 按管理员的业务动线分组，不按代码模块分组：
//   业务管理 = 卖什么、谁买的（用户/套餐/订单/商城/营销）
//   节点管理 = 底层节点与 xray 配置
//   上游货源 = 进货渠道（机场订阅等）
//   站点运营 = 用户能看到的页面与文案
//   系统设置 = 基建、安全、审计
// 后台路径可配（安全改造 · 任务 C）：菜单 to 全部走 adminUrl() 派生，换前缀后自动跟随。
const navItems = [
  { to: adminUrl(''), name: 'admin-dashboard', label: '仪表盘', icon: 'dashboard' },
]

const groups = [
  {
    id: 'lines',
    label: '线路',
    icon: 'server',
    items: [
      { to: adminUrl('/nodes'), name: 'admin-nodes', label: '服务器', icon: 'server' },
      { to: adminUrl('/inbounds'), name: 'admin-inbounds', label: '节点', icon: 'activity' },
      { to: adminUrl('/regions'), name: 'admin-regions', label: '地区', icon: 'globe' },
    ],
  },
  {
    id: 'delivery',
    label: '分发',
    icon: 'users',
    items: [
      { to: adminUrl('/users'), name: 'admin-users', label: '用户', icon: 'users' },
      { to: adminUrl('/subscription'), name: 'admin-subscription', label: '订阅', icon: 'package' },
      { to: adminUrl('/api'), name: 'admin-api', label: 'API', icon: 'key' },
    ],
  },
  {
    id: 'system',
    label: '系统',
    icon: 'settings',
    items: [
      { to: adminUrl('/site'), name: 'admin-site', label: '站点', icon: 'edit' },
      { to: adminUrl('/xray'), name: 'admin-xray', label: 'Xray', icon: 'activity' },
      { to: adminUrl('/traffic-archive'), name: 'admin-traffic-archive', label: '流量记录', icon: 'inbox' },
      { to: adminUrl('/system'), name: 'admin-system', label: '设置', icon: 'settings' },
    ],
  },
]

/**
 * 分组展开状态。
 * 默认只展开「当前页所在组」，其余折叠 —— 5 组 24 项全展开会直接把侧栏撑满，
 * 找东西反而更慢。用户手动开合过的组记在 localStorage，优先于默认值。
 */
const readExpandedGroups = () => {
  if (typeof window === 'undefined') return {}
  try {
    const raw = localStorage.getItem(NAV_EXPANDED_KEY)
    if (!raw) return {}
    const parsed = JSON.parse(raw)
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
    const out = {}
    for (const [k, v] of Object.entries(parsed)) {
      if (typeof v === 'boolean') out[k] = v
    }
    return out
  } catch {
    return {}
  }
}

const expandedGroups = ref(readExpandedGroups())

// 侧栏不提供搜索：9 个入口一眼扫完，搜索框只占地方（已移除）
const visibleGroups = computed(() => groups.map((g) => ({ ...g, visibleItems: g.items })))

const showNavItems = computed(() => navItems)

// 分组不再折叠：29 项收成 8 项之后不需要「收起不看的组」，
// 折叠反而让用户多点一次。的侧栏也是平铺的（组名只是小字标签）。
const isGroupExpanded = () => true

const isGroupActive = (group) => group.items.some((i) => route.path === i.to)

const toggleGroup = (id) => {
  // 用 isGroupExpanded 取反，而不是 !expandedGroups[id]：
  // 后者在键缺失时得到 undefined，取反为 true，与「默认只展开当前组」的语义相反。
  expandedGroups.value[id] = !isGroupExpanded(id)
  if (typeof window !== 'undefined') {
    localStorage.setItem(NAV_EXPANDED_KEY, JSON.stringify(expandedGroups.value))
  }
}

const toggleSidebar = () => {
  sidebarCollapsed.value = !sidebarCollapsed.value
  sidebarUserToggled.value = true
  if (typeof window !== 'undefined') {
    localStorage.setItem(SIDEBAR_COLLAPSED_KEY, String(sidebarCollapsed.value))
  }
}

const handleResize = () => {
  isNarrow.value = window.innerWidth < 768
  if (sidebarUserToggled.value) return
  sidebarCollapsed.value = window.innerWidth < SIDEBAR_AUTO_COLLAPSE_WIDTH
}

onMounted(() => {
  const saved = localStorage.getItem(SIDEBAR_COLLAPSED_KEY)
  if (saved !== null) {
    sidebarCollapsed.value = saved === 'true'
    sidebarUserToggled.value = true
  } else {
    sidebarCollapsed.value = window.innerWidth < SIDEBAR_AUTO_COLLAPSE_WIDTH
  }
  isNarrow.value = window.innerWidth < 768
  window.addEventListener('resize', handleResize)

  // 管理后台配色：作用域类挂 body（用户端/公开首页没有这个类，颜色零外溢），
  // 再拉取管理员配置注入；拉不到就保持出厂配色，不阻塞进入后台。
  document.body.classList.add('admin-app')
  adminApi
    .getPanelColors()
    .then((cfg) => applyPanelColors(cfg))
    .catch(() => {})
})

onBeforeUnmount(() => {
  window.removeEventListener('resize', handleResize)
  // 离开管理端：撤掉作用域类与注入样式，回登录页/用户端不残留
  document.body.classList.remove('admin-app')
  clearPanelColors()
})

const onLogout = async () => {
  await admin.logout()
  router.push({ name: 'admin-login' })
}
</script>

<template>
  <div class="al-wrap">
    <!-- 移动端遮罩 -->
    <div v-if="open" class="al-overlay" @click="open = false"></div>

    <aside
      class="al-sidebar"
      :class="{
        'al-sidebar--open': open,
        'al-sidebar--collapsed': sidebarCollapsed && !isNarrow,
      }"
    >
      <div class="al-brand">
        <template v-if="isNarrow || !sidebarCollapsed">
          <span class="al-brand-logo">
            <img v-if="siteConfig.logo" :src="siteConfig.logo" alt="logo" class="al-brand-logo-img" />
            <Icon v-else name="shield" :size="20" />
          </span>
          <span class="al-brand-text">
            <span class="al-brand-name">{{ siteConfig.title }}</span>
          </span>
        </template>
        <span v-else class="al-brand-logo al-brand-logo--collapsed">
          <img v-if="siteConfig.logo" :src="siteConfig.logo" alt="logo" class="al-brand-logo-img" />
          <Icon v-else name="shield" :size="20" />
        </span>
      </div>

      <nav class="al-nav" :data-indicator="!sidebarCollapsed && !isNarrow ? navIndicatorState() : undefined">
        <!-- ===== 展开态：分组可折叠，子项缩进 ===== -->
        <template v-if="isNarrow || !sidebarCollapsed">
          <div ref="navListRef" class="al-nav-list">
          <span
            v-if="navPill"
            aria-hidden="true"
            class="al-nav-pill"
            :style="{ height: navPill.h + 'px', transform: `translateY(${navPill.y}px)` }"
          />
          <RouterLink
            v-for="item in showNavItems"
            :key="item.name"
            :to="item.to"
            class="al-nav-item"
            @click="open = false"
          >
            <Icon :name="item.icon" :size="16" />
            <span>{{ item.label }}</span>
          </RouterLink>

          <div v-for="g in visibleGroups" :key="g.id" class="al-nav-group">
            <div class="al-nav-group-title" :class="{ 'is-current': isGroupActive(g) }">
              {{ g.label }}
            </div>
            <div class="al-nav-sub">
              <RouterLink
                v-for="item in g.visibleItems"
                :key="item.name"
                :to="item.to"
                class="al-nav-sub-item"
                @click="open = false"
              >
                <Icon :name="item.icon" :size="16" />
                <span>{{ item.label }}</span>
              </RouterLink>
            </div>
          </div>

          </div>
        </template>

        <!-- ===== 收起态：扁平图标条，组间分隔线，无缩进无文字 ===== -->
        <template v-else>
          <RouterLink
            v-for="item in showNavItems"
            :key="`rail-${item.name}`"
            :to="item.to"
            class="al-nav-item al-nav-rail"
            :title="item.label"
            @click="open = false"
          >
            <Icon :name="item.icon" :size="20" />
          </RouterLink>

          <template v-for="g in visibleGroups" :key="`rail-g-${g.id}`">
            <div class="al-nav-sep"></div>
            <RouterLink
              v-for="item in g.visibleItems"
              :key="`rail-${item.name}`"
              :to="item.to"
              class="al-nav-item al-nav-rail"
              :title="item.label"
              @click="open = false"
            >
              <Icon :name="item.icon" :size="20" />
            </RouterLink>
          </template>
        </template>
      </nav>

      <!--
        底部两块：上面是退出登录整行入口，下面是主题/折叠小图标条。
        之前退出和折叠挤在同一行，还在最右边，点起来别扭；折叠态干脆整个消失。
      -->
      <div class="al-sidebar-foot">
        <button class="al-foot-account" type="button" title="退出登录" @click="onLogout">
          <Icon name="logout" :size="16" />
          <span v-if="!sidebarCollapsed">退出登录</span>
        </button>
        <div class="al-foot-tools">
          <ThemeToggle />
          <button
            class="al-collapse-btn"
            type="button"
            :title="sidebarCollapsed ? '展开侧栏' : '收起侧栏'"
            @click="toggleSidebar"
          >
            <Icon :name="sidebarCollapsed ? 'chevrons-right' : 'chevrons-left'" :size="16" />
          </button>
        </div>
      </div>
    </aside>

    <div class="al-main">
      <!--
        移动端顶栏：桌面端不渲染（侧栏常驻，不需要顶栏）。
        手机上没有侧栏，需要一个常驻入口，所以给一条 48px 的顶栏，
        放菜单按钮 + 站名 + 主题切换；退出登录在侧栏底部，这里不重复放。
      -->
      <header class="al-mobile-header">
        <button class="al-mobile-menu" type="button" aria-label="菜单" @click="open = !open">
          <Icon name="menu" :size="20" />
        </button>
        <span class="al-mobile-title">{{ siteConfig.title }}</span>
        <ThemeToggle />
      </header>
      <main class="al-content">
        <!--
          刻意不用 keep-alive：管理端页面里有轮询（监控/审计/余额）、canvas 动画
          （节点地区球）和大量表格。被缓存后这些副作用不会停，切得越多累积越多，
          实测能把浏览器卡到 RESULT_CODE_HUNG。
          管理端切页不频繁，重新挂载 + 重新拉数据是可以接受的代价。
        -->
        <router-view v-slot="{ Component }">
          <component :is="Component" />
        </router-view>
      </main>
    </div>
  </div>
</template>

<style scoped src="@/assets/styles/layouts/AdminLayout.css"></style>
