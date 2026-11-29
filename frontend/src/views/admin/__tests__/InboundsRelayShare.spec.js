import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 节点页 · 单条入站的中转 / 分享入口（对齐 FLYX 的 relay-modal / share.tsx）。
 *
 * 盯三件事：
 *   ① 三个视图（卡片 / 表格 / 列表）的行上都有「中转」「分享」入口，点开对的是这一行；
 *   ② 中转弹窗打开时拉线路 + 规则，落地地址按「节点 host:入站端口」预填；
 *   ③ 分享弹窗按入站参数渲染，不需要额外的写请求。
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

describe('节点页 — 中转入口', () => {
  it('卡片/表格/列表三个视图都有中转按钮；点开后预填落地地址', async () => {
    const wrapper = await mountPage()

    for (const mode of ['cards', 'table', 'list']) {
      wrapper.vm.viewMode = mode
      await flushPromises()
      const btn = buttonByTitle(wrapper.element, '配中转') || buttonByTitle(wrapper.element, '给这条入站配中转转发')
      expect(btn, `${mode} 视图应有中转按钮`).toBeTruthy()
      btn.click()
      await flushPromises()

      expect(wrapper.vm.relayTarget.id).toBe(1)
      expect(wrapper.vm.relayOpen).toBe(true)
      // 打开时拉线路 + 规则（已挂规则按落地地址命中）
      expect(adminApi.listRelayTunnels).toHaveBeenCalled()
      expect(adminApi.listRelayForwards).toHaveBeenCalled()
      expect(document.body.textContent).toContain('已挂的中转')

      // 关掉，切到下一个视图
      wrapper.vm.relayOpen = false
      await flushPromises()
    }
  })

  it('中转弹窗展示命中「节点 host:入站端口」的已有规则', async () => {
    const wrapper = await mountPage()
    wrapper.vm.relayOpen = true
    wrapper.vm.relayTarget = wrapper.vm.rows[0]
    await flushPromises()

    const text = document.body.textContent
    expect(text).toContain('香港-中转')
    expect(text).toContain('hk.example.com:443')
    expect(text).toContain('20001')
  })

  it('新建中转：入口节点 + 端口 → ports 数组提交', async () => {
    adminApi.createRelayForward = vi.fn(() => Promise.resolve({ id: 99 }))
    const wrapper = await mountPage()
    wrapper.vm.relayOpen = true
    wrapper.vm.relayTarget = wrapper.vm.rows[0]
    await flushPromises()

    // 打开时拉了节点列表，入口节点下拉里有真实服务器
    expect(adminApi.listNodes).toHaveBeenCalledWith({ all: 1 })

    // 落地地址已按「节点 host:入站端口」预填
    const addr = [...document.body.querySelectorAll('input')].find((i) =>
      (i.getAttribute('placeholder') || '').includes('hk.example.com:443'),
    )
    expect(addr.value).toBe('hk.example.com:443')

    // 两个下拉都是自定义 Select：点触发器 → 在 body 的浮层里选选项
    const chooseSelect = async (triggerText, optionText) => {
      const trigger = [...document.body.querySelectorAll('.ch-select-trigger')].find((t) =>
        (t.textContent || '').includes(triggerText),
      )
      expect(trigger, `应有下拉「${triggerText}」`).toBeTruthy()
      trigger.click()
      await flushPromises()
      const opt = [...document.body.querySelectorAll('.ch-select-option')].find((o) =>
        (o.textContent || '').includes(optionText),
      )
      expect(opt, `下拉「${triggerText}」里应有「${optionText}」`).toBeTruthy()
      opt.click()
      await flushPromises()
    }
    await chooseSelect('请选择中转线路', '香港-中转')
    await chooseSelect('请选择入口节点', '香港-01（hk.example.com）')

    const port = [...document.body.querySelectorAll('input')].find((i) =>
      (i.getAttribute('placeholder') || '').includes('如 20001'),
    )
    port.value = '20002'
    port.dispatchEvent(new Event('input'))
    await flushPromises()

    const btn = [...document.body.querySelectorAll('button')].find((b) => b.textContent.includes('创建中转'))
    btn.click()
    await flushPromises()

    expect(adminApi.createRelayForward).toHaveBeenCalledWith(
      expect.objectContaining({
        tunnel_id: 7,
        remote_addr: 'hk.example.com:443',
        status: 1,
        ports: [{ node_id: 1, port: 20002, in_ip: '' }],
      }),
    )
  })

  it('入口端口为空时拒绝提交并提示（后端不自动分配）', async () => {
    adminApi.createRelayForward = vi.fn(() => Promise.resolve({ id: 99 }))
    const wrapper = await mountPage()
    wrapper.vm.relayOpen = true
    wrapper.vm.relayTarget = wrapper.vm.rows[0]
    await flushPromises()

    const chooseSelect = async (triggerText, optionText) => {
      const trigger = [...document.body.querySelectorAll('.ch-select-trigger')].find((t) =>
        (t.textContent || '').includes(triggerText),
      )
      trigger.click()
      await flushPromises()
      ;[...document.body.querySelectorAll('.ch-select-option')]
        .find((o) => (o.textContent || '').includes(optionText))
        .click()
      await flushPromises()
    }
    await chooseSelect('请选择中转线路', '香港-中转')
    await chooseSelect('请选择入口节点', '香港-01（hk.example.com）')

    const btn = [...document.body.querySelectorAll('button')].find((b) => b.textContent.includes('创建中转'))
    btn.click()
    await flushPromises()

    expect(adminApi.createRelayForward).not.toHaveBeenCalled()
    expect(toast.error).toHaveBeenCalledWith(expect.stringContaining('入口端口'))
  })
})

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
