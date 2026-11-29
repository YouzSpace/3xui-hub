import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 中转页的顶层 tab（线路 / 隧道 / 规则 / 质量）。
 *
 * 为什么要单独守这一层：FLYX 的「中转」是一个页面 + 四个 tab，隧道和规则是
 * 它的子视图，不是独立导航项。曾经做错过一次（拆成三个菜单），所以用测试把
 * 结构钉死：tab 必须在、切过去要渲染对应面板、隧道/规则面板必须以 embedded
 * 模式挂载（否则会出现两层标题）。
 *
 * 隧道 / 规则两个面板用 stub 替掉：这里只验证「切换与挂载参数」，
 * 它们自己的行为由 Tunnel.spec.js / Forward.spec.js 覆盖。
 */

const { relayApi, adminApi, toast, router } = vi.hoisted(() => ({
  relayApi: {
    tunnels: vi.fn(),
    forwards: vi.fn(),
  },
  adminApi: { nodes: vi.fn() },
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn(), warning: vi.fn() },
  router: { push: vi.fn(), currentRoute: { value: { query: {} } } },
}))

vi.mock('@/api/relay', () => ({ relayApi }))
vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ useToast: () => toast }))
vi.mock('vue-router', () => ({
  useRouter: () => router,
  useRoute: () => ({ query: {} }),
  RouterLink: { template: '<a><slot /></a>' },
}))

// 两个被嵌入的页面用 stub：只关心「有没有以 embedded 挂上去」
vi.mock('@/views/admin/Tunnel.vue', () => ({
  default: {
    name: 'TunnelPanel',
    props: { embedded: { type: Boolean, default: false } },
    template: '<div data-test="tunnel-panel" :data-embedded="String(embedded)">隧道面板</div>',
  },
}))
vi.mock('@/views/admin/Forward.vue', () => ({
  default: {
    name: 'ForwardPanel',
    props: { embedded: { type: Boolean, default: false } },
    template: '<div data-test="forward-panel" :data-embedded="String(embedded)">规则面板</div>',
  },
}))

import Relay from '@/views/admin/Relay.vue'

function mountRelay() {
  return mount(Relay, {
    global: { stubs: { RouterLink: { template: '<a><slot /></a>' } } },
  })
}

beforeEach(() => {
  relayApi.tunnels.mockResolvedValue({ data: [] })
  relayApi.forwards.mockResolvedValue({ data: [] })
  adminApi.nodes.mockResolvedValue({ data: [] })
  try {
    localStorage.clear()
  } catch {
    /* 无 localStorage 环境忽略 */
  }
})

describe('中转页顶层 tab', () => {
  it('四个 tab 都在，默认停在「线路」', async () => {
    const w = mountRelay()
    await flushPromises()

    const tabs = w.findAll('[data-test^="relay-tab-"]')
    expect(tabs.map((t) => t.text())).toEqual(['线路', '隧道', '规则', '质量'])

    const lines = w.find('[data-test="relay-tab-lines"]')
    expect(lines.classes()).toContain('is-active')
  })

  it('切到「隧道」渲染隧道面板，并以 embedded 模式挂载', async () => {
    const w = mountRelay()
    await flushPromises()

    await w.find('[data-test="relay-tab-tunnel"]').trigger('click')
    await flushPromises()

    const panel = w.find('[data-test="tunnel-panel"]')
    expect(panel.exists()).toBe(true)
    // embedded=true 才会隐藏它自己的页面标题，避免两层标题
    expect(panel.attributes('data-embedded')).toBe('true')
    // 线路视图的内容这时候不该还在
    expect(w.find('[data-test="relay-tab-lines"]').classes()).not.toContain('is-active')
  })

  it('切到「规则」渲染规则面板，同样 embedded', async () => {
    const w = mountRelay()
    await flushPromises()

    await w.find('[data-test="relay-tab-forward"]').trigger('click')
    await flushPromises()

    const panel = w.find('[data-test="forward-panel"]')
    expect(panel.exists()).toBe(true)
    expect(panel.attributes('data-embedded')).toBe('true')
  })

  it('切到「质量」显示明确的未实现说明，不画假数据', async () => {
    const w = mountRelay()
    await flushPromises()

    await w.find('[data-test="relay-tab-quality"]').trigger('click')
    await flushPromises()

    const text = w.text()
    expect(text).toContain('线路质量')
    expect(text).toContain('后端还没有质量探测接口')
  })

  it('tab 选择记进 localStorage，重新挂载能恢复', async () => {
    const w = mountRelay()
    await flushPromises()

    await w.find('[data-test="relay-tab-forward"]').trigger('click')
    await flushPromises()

    const stored = localStorage.getItem('relay-active-tab')
    expect(stored).toBe('forward')

    // 重新挂载应直接落到「规则」
    const w2 = mountRelay()
    await flushPromises()
    expect(w2.find('[data-test="forward-panel"]').exists()).toBe(true)
  })
})
