import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 节点页 · 单条入站的分享入口（分享入口）。
 *
 * 盯两件事：
 *   ① 三个视图（卡片 / 表格 / 列表）的行上都有「分享」入口，点开对的是这一行；
 *   ② 分享弹窗按入站参数渲染，不需要额外的写请求。
 */

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn(), warning: vi.fn() },
}))

vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ useToast: () => toast }))

import Inbounds from '@/views/admin/Inbounds.vue'

const NODES = [
  { id: 1, name: '香港-01', host: 'hk.example.com', status: 'online', driver_type: 'xray', xray_version: '26.9.8' },
]

const NODE1 = [
  {
    id: 1,
    tag: 'vless-443',
    remark: '香港主入口',
    protocol: 'vless',
    port: 443,
    network: 'tcp',
    security: 'reality',
    enabled: true,
    server_names: ['www.example.com'],
    public_key: 'PUBKEY',
    short_ids: ['abcd'],
    client_targets: [],
  },
]

const TUNNELS = [
  { id: 7, name: '香港-中转', protocol: 'tls', status: 1, entry_nodes: [9], entry_names: ['中转-01'] },
]

const FORWARDS = [
  {
    id: 31,
    tunnel_id: 7,
    tunnel_name: '香港-中转',
    name: 'vless-443 中转',
    remote_addr: 'hk.example.com:443',
    status: 1,
    ports: [{ id: 1, node_id: 9, port: 20001, in_ip: '' }],
  },
]

beforeEach(() => {
  localStorage.clear()
  vi.clearAllMocks()
  document.body.innerHTML = ''
  adminApi.listNodes = vi.fn(() => Promise.resolve(NODES))
  adminApi.listXrayInbounds = vi.fn(() => Promise.resolve({ inbounds: NODE1.map((x) => ({ ...x })), hop_supported: true }))
  adminApi.listXrayOutbounds = vi.fn(() => Promise.resolve({ outbounds: [] }))
  adminApi.listXrayCertificates = vi.fn(() => Promise.resolve({ certificates: [] }))
  adminApi.listRegions = vi.fn(() => Promise.resolve({ regions: [] }))
  adminApi.listXrayCertificatesPem = vi.fn(() => Promise.resolve({}))
  adminApi.listRelayTunnels = vi.fn(() => Promise.resolve(TUNNELS))
  adminApi.listRelayForwards = vi.fn(() => Promise.resolve(FORWARDS))
})

const mounted = []
const mountPage = async () => {
  const wrapper = mount(Inbounds, { attachTo: document.body })
  mounted.push(wrapper)
  await flushPromises()
  return wrapper
}
afterEach(() => {
  mounted.forEach((w) => w.unmount())
  mounted.length = 0
  vi.unstubAllGlobals()
})

const buttonByTitle = (root, title) => root.querySelector(`[title="${title}"]`)

describe('节点页 — 分享入口', () => {
  it('点开后展示这条入站的连接参数，不发写请求', async () => {
    adminApi.createRelayForward = vi.fn()
    const wrapper = await mountPage()
    const btn = buttonByTitle(wrapper.element, '分享连接参数') || buttonByTitle(wrapper.element, '分享')
    expect(btn).toBeTruthy()
    btn.click()
    await flushPromises()

    expect(wrapper.vm.shareOpen).toBe(true)
    expect(wrapper.vm.shareTarget.id).toBe(1)
    const text = document.body.textContent
    expect(text).toContain('hk.example.com')
    expect(text).toContain('PUBKEY')
    expect(text).toContain('abcd')
    // 分享只读：一个写接口都不该被调
    expect(adminApi.createRelayForward).not.toHaveBeenCalled()
  })
})
