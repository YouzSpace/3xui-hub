import { describe, it, expect } from 'vitest'
import { hopActualPortsOf, hopDriftOf, normalizePortSpan, portOfJump } from '@/composables/hopDrift'

/**
 * issue #175：HY2 端口跳跃「期望区间 vs 节点实际」比对。
 *
 * 前端必须能看出：面板改了入站区间（20000-20199 → 20300-20499）但节点 nat 规则
 * 还是旧的 —— 只显示「已应用」会让管理员以为跳跃正常，客户端按新订阅打新端口却没人接。
 */

describe('hopDrift — 区间比对', () => {
  it('从跳转文本里取 --dport 并归一成 a-b', () => {
    expect(portOfJump('-A PREROUTING -p udp -m udp --dport 20300:20499 -j HY2HOP-7')).toBe('20300-20499')
    expect(portOfJump('-p udp --destination-port 443 -j HY2HOP-7')).toBe('443')
    expect(portOfJump('-A PREROUTING -j HY2HOP-7')).toBe('')
  })

  it('归一端口写法：冒号/连字符等价，单端口视作 x-x', () => {
    expect(normalizePortSpan('20300:20499')).toBe('20300-20499')
    expect(normalizePortSpan('20300-20499')).toBe('20300-20499')
    expect(normalizePortSpan('56123')).toBe('56123-56123')
    expect(normalizePortSpan('bad')).toBe('')
  })

  it('双栈节点取 v4 区间；只有 v6 时回落 v6', () => {
    const both = [
      { family: 'v6', name: 'HY2HOP-7', jumps: ['-A PREROUTING -p udp --dport 20300:20499 -j HY2HOP-7'] },
      { family: 'v4', name: 'HY2HOP-7', jumps: ['-A PREROUTING -p udp --dport 20300:20499 -j HY2HOP-7'] },
    ]
    expect(hopActualPortsOf(both, 'HY2HOP-7')).toBe('20300-20499')

    const v6Only = [
      { family: 'v6', name: 'HY2HOP-7', jumps: ['-A PREROUTING -p udp --dport 40000:40100 -j HY2HOP-7'] },
    ]
    expect(hopActualPortsOf(v6Only, 'HY2HOP-7')).toBe('40000-40100')
  })

  it('区间漂移：期望 20300-20499、节点仍是 20000-20199 → drift=true', () => {
    const status = {
      families: ['v4'],
      chains: [
        {
          family: 'v4',
          name: 'HY2HOP-7',
          jumps: ['-A PREROUTING -p udp -m udp --dport 20000:20199 -j HY2HOP-7'],
        },
      ],
    }
    const inbound = { id: 7, hy_hop_ports: '20300-20499' }
    const drift = hopDriftOf(status, inbound)
    expect(drift.expected).toBe('20300-20499')
    expect(drift.actual).toBe('20000-20199')
    expect(drift.drift).toBe(true)
  })

  it('区间一致 → drift=false', () => {
    const status = {
      families: ['v4', 'v6'],
      chains: [
        { family: 'v4', name: 'HY2HOP-7', jumps: ['-A PREROUTING -p udp --dport 20300:20499 -j HY2HOP-7'] },
      ],
    }
    const drift = hopDriftOf(status, { id: 7, hy_hop_ports: '20300-20499' })
    expect(drift.drift).toBe(false)
    expect(drift.families).toEqual(['v4', 'v6'])
  })

  it('节点上链不存在 → 实际为空、视为漂移', () => {
    const drift = hopDriftOf({ chains: [] }, { id: 7, hy_hop_ports: '20300-20499' })
    expect(drift.actual).toBe('')
    expect(drift.drift).toBe(true)
    expect(drift.checked).toBe(true)
  })

  it('还没读到状态（status=null）→ 不下漂移结论', () => {
    const drift = hopDriftOf(null, { id: 7, hy_hop_ports: '20300-20499' })
    expect(drift.checked).toBe(false)
    expect(drift.drift).toBe(false)
  })

  it('v4-only 节点的 ipv6_skipped 原样透出（前端据此告警）', () => {
    const drift = hopDriftOf(
      { families: ['v4'], chains: [], ipv6_skipped: '节点没有可用的 ip6tables' },
      { id: 7, hy_hop_ports: '20300-20499' },
    )
    expect(drift.ipv6Skipped).toBe('节点没有可用的 ip6tables')
  })
})
