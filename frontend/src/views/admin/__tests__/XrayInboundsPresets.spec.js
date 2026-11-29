import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { INBOUND_PRESETS } from '@/composables/inboundPresets'

/**
 * 入站表单 · 常用模板（对齐 FLYX 的 inbound-form-modal「模板」区）。
 *
 * 盯三件事：
 *   ① 新建时出现模板 chip，编辑已有入站时不出现（避免误点换掉线上协议层）；
 *   ② 点一套模板 = 协议/传输/安全层 + 预设默认值就位，端口/tag/证书不动；
 *   ③ 高亮只在「唯一命中」时出现，手改到没有模板覆盖的组合时整排不亮。
 */

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {
    listXrayInbounds: vi.fn(),
    createXrayInbound: vi.fn(),
    updateXrayInbound: vi.fn(),
    listXrayCertificates: vi.fn(),
    getXrayCertificatePem: vi.fn(),
    issueXrayCertificate: vi.fn(),
  },
  toast: { success: vi.fn(), error: vi.fn() },
}))

vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ useToast: () => toast }))
vi.mock('@/components/admin/XrayNodePicker.vue', () => ({
  default: {
    name: 'XrayNodePicker',
    props: ['modelValue'],
    emits: ['update:modelValue'],
    mounted() {
      this.$emit('update:modelValue', 1)
    },
    template: '<div class="picker-stub"></div>',
  },
}))

import XrayInbounds from '@/views/admin/XrayInbounds.vue'

const mounted = []
const mountInbounds = async () => {
  adminApi.listXrayInbounds.mockResolvedValue({ inbounds: [] })
  adminApi.listXrayCertificates.mockResolvedValue({ certificates: [{ id: 9, name: 'wild', domain: 'a.example.com' }] })
  const wrapper = mount(XrayInbounds, { attachTo: document.body })
  mounted.push(wrapper)
  await flushPromises()
  return wrapper
}

beforeEach(() => {
  vi.clearAllMocks()
  document.body.innerHTML = ''
})
afterEach(() => {
  mounted.forEach((w) => w.unmount())
  mounted.length = 0
})

const presetButton = (label) =>
  [...document.body.querySelectorAll('.an-preset')].find((b) =>
    (b.textContent || '').includes(label),
  )

describe('InboundFormFields — 常用模板', () => {
  it('新建时显示全部模板；编辑时不显示', async () => {
    const wrapper = await mountInbounds()
    wrapper.vm.openCreate()
    await flushPromises()

    expect(document.body.querySelectorAll('.an-preset').length).toBe(INBOUND_PRESETS.length)

    wrapper.vm.openEdit({
      id: 5,
      tag: 'vless-443',
      protocol: 'vless',
      port: 443,
      listen: '0.0.0.0',
      network: 'tcp',
      security: 'reality',
      enabled: true,
    })
    await flushPromises()
    expect(document.body.querySelectorAll('.an-preset').length).toBe(0)
  })

  it('点 VLESS+WS+TLS：协议/传输/安全层与 ws 默认路径就位，其它字段不动', async () => {
    const wrapper = await mountInbounds()
    wrapper.vm.openCreate()
    await flushPromises()

    Object.assign(wrapper.vm.form, { port: 2087, tag: 'keep-me', ws_path: '/old' })
    await flushPromises()

    presetButton('VLESS + WS + TLS').click()
    await flushPromises()

    expect(wrapper.vm.form.protocol).toBe('vless')
    expect(wrapper.vm.form.network).toBe('ws')
    expect(wrapper.vm.form.security).toBe('tls')
    expect(wrapper.vm.form.ws_path).toBe('/')
    expect(wrapper.vm.form.port).toBe(2087)
    expect(wrapper.vm.form.tag).toBe('keep-me')
  })

  it('点 Trojan+TLS 后高亮该模板；切到没有模板覆盖的组合时高亮消失', async () => {
    const wrapper = await mountInbounds()
    wrapper.vm.openCreate()
    await flushPromises()

    presetButton('Trojan + TCP + TLS').click()
    await flushPromises()
    expect(presetButton('Trojan + TCP + TLS').classList.contains('an-preset--on')).toBe(true)

    // vless + ws + tls 也命中 vless-ws-tls —— 仍是唯一命中，应该亮
    await wrapper.vm.$nextTick()
    wrapper.vm.form.network = 'ws'
    wrapper.vm.form.protocol = 'vless'
    await flushPromises()
    expect(presetButton('VLESS + WS + TLS').classList.contains('an-preset--on')).toBe(true)

    // hysteria 是 hysteria/tls，命中 hysteria2 模板
    wrapper.vm.form.protocol = 'hysteria'
    await flushPromises()
    expect(presetButton('Hysteria2').classList.contains('an-preset--on')).toBe(true)

    // 模板里没有 vless+grpc+none：整排都不亮
    wrapper.vm.form.protocol = 'vless'
    wrapper.vm.form.network = 'grpc'
    wrapper.vm.form.security = 'none'
    await flushPromises()
    expect(document.body.querySelectorAll('.an-preset--on').length).toBe(0)
  })

  it('模板预填后协议联动仍然生效（选 Reality 模板时传输合法）', async () => {
    const wrapper = await mountInbounds()
    wrapper.vm.openCreate()
    await flushPromises()

    // 先把表单弄成「非法 Reality 组合」的起点：vmess + ws + none
    Object.assign(wrapper.vm.form, { protocol: 'vmess', network: 'ws', security: 'none' })
    await flushPromises()

    presetButton('VLESS + Reality + Vision').click()
    await flushPromises()

    expect(wrapper.vm.form.protocol).toBe('vless')
    expect(wrapper.vm.form.security).toBe('reality')
    expect(['tcp', 'xhttp', 'grpc']).toContain(wrapper.vm.form.network)
  })
})
