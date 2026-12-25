import { describe, it, expect, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { ref } from 'vue'

const state = vi.hoisted(() => ({ refs: {} }))

vi.mock('@/components/admin/inbound/formContext', () => ({
  useInboundCtx: () => state.refs,
}))

import InboundVlessEncFields from '@/components/admin/inbound/InboundVlessEncFields.vue'

const DEC = 'mlkem768x25519plus.native.600s.' + 'A'.repeat(86)
const ENC = 'mlkem768x25519plus.native.0rtt.' + 'A'.repeat(1579)

const mountFields = (overrides = {}) => {
  state.refs = {
    form: ref({ protocol: 'vless', vless_decryption: 'none', vless_encryption: 'none' }),
    modalOpen: ref(true),
    nodeId: ref(1),
    clientTargets: ref([]),
    generatingVlessEnc: ref(false),
    generateVlessEncryption: vi.fn(),
    clearVlessEncryption: vi.fn(),
    ...overrides,
  }
  return mount(InboundVlessEncFields)
}

const findButton = (wrapper, text) =>
  wrapper.findAll('button').find((b) => b.text().includes(text))

describe('InboundVlessEncFields — 展示与交互', () => {
  it('仅 VLESS 渲染面板', () => {
    const hidden = mountFields({ form: ref({ protocol: 'vmess' }) })
    expect(hidden.find('.ve').exists()).toBe(false)
  })

  it('默认未启用：状态胶囊与 none 文本值，清除按钮禁用', () => {
    const w = mountFields()
    expect(w.find('.ve').exists()).toBe(true)
    expect(w.find('.ve-status').text()).toContain('未启用')
    const areas = w.findAll('textarea')
    expect(areas).toHaveLength(2)
    expect(areas[0].element.value).toBe('none')
    expect(areas[1].element.value).toBe('none')
    expect(findButton(w, '清除').attributes('disabled')).toBeDefined()
    expect(w.findAll('.copy-btn')).toHaveLength(0)
  })

  it('已有密钥：显示已启用、识别算法、提供复制与清除', async () => {
    const w = mountFields({
      form: ref({ protocol: 'vless', vless_decryption: DEC, vless_encryption: ENC }),
    })
    expect(w.find('.ve-status').text()).toContain('已启用')
    expect(w.find('.ve-selected').text()).toContain('ML-KEM-768')
    expect(w.findAll('.copy-btn')).toHaveLength(2)
    const clear = findButton(w, '清除')
    expect(clear.attributes('disabled')).toBeUndefined()
    await clear.trigger('click')
    expect(state.refs.clearVlessEncryption).toHaveBeenCalledTimes(1)
  })

  it('点击生成按钮按当前算法调用 generateVlessEncryption', async () => {
    const w = mountFields()
    await findButton(w, '生成密钥').trigger('click')
    expect(state.refs.generateVlessEncryption).toHaveBeenCalledWith('x25519')
  })

  it('编辑文本框会写回注入的表单模型', async () => {
    const w = mountFields()
    const areas = w.findAll('textarea')
    await areas[0].setValue(DEC)
    await areas[1].setValue(ENC)
    expect(state.refs.form.value.vless_decryption).toBe(DEC)
    expect(state.refs.form.value.vless_encryption).toBe(ENC)
  })
})

describe('InboundVlessEncFields — sing-box 兼容提示', () => {
  it('启用且公共组（空目标）时提示 sing-box 不会下发', () => {
    const w = mountFields({
      form: ref({ protocol: 'vless', vless_decryption: DEC, vless_encryption: ENC }),
    })
    expect(w.find('.ve-warn').exists()).toBe(true)
    expect(w.find('.ve-warn').text()).toContain('sing-box')
  })

  it('目标仅包含 clash 时不显示 sing-box 提示', () => {
    const w = mountFields({
      form: ref({ protocol: 'vless', vless_decryption: DEC, vless_encryption: ENC }),
      clientTargets: ref(['clash']),
    })
    expect(w.find('.ve-warn').exists()).toBe(false)
  })

  it('目标包含 sing-box 时显示提示', () => {
    const w = mountFields({
      form: ref({ protocol: 'vless', vless_decryption: DEC, vless_encryption: ENC }),
      clientTargets: ref(['clash', 'singbox']),
    })
    expect(w.find('.ve-warn').exists()).toBe(true)
  })
})
