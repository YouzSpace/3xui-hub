import { describe, it, expect } from 'vitest'
import {
  SHAREABLE_PROTOCOLS,
  isShareable,
  shareHostOf,
  shareInfoOf,
  shareJsonSnippet,
  shareSummary,
} from '@/composables/inboundShare'

/**
 * 单条入站的「分享」参数推导（share 弹窗的唯一数据源）。
 *
 * 口径必须与订阅链接一致：client_host 优先、TLS SNI 回落 host、Reality 取
 * server_names[0] / dest 主机名。这里锁住这些回落顺序与「不吐用户凭据」。
 */

const NODE = { id: 1, name: '香港-01', host: 'hk.example.com' }

describe('isShareable / SHAREABLE_PROTOCOLS', () => {
  it('订阅协议可分享，传统代理与 tunnel/wg 不可分享', () => {
    for (const p of SHAREABLE_PROTOCOLS) expect(isShareable({ protocol: p })).toBe(true)
    for (const p of ['socks', 'http', 'tunnel', 'wireguard']) {
      expect(isShareable({ protocol: p })).toBe(false)
    }
    expect(isShareable(null)).toBe(false)
  })
})

describe('shareHostOf', () => {
  it('入站填了客户端连接地址就用它，否则用节点地址', () => {
    expect(shareHostOf({ client_host: 'cdn.example.com' }, NODE)).toBe('cdn.example.com')
    expect(shareHostOf({ client_host: '  ' }, NODE)).toBe('hk.example.com')
    expect(shareHostOf({}, null)).toBe('')
  })
})

describe('shareInfoOf — VLESS + Reality', () => {
  const ib = {
    id: 3,
    tag: 'vless-443',
    protocol: 'vless',
    port: 443,
    network: 'tcp',
    security: 'reality',
    server_names: ['www.example.com'],
    public_key: 'PUBKEY',
    short_ids: ['abcd'],
    fingerprint: 'chrome',
  }

  it('主机/端口/SNI/公钥/短 ID 全部就位', () => {
    const info = shareInfoOf(ib, NODE)
    expect(info.supported).toBe(true)
    expect(info.host).toBe('hk.example.com')
    expect(info.port).toBe(443)
    expect(info.serverName).toBe('www.example.com')
    expect(info.reality).toEqual({
      publicKey: 'PUBKEY',
      shortId: 'abcd',
      fingerprint: 'chrome',
      serverName: 'www.example.com',
    })
  })

  it('server_names 为空时回落 dest 的主机名，再回落连接地址', () => {
    expect(shareInfoOf({ ...ib, server_names: [], dest: 'www.cloudflare.com:443' }, NODE).serverName).toBe(
      'www.cloudflare.com',
    )
    expect(shareInfoOf({ ...ib, server_names: [], dest: '' }, NODE).serverName).toBe('hk.example.com')
  })

  it('不包含任何用户凭据（uuid / password）', () => {
    const json = shareJsonSnippet(shareInfoOf({ ...ib, uuid: 'user-uuid' }, NODE))
    expect(json).not.toContain('user-uuid')
    expect(json).not.toMatch(/uuid/i)
  })
})

describe('shareInfoOf — TLS 与传输参数', () => {
  it('TLS 的 SNI 没填时回落连接地址', () => {
    const info = shareInfoOf(
      { protocol: 'trojan', port: 8443, network: 'tcp', security: 'tls' },
      NODE,
    )
    expect(info.serverName).toBe('hk.example.com')
    expect(shareInfoOf({ protocol: 'trojan', port: 1, network: 'tcp', security: 'tls', tls_server_name: 'a.example.com' }, NODE).serverName).toBe('a.example.com')
  })

  it('ws / xhttp / httpupgrade / tcp+http 头各自带出传输参数', () => {
    expect(
      shareInfoOf({ protocol: 'vmess', port: 80, network: 'ws', security: 'none', ws_path: '/ws', ws_host: 'h' }, NODE)
        .transport,
    ).toEqual({ path: '/ws', host: 'h' })
    expect(
      shareInfoOf({ protocol: 'vless', port: 80, network: 'xhttp', security: 'none', xhttp_path: '/x', xhttp_mode: 'packet-up' }, NODE)
        .transport,
    ).toEqual({ path: '/x', host: '', mode: 'packet-up' })
    expect(
      shareInfoOf({ protocol: 'vmess', port: 80, network: 'httpupgrade', security: 'none', httpupgrade_path: '/hu' }, NODE)
        .transport,
    ).toEqual({ path: '/hu', host: '' })
    expect(
      shareInfoOf(
        { protocol: 'vless', port: 80, network: 'tcp', security: 'none', tcp_header_type: 'http', tcp_header_path: '/p' },
        NODE,
      ).transport,
    ).toEqual({ headerType: 'http', path: '/p', host: '' })
  })

  it('Shadowsocks 带出加密方式', () => {
    const info = shareInfoOf(
      { protocol: 'shadowsocks', port: 8388, network: 'tcp', security: 'none', ss_method: '2022-blake3-aes-256-gcm' },
      NODE,
    )
    expect(info.ssMethod).toBe('2022-blake3-aes-256-gcm')
  })
})

describe('shareInfoOf — 不可分享的情况', () => {
  it('非订阅协议给出原因', () => {
    const info = shareInfoOf({ protocol: 'socks', port: 1080 }, NODE)
    expect(info.supported).toBe(false)
    expect(info.reason).toContain('不产出订阅链接')
  })

  it('没有可用地址时给出原因', () => {
    const info = shareInfoOf({ protocol: 'vless', port: 443, security: 'tls' }, null)
    expect(info.supported).toBe(true)
    expect(info.reason).toContain('没有填地址')
    expect(shareJsonSnippet(info)).toBe('')
  })
})

describe('shareSummary', () => {
  it('一行摘要：协议 地址:端口 · 传输 · 安全层（none/tcp 省略）', () => {
    expect(
      shareSummary({ protocol: 'vless', host: 'h', port: 443, network: 'ws', security: 'tls' }),
    ).toBe('VLESS  h:443 · ws · tls')
    expect(
      shareSummary({ protocol: 'trojan', host: 'h', port: 8443, network: 'tcp', security: 'none' }),
    ).toBe('TROJAN  h:8443')
    expect(shareSummary(null)).toBe('')
  })
})
