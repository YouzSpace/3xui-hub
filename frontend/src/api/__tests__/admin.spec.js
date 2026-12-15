import { describe, it, expect, vi, afterEach } from 'vitest'
import client from '@/api/client'
import { adminApi } from '@/api/admin'

/**
 * 分页列表接口必须把 config（含 abort signal）透传给 axios：
 * 否则 usePagedList 的翻页/切筛选无法取消在飞请求，旧响应会覆盖新结果。
 * 这里只钉 auditLogs 这一条（front-fix-01）。
 */
afterEach(() => vi.restoreAllMocks())

describe('api/admin.js — auditLogs 透传 config', () => {
  it('auditLogs(params, config) 把 config 原样交给 axios', async () => {
    const get = vi.spyOn(client, 'get').mockResolvedValue([])
    const signal = new AbortController().signal
    await adminApi.auditLogs({ page: 1 }, { signal })
    expect(get).toHaveBeenCalledWith('/admin-api/audit-logs', { params: { page: 1 }, signal })
  })

  it('不传 config 时行为不变（只带 params）', async () => {
    const get = vi.spyOn(client, 'get').mockResolvedValue([])
    await adminApi.auditLogs({ page: 2 })
    expect(get).toHaveBeenCalledWith('/admin-api/audit-logs', { params: { page: 2 } })
  })
})
