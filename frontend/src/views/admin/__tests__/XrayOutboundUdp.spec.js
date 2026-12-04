import { describe, it, expect } from 'vitest'
import { mount } from '@vue/test-utils'

/**
 * 出站列表「UDP」列三态 + 探测按钮（socks / http / 其它协议）。
 *
 * 三态口径：
 *   支持   = udp_support=true 且未失效
 *   不支持 = udp_support=false 且未失效
 *   未探测 = udp_support=null 或 udp_probe_stale=true
 */

import OutboundUdpCell from '@/components/admin/OutboundUdpCell.vue'

const mountCell = (ob) => mount(OutboundUdpCell, { props: { ob } })

describe('OutboundUdpCell', () => {
  it('socks 且探测支持 → 绿色「UDP 支持」并带探测按钮', () => {
    const w = mountCell({
      id: 1,
      protocol: 'socks',
      udp_support: true,
      udp_probe_stale: false,
      udp_probe_at: '2026-12-04T08:30:00Z',
    })
    expect(w.text()).toContain('UDP 支持')
    expect(w.find('.ch-badge--success').exists()).toBe(true)
    expect(w.text()).toContain('检测 UDP 支持')
    expect(w.text()).toContain('上次检测')
  })

  it('socks 且探测不支持 → 灰「UDP 不支持」', () => {
    const w = mountCell({ id: 2, protocol: 'socks', udp_support: false, udp_probe_stale: false })
    expect(w.text()).toContain('UDP 不支持')
    expect(w.find('.ch-badge--info').exists()).toBe(true)
  })

  it('socks 未探测（NULL）→ 黄「未探测」', () => {
    const w = mountCell({ id: 3, protocol: 'socks', udp_support: null, udp_probe_stale: false })
    expect(w.text()).toContain('未探测')
    expect(w.find('.ch-badge--warning').exists()).toBe(true)
  })

  it('socks 指纹失配 → 黄「未探测」+ 失效提示', () => {
    const w = mountCell({ id: 4, protocol: 'socks', udp_support: true, udp_probe_stale: true })
    expect(w.text()).toContain('未探测')
    expect(w.text()).toContain('目标已变更，探测结果失效，请重新检测')
  })

  it('http 出站固定标注内核不支持，不给按钮', () => {
    const w = mountCell({ id: 5, protocol: 'http' })
    expect(w.text()).toContain('内核不支持 UDP（无法绕过）')
    expect(w.text()).not.toContain('检测 UDP 支持')
  })

  it('其它协议显示 — 且无按钮', () => {
    const w = mountCell({ id: 6, protocol: 'vless' })
    expect(w.text().trim()).toBe('—')
    expect(w.text()).not.toContain('检测 UDP 支持')
  })

  it('点击按钮抛出 probe 事件', async () => {
    const w = mountCell({ id: 7, protocol: 'socks', udp_support: null })
    await w.find('button').trigger('click')
    const events = w.emitted('probe')
    expect(events).toBeTruthy()
    expect(events[0][0].id).toBe(7)
  })
})
