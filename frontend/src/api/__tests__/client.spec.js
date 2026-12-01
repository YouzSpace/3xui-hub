import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import client from '@/api/client'

/**
 * 管理端接口前缀重写（安全改造 · 任务 C）。
 *
 * api/admin.js 与各组件写了 220+ 处 /admin-api/xxx，后台路径改成 /mypanel 后这些
 * 都要落到 /mypanel-api/xxx。这里验证请求拦截器统一重写：
 *  - 默认 admin 下是恒等替换（行为与改造前一致）；
 *  - 注入新前缀后 /admin-api 被换成 /mypanel-api；
 *  - 非 /admin-api 开头的 URL（用户端 /api/*、绝对 URL）一律不动。
 *
 * 直接跑请求拦截器链，不发真实网络请求。
 */
async function rewrite(url) {
  const handler = client.interceptors.request.handlers[0].fulfilled
  const config = { url, headers: {} }
  const out = await handler(config)
  return out.url
}

describe('client 请求拦截器 — 管理端前缀重写', () => {
  beforeEach(() => {
    delete window.__ADMIN_PATH__
  })
  afterEach(() => {
    delete window.__ADMIN_PATH__
  })

  it('默认 admin：/admin-api 前缀不变', async () => {
    expect(await rewrite('/admin-api/users')).toBe('/admin-api/users')
    expect(await rewrite('/admin-api/login')).toBe('/admin-api/login')
  })

  it('注入新前缀：/admin-api 换成 /mypanel-api', async () => {
    window.__ADMIN_PATH__ = 'mypanel'
    expect(await rewrite('/admin-api/users')).toBe('/mypanel-api/users')
    expect(await rewrite('/admin-api/nodes/1/upgrade')).toBe('/mypanel-api/nodes/1/upgrade')
  })

  it('只整段匹配前缀：/admin-api-v2 之类的近似前缀不被改写', async () => {
    window.__ADMIN_PATH__ = 'mypanel'
    expect(await rewrite('/admin-api-v2/foo')).toBe('/admin-api-v2/foo')
  })

  it('用户端 /api/* 与绝对 URL 不动', async () => {
    window.__ADMIN_PATH__ = 'mypanel'
    expect(await rewrite('/api/plans')).toBe('/api/plans')
    expect(await rewrite('https://example.com/x')).toBe('https://example.com/x')
  })
})
