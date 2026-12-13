import { createRouter, createWebHistory } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useAdminStore } from '@/stores/admin'
import { adminUrl } from '@/utils/adminPath'

/**
 * 构造路由表。
 *
 * 管理端路径可配（安全改造 · 任务 C）：/admin/login、/admin 以及各 redirect 的绝对路径
 * 全部由 adminUrl() 派生（读 window.__ADMIN_PATH__）。children 是相对路径，自动跟随父级。
 * 这里只在「构造时」读一次路径 —— 后端保存新路径后前端整页跳转，路由表按新 index.html
 * 注入的值重建。不给管理端段加 alias：父子嵌套 + 动态前缀 + redirect 组合下 alias 的解析
 * 在刷新/深链时容易错位，直接把 path 变量化最稳。
 *
 * @param {(sub?: string) => string} adminUrlFn 后台路径拼接函数（默认 adminUrl；单测可注入固定前缀）
 */
export function buildRoutes(adminUrlFn = adminUrl) {
  return [
  // ===== 用户端 =====
  {
    path: '/',
    name: 'home',
    component: () => import('@/views/user/Home.vue'),
  },
  {
    path: '/login',
    name: 'user-login',
    component: () => import('@/views/user/Login.vue'),
    meta: { guest: true },
  },
  {
    path: '/register',
    name: 'user-register',
    component: () => import('@/views/user/Register.vue'),
    meta: { guest: true },
  },
  {
    path: '/forgot-password',
    name: 'user-forgot-password',
    component: () => import('@/views/user/ForgotPassword.vue'),
    meta: { guest: true },
  },
  {
    path: '/dashboard',
    component: () => import('@/layouts/UserLayout.vue'),
    meta: { requiresAuth: true },
    children: [
      {
        path: '',
        name: 'user-dashboard',
        component: () => import('@/views/user/Dashboard.vue'),
      },
      {
        path: 'shop',
        name: 'user-shop',
        component: () => import('@/views/user/Shop.vue'),
      },
      {
        path: 'more',
        name: 'user-more',
        component: () => import('@/views/user/More.vue'),
      },
      {
        path: 'balance',
        name: 'user-balance',
        component: () => import('@/views/user/Balance.vue'),
      },
      {
        path: 'announcement',
        name: 'user-announcement',
        component: () => import('@/views/user/Announcement.vue'),
      },
      {
        path: 'orders',
        name: 'user-orders',
        component: () => import('@/views/user/Orders.vue'),
      },
      {
        path: 'tutorials',
        name: 'user-tutorials',
        component: () => import('@/views/user/Tutorials.vue'),
      },
      {
        path: 'invite',
        name: 'user-invite',
        component: () => import('@/views/user/Invite.vue'),
      },
      {
        path: 'tutorial/:id',
        name: 'user-tutorial',
        component: () => import('@/views/user/TutorialDetail.vue'),
      },
      {
        path: 'contact',
        name: 'user-contact',
        component: () => import('@/views/user/Contact.vue'),
      },
    ],
  },

  // ===== Admin =====
  {
    path: adminUrlFn('/login'),
    name: 'admin-login',
    component: () => import('@/views/admin/Login.vue'),
    meta: { guest: true },
  },
  {
    path: adminUrlFn(''),
    component: () => import('@/layouts/AdminLayout.vue'),
    meta: { requiresAdmin: true },
    children: [
      { path: '', name: 'admin-dashboard', component: () => import('@/views/admin/Dashboard.vue') },
      // 独立监控页已并入仪表盘：旧路径重定向
      { path: 'monitor', redirect: adminUrlFn('') },

      // ── 三个独立页（信息密度已经够，不再套 tab）──
      // 服务器：物理机/面板机
      { path: 'nodes', name: 'admin-nodes', component: () => import('@/views/admin/Nodes.vue') },
      // 节点：入站/协议
      { path: 'inbounds', name: 'admin-inbounds', component: () => import('@/views/admin/Inbounds.vue') },

      // ── 地区（分组调度 / 迁移历史 / 流量倍率）──
      { path: 'regions', name: 'admin-regions', component: () => import('@/views/admin/RegionsHub.vue') },
      { path: 'migrations', redirect: { path: adminUrlFn('/regions'), query: { section: 'migrations' } } },
      { path: 'nodes/multiplier', redirect: { path: adminUrlFn('/regions'), query: { section: 'multiplier' } } },

      // ── 用户（用户 / 余额 / 邀请 / 码管理）──
      { path: 'users', name: 'admin-users', component: () => import('@/views/admin/UsersHub.vue') },
      { path: 'balance', redirect: { path: adminUrlFn('/users'), query: { section: 'balance' } } },
      { path: 'invite-settings', redirect: { path: adminUrlFn('/users'), query: { section: 'invite' } } },
      { path: 'codes', redirect: { path: adminUrlFn('/users'), query: { section: 'codes' } } },
      { path: 'discount-codes', redirect: { path: adminUrlFn('/users'), query: { section: 'codes' } } },
      { path: 'giftcards', redirect: { path: adminUrlFn('/users'), query: { section: 'codes' } } },

      // ── 订阅（套餐 / 订单 / 第三方机场 / 订阅配置）──
      { path: 'subscription', name: 'admin-subscription', component: () => import('@/views/admin/SubscriptionHub.vue') },
      // 对外 API：平台 → 对接方/订单/文档（两层 tab 都在页面内）
      { path: 'api', name: 'admin-api', component: () => import('@/views/admin/ApiHub.vue') },
      { path: 'plans', redirect: { path: adminUrlFn('/subscription'), query: { section: 'plans' } } },
      { path: 'orders', redirect: { path: adminUrlFn('/subscription'), query: { section: 'orders' } } },
      { path: 'upstream/third-party', redirect: { path: adminUrlFn('/subscription'), query: { section: 'third-party' } } },
      { path: 'subscription-settings', redirect: { path: adminUrlFn('/subscription'), query: { section: 'settings' } } },

      // ── 站点（网站信息 / 主页与配色 / 公告 / 教程）──
      { path: 'site', name: 'admin-site', component: () => import('@/views/admin/SiteHub.vue') },
      { path: 'site-settings', redirect: { path: adminUrlFn('/site'), query: { section: 'info' } } },
      { path: 'appearance', redirect: { path: adminUrlFn('/site'), query: { section: 'appearance' } } },
      // 外观页自己的两个子 tab（?tab=home / colors）继续有效
      { path: 'home-custom', redirect: { path: adminUrlFn('/site'), query: { section: 'appearance', tab: 'home' } } },
      { path: 'panel-colors', redirect: { path: adminUrlFn('/site'), query: { section: 'appearance', tab: 'colors' } } },
      { path: 'announcement', redirect: { path: adminUrlFn('/site'), query: { section: 'announcement' } } },
      { path: 'tutorials', redirect: { path: adminUrlFn('/site'), query: { section: 'tutorials' } } },

      // ── Xray（高级配置 / Geo / 证书）──
      { path: 'xray', name: 'admin-xray', component: () => import('@/views/admin/XrayHub.vue') },
      { path: 'nodes/xray', redirect: { path: adminUrlFn('/xray'), query: { section: 'advanced' } } },
      // 高级配置自己的五个子 tab（?tab=inbounds / outbounds / routing / warp / templates）
      { path: 'nodes/xray-inbounds', redirect: { path: adminUrlFn('/xray'), query: { section: 'advanced', tab: 'inbounds' } } },
      { path: 'nodes/xray-outbounds', redirect: { path: adminUrlFn('/xray'), query: { section: 'advanced', tab: 'outbounds' } } },
      { path: 'nodes/xray-routing', redirect: { path: adminUrlFn('/xray'), query: { section: 'advanced', tab: 'routing' } } },
      { path: 'nodes/xray-warp', redirect: { path: adminUrlFn('/xray'), query: { section: 'advanced', tab: 'warp' } } },
      { path: 'geodata', redirect: { path: adminUrlFn('/xray'), query: { section: 'geodata' } } },
      { path: 'certificates', redirect: { path: adminUrlFn('/xray'), query: { section: 'certificates' } } },

      // ── 设置（监控 / 审计 / 管理员 / 域名 / 支付 / App / 邮箱 / TG / 备份）──
      { path: 'system', name: 'admin-system', component: () => import('@/views/admin/SettingsHub.vue') },
      { path: 'system-status', redirect: { path: adminUrlFn('/system'), query: { section: 'monitor' } } },
      { path: 'audit-logs', redirect: { path: adminUrlFn('/system'), query: { section: 'audit' } } },
      { path: 'settings', redirect: { path: adminUrlFn('/system'), query: { section: 'admin' } } },
      { path: 'domains', redirect: { path: adminUrlFn('/system'), query: { section: 'domains' } } },
      { path: 'payments', redirect: { path: adminUrlFn('/system'), query: { section: 'payments' } } },
      { path: 'app-version', redirect: { path: adminUrlFn('/system'), query: { section: 'app' } } },
      { path: 'email', redirect: { path: adminUrlFn('/system'), query: { section: 'email' } } },
      { path: 'telegram', redirect: { path: adminUrlFn('/system'), query: { section: 'telegram' } } },
      { path: 'backup', redirect: { path: adminUrlFn('/system'), query: { section: 'backup' } } },

      // ── 流量归档（只读取证：删节点前保存的按天/按小时流水）──
      { path: 'traffic-archive', name: 'admin-traffic-archive', component: () => import('@/views/admin/TrafficArchive.vue') },
    ],
  },
  ]
}

const routes = buildRoutes()

const router = createRouter({
  history: createWebHistory(),
  routes,
})

router.beforeEach(async (to) => {
  if (to.meta.requiresAuth) {
    const auth = useAuthStore()
    if (!auth.ready) await auth.fetchMe()
    if (!auth.user) return { name: 'user-login', query: { redirect: to.fullPath } }

  }

  if (to.meta.requiresAdmin) {
    const admin = useAdminStore()
    if (!admin.loggedIn) {
      const ok = await admin.probe()
      if (!ok) return { name: 'admin-login' }
    }
    // 首次登录必须改密：后端只放行设置/改密/退出，前端把所有其它管理路由
    // 拉回「系统设置 → 管理员」这一节，避免整页都是 403 报错。
    if (admin.mustChangePassword && !(to.name === 'admin-system' && to.query.section === 'admin')) {
      return { name: 'admin-system', query: { section: 'admin' } }
    }
  }

  if (to.meta.guest) {
    const auth = useAuthStore()
    if (auth.token && !auth.ready) await auth.fetchMe()
    if (to.name === 'user-login' && auth.token && auth.user) return { name: 'user-dashboard' }
  }
})

export default router
