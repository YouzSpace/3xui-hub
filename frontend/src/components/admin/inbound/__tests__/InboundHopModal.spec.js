import { describe, it, expect, vi } from 'vitest'
import { mount } from '@vue/test-utils'

/**
 * issue #175：端口跳跃弹窗要把「期望区间」与「节点实际区间」都展示出来。
 *
 * 只显示「已应用」会让管理员误以为跳跃正常 —— 面板改了区间（20000-20199 → 20300-20499）
 * 而节点规则还是旧的时，必须在弹窗里看到「不一致（需要重新应用）」。
 */
const state = vi.hoisted(() => ({
  refs: {},
}))

vi.mock('vue', async () => {
  const actual = await vi.importActual('vue')
  return { ...actual, inject: () => state.refs }
})

vi.mock('@/components/admin/inbound/formContext', async () => {
  const { computed } = await vi.importActual('vue')
  return {
    useInboundCtx: () => state.refs,
    writable: (source) =>
      computed({
        get: () => source.value,
        set: (v) => {
          source.value = v
        },
      }),
  }
})

import { ref } from 'vue'
import InboundHopModal from '@/components/admin/inbound/InboundHopModal.vue'

const mountModal = (overrides = {}) => {
  state.refs = {
    hopOpen: ref(true),
    hopInbound: ref({ id: 7, tag: 'hy2', port: 56123, hy_hop_ports: '20300-20499' }),
    hopMinAgentVersion: ref('1.0.7'),
    hopNodeMissing: ref(false),
    hopProbe: ref(null),
    hopProbePool: ref('20000-50000'),
    hopProbeCount: ref(200),
    hopPorts: ref('20300-20499'),
    hopBusy: ref(''),
    hopError: ref(''),
    hopStatusResult: ref(null),
    hopApplyResult: ref(null),
    hopChain: ref(null),
    hopDrift: ref({ expected: '', actual: '', drift: false, families: [], ipv6Skipped: '', checked: false }),
    refreshHopStatus: vi.fn(),
    runHopProbe: vi.fn(),
    runHopApply: vi.fn(),
    runHopRemove: vi.fn(),
    ...overrides,
  }
  return mount(InboundHopModal, { global: { stubs: { teleport: true } } })
}

describe('InboundHopModal — 期望 vs 实际区间', () => {
  it('区间漂移时显示「不一致」并同时给出期望/实际', () => {
    const w = mountModal({
      hopDrift: ref({
        expected: '20300-20499',
        actual: '20000-20199',
        drift: true,
        families: ['v4'],
        ipv6Skipped: '',
        checked: true,
      }),
    })
    const badge = w.find('[data-testid="hop-drift-badge"]')
    expect(badge.exists()).toBe(true)
    expect(badge.text()).toContain('不一致')
    const row = badge.element.closest('.an-hop-row')
    expect(row.textContent).toContain('20300-20499')
    expect(row.textContent).toContain('20000-20199')
  })

  it('区间一致时显示「一致」', () => {
    const w = mountModal({
      hopDrift: ref({
        expected: '20300-20499',
        actual: '20300-20499',
        drift: false,
        families: ['v4', 'v6'],
        ipv6Skipped: '',
        checked: true,
      }),
    })
    const badge = w.find('[data-testid="hop-drift-badge"]')
    expect(badge.text()).toContain('一致')
    expect(w.find('[data-testid="hop-families-badge"]').text()).toContain('IPv6')
  })

  it('v4-only 节点（有 ipv6_skipped）显示 IPv6 未生效告警', () => {
    const w = mountModal({
      hopDrift: ref({
        expected: '20300-20499',
        actual: '20300-20499',
        drift: false,
        families: ['v4'],
        ipv6Skipped: '节点没有可用的 ip6tables（未安装或不可执行）',
        checked: true,
      }),
    })
    const warn = w.find('[data-testid="hop-ipv6-warning"]')
    expect(warn.exists()).toBe(true)
    expect(warn.text()).toContain('IPv6')
    expect(warn.text()).toContain('ip6tables')
  })
})
