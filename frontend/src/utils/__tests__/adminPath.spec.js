import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { adminBase, adminUrl, adminApiBase } from '@/utils/adminPath'

/**
 * 后台路径工具的口径守卫（安全改造 · 任务 C）。
 *
 * 这些函数是「前端所有 /admin、/admin-api 的唯一来源」，所以盯两件事：
 *  - 后端注入 window.__ADMIN_PATH__ 后，页面路径与接口前缀都跟着变；
 *  - 没注入（老缓存 / 异常 dist）时兜底 admin，绝不能返回 undefined。
 */
describe('adminPath', () => {
  beforeEach(() => {
    delete window.__ADMIN_PATH__
  })
  afterEach(() => {
    delete window.__ADMIN_PATH__
  })

  it('未注入时默认 admin', () => {
    expect(adminBase()).toBe('admin')
    expect(adminUrl('')).toBe('/admin')
    expect(adminUrl('/users')).toBe('/admin/users')
    expect(adminApiBase()).toBe('/admin-api')
  })

  it('注入后按注入值派生（页面 + 接口）', () => {
    window.__ADMIN_PATH__ = 'mypanel'
    expect(adminBase()).toBe('mypanel')
    expect(adminUrl('')).toBe('/mypanel')
    expect(adminUrl('/login')).toBe('/mypanel/login')
    expect(adminApiBase()).toBe('/mypanel-api')
  })

  it('每次调用现读 window：改值后立即生效，不做模块级缓存', () => {
    window.__ADMIN_PATH__ = 'one'
    expect(adminUrl('/x')).toBe('/one/x')
    window.__ADMIN_PATH__ = 'two'
    expect(adminUrl('/x')).toBe('/two/x')
  })

  it('空串注入按未注入处理（兜底 admin）', () => {
    window.__ADMIN_PATH__ = ''
    expect(adminBase()).toBe('admin')
    expect(adminApiBase()).toBe('/admin-api')
  })
})
