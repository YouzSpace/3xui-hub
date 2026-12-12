import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { buildRoutes } from '@/router/index'

/**
 * 管理端路由前缀（安全改造 · 任务 C）。
 *
 * 用 buildRoutes 注入固定的 adminUrl 函数来验证「路由表随前缀变化」，不依赖
 * window.__ADMIN_PATH__ 与真实 router 的 history（createWebHistory 在 jsdom 下能建，
 * 但这里只关心 path 字符串本身，直接查路由表更快也更稳）。
 */

const adminUrlWith = (base) => (sub = '') => `/${base}${sub}`

function collect(routes, out = []) {
  for (const r of routes) {
    out.push(r)
    if (Array.isArray(r.children)) collect(r.children, out)
  }
  return out
}

describe('router 管理端前缀', () => {
  beforeEach(() => {
    delete window.__ADMIN_PATH__
  })
  afterEach(() => {
    delete window.__ADMIN_PATH__
  })

  it('默认 admin：管理端登录页与根路由与改造前一致', () => {
    const routes = collect(buildRoutes(adminUrlWith('admin')))
    const login = routes.find((r) => r.name === 'admin-login')
    expect(login.path).toBe('/admin/login')

    const root = routes.find((r) => r.path === '/admin')
    expect(root).toBeTruthy()
    // 根路由下挂 dashboard 子路由（空相对路径）
    const dash = root.children.find((r) => r.name === 'admin-dashboard')
    expect(dash.path).toBe('')
  })

  it('注入 mypanel：登录页与根路由换成 /mypanel', () => {
    const routes = collect(buildRoutes(adminUrlWith('mypanel')))
    expect(routes.find((r) => r.name === 'admin-login').path).toBe('/mypanel/login')

    const root = routes.find((r) => r.path === '/mypanel')
    expect(root).toBeTruthy()
    // 旧路径 /admin 不再作为管理端根出现
    expect(routes.find((r) => r.path === '/admin')).toBeFalsy()
  })

  it('redirect 绝对路径跟随前缀（不再写死 /admin/*）', () => {
    const routes = collect(buildRoutes(adminUrlWith('mypanel')))
    const byPath = Object.fromEntries(routes.map((r) => [r.path, r]))

    // balance → /mypanel/users?section=balance
    expect(byPath.balance.redirect).toMatchObject({ path: '/mypanel/users', query: { section: 'balance' } })
    // plans → /mypanel/subscription?section=plans
    expect(byPath.plans.redirect).toMatchObject({ path: '/mypanel/subscription', query: { section: 'plans' } })
    // monitor → /mypanel
    expect(byPath.monitor.redirect).toBe('/mypanel')

    // 没有任何 redirect 还指向旧管理端前缀
    for (const r of routes) {
      const red = r.redirect
      const target = typeof red === 'string' ? red : red && red.path
      if (typeof target === 'string') {
        expect(target.startsWith('/admin/') || target === '/admin').toBe(false)
      }
    }
  })

  it('流量归档页有独立路由（随前缀派生）', () => {
    const routes = collect(buildRoutes(adminUrlWith('mypanel')))
    const byName = Object.fromEntries(routes.filter((r) => r.name).map((r) => [r.name, r]))
    expect(byName['admin-traffic-archive']).toBeTruthy()
    expect(byName['admin-traffic-archive'].path).toBe('traffic-archive')
  })

  it('用户端路由不受前缀影响', () => {
    const routes = collect(buildRoutes(adminUrlWith('mypanel')))
    const paths = routes.map((r) => r.path)
    for (const p of ['/', '/login', '/register', '/forgot-password', '/dashboard']) {
      expect(paths).toContain(p)
    }
  })
})
