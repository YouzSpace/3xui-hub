import { describe, it, expect } from 'vitest'
import { buildRoutes } from '@/router/index'

function collect(routes, out = []) {
  for (const route of routes) {
    out.push(route)
    if (Array.isArray(route.children)) collect(route.children, out)
  }
  return out
}

describe('流量详情路由', () => {
  it('/dashboard/traffic 是动态 import 的二级页，归在 user-more 下', async () => {
    const routes = collect(buildRoutes((sub = '') => `/admin${sub}`))
    const route = routes.find((item) => item.name === 'user-traffic')
    expect(route).toBeTruthy()
    expect(route.path).toBe('traffic')
    expect(typeof route.component).toBe('function')

    const parent = routes.find((item) => item.name === undefined && Array.isArray(item.children)
      && item.children.some((child) => child.name === 'user-traffic'))
    expect(parent.path).toBe('/dashboard')

    const mod = await route.component()
    expect(mod.default).toBeTruthy()
    expect(mod.default.__name || mod.default.name || '').toContain('TrafficDetail')
  })
})
