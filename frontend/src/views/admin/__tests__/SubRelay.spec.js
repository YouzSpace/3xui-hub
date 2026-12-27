import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 订阅 → 前置入口（SubRelay.vue）。
 *
 * 覆盖四组行为：
 *  1. 空态、开关、设置保存失败回滚；
 *  2. 面板直连 / CNIX 转发切换、回填、清单复制与旧后端兼容；
 *  3. v2 配置版本过期判断、逐行测试/编辑/删除；
 *  4. 新增与编辑弹窗、证书模式、IP 回退 ACME、安装命令与重新安装提示。
 */

const { adminApi, toast } = vi.hoisted(() => ({
  adminApi: {},
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn(), warning: vi.fn() },
}))

vi.mock('@/api/admin', () => ({ adminApi }))
vi.mock('@/components/ui/Toast.vue', () => ({ useToast: () => toast }))

import SubRelay from '@/views/admin/SubRelay.vue'

const KEY = 'K'.repeat(40)

const SETTINGS = {
  sub_relay_enabled: '0',
  sub_panel_enabled: '1',
  sub_public_url: '',
  sub_relay_key: KEY,
  sub_relay_listen: '0.0.0.0:1919',
  sub_relay_tunnel_port: '11919',
  sub_relay_tunnel_connect_host: '',
  sub_relay_tunnel_connect_port: '',
  sub_relay_tunnel_origin_host: '',
  sub_relay_panel_host: 'panel.example.com',
  dns_cf_token_configured: false,
}

const ROWS = [
  {
    id: 1,
    addr: 'sub.a.com',
    mode: 'direct',
    port: 443,
    cert_mode: 'selfsigned',
    note: '香港前置',
    status: 'online',
    config_version: 'v2',
    last_check_at: new Date(Date.now() - 5 * 60_000).toISOString(),
    last_error: '',
  },
  {
    id: 2,
    addr: '1.2.3.4',
    mode: 'tunnel',
    port: 8081,
    cert_mode: 'acme',
    note: '',
    status: 'offline',
    config_version: 'v1',
    last_check_at: '',
    last_error: 'connection refused',
  },
]

const INSTALL_CMD = 'curl -fsSL https://panel.example.com/api/sub-relay/install.sh | sudo bash'
const initialClipboard = Object.getOwnPropertyDescriptor(window.navigator, 'clipboard')
const initialSecureContext = Object.getOwnPropertyDescriptor(window, 'isSecureContext')

beforeEach(() => {
  vi.clearAllMocks()
  adminApi.getSubRelaySettings = vi.fn(() => Promise.resolve({ ...SETTINGS }))
  adminApi.updateSubRelaySettings = vi.fn(() => Promise.resolve(null))
  adminApi.listSubRelays = vi.fn(() => Promise.resolve({ items: ROWS.map((r) => ({ ...r })) }))
  adminApi.createSubRelay = vi.fn(() => Promise.resolve({ id: 9, install_token: 'tok-9' }))
  adminApi.updateSubRelay = vi.fn(() => Promise.resolve(null))
  adminApi.subRelayCommand = vi.fn(() =>
    Promise.resolve({ install_command: INSTALL_CMD, install_token: 'tok-9' }),
  )
  adminApi.probeSubRelay = vi.fn(() => Promise.resolve({ status: 'online', config_version: 'v2' }))
  adminApi.deleteSubRelay = vi.fn(() => Promise.resolve(null))
})

const mounted = []
afterEach(() => {
  mounted.forEach((w) => w.unmount())
  mounted.length = 0
  document.body.innerHTML = ''
  vi.unstubAllGlobals()
  if (initialClipboard) {
    Object.defineProperty(window.navigator, 'clipboard', initialClipboard)
  } else {
    delete window.navigator.clipboard
  }
  if (initialSecureContext) {
    Object.defineProperty(window, 'isSecureContext', initialSecureContext)
  } else {
    delete window.isSecureContext
  }
})

/** 弹窗 / 确认框都挂到 document.body，所以断言要走真实 DOM */
const mountPage = async () => {
  const wrapper = mount(SubRelay, { attachTo: document.body })
  mounted.push(wrapper)
  await flushPromises()
  return wrapper
}

const rowOf = (wrapper, addr) => wrapper.findAll('tbody tr').find((tr) => tr.text().includes(addr))
const dom = (sel) => document.body.querySelector(sel)
const footerButton = (label) =>
  [...document.body.querySelectorAll('.ch-modal-footer button')].find((b) =>
    b.textContent.trim().includes(label),
  )

/** 直接操作真实 DOM 上的输入框：先 input（v-model）再 change（失焦提交） */
const typeInto = async (sel, value) => {
  const el = dom(sel)
  expect(el, `页面上找不到 ${sel}`).toBeTruthy()
  el.value = value
  el.dispatchEvent(new Event('input', { bubbles: true }))
  el.dispatchEvent(new Event('change', { bubbles: true }))
  await flushPromises()
}

const clickEl = async (sel) => {
  const el = dom(sel)
  expect(el, `页面上找不到 ${sel}`).toBeTruthy()
  el.click()
  await flushPromises()
}

const stubClipboard = () => {
  const writeText = vi.fn(() => Promise.resolve())
  Object.defineProperty(window.navigator, 'clipboard', {
    configurable: true,
    value: { writeText },
  })
  Object.defineProperty(window, 'isSecureContext', {
    configurable: true,
    value: true,
  })
  return writeText
}

describe('SubRelay.vue — 空态与开关', () => {
  it('没有前置机时给出空态文案，不渲染表头', async () => {
    adminApi.listSubRelays = vi.fn(() => Promise.resolve({ items: [] }))
    const wrapper = await mountPage()

    expect(wrapper.find('[data-test="relay-empty"]').text()).toBe(
      '还没有前置机。添加后，用户可以从这台机器拉订阅。',
    )
    expect(wrapper.find('table').exists()).toBe(false)
  })

  it('开关按后端值渲染两态，拨一下立刻提交（没有保存按钮）', async () => {
    const wrapper = await mountPage()
    const enable = wrapper.find('[data-test="sw-enable"]')
    const panel = wrapper.find('[data-test="sw-panel"]')

    expect(enable.element.checked).toBe(false)
    expect(panel.element.checked).toBe(true)
    expect(wrapper.findAll('button').some((b) => b.text().trim() === '保存')).toBe(false)

    await enable.setValue(true)
    await flushPromises()

    expect(adminApi.updateSubRelaySettings).toHaveBeenCalledTimes(1)
    expect(adminApi.updateSubRelaySettings.mock.calls[0][0]).toMatchObject({
      sub_relay_enabled: '1',
      sub_panel_enabled: '1',
      sub_relay_key: KEY,
    })
    expect(adminApi.updateSubRelaySettings.mock.calls[0][0]).not.toHaveProperty(
      'sub_relay_panel_host',
    )
    expect(enable.element.checked).toBe(true)
    expect(toast.success).toHaveBeenCalled()

    await panel.setValue(false)
    await flushPromises()
    expect(adminApi.updateSubRelaySettings).toHaveBeenCalledTimes(2)
    expect(adminApi.updateSubRelaySettings.mock.calls[1][0]).toMatchObject({
      sub_panel_enabled: '0',
    })
    expect(wrapper.text()).toContain('关闭后老用户的旧链接立即失效')
  })

  it('保存失败时开关拨回去，不让页面显示「其实没存上」的状态', async () => {
    adminApi.updateSubRelaySettings = vi.fn(() => Promise.reject(new Error('db down')))
    const wrapper = await mountPage()
    const enable = wrapper.find('[data-test="sw-enable"]')

    await enable.setValue(true)
    await flushPromises()

    expect(enable.element.checked).toBe(false)
    expect(toast.error).toHaveBeenCalledWith('db down')
  })

  it('设置读不出来也照样能用：toast 报错，开关仍可拨并提交', async () => {
    adminApi.getSubRelaySettings = vi.fn(() => Promise.reject(new Error('500')))
    const wrapper = await mountPage()

    expect(toast.error).toHaveBeenCalled()
    const enable = wrapper.find('[data-test="sw-enable"]')
    expect(enable.element.disabled).toBe(false)

    await enable.setValue(true)
    await flushPromises()
    expect(adminApi.updateSubRelaySettings).toHaveBeenCalledWith(
      expect.objectContaining({ sub_relay_enabled: '1' }),
    )
  })
})

describe('SubRelay.vue — 隧道回连与 CNIX', () => {
  it('DNS-01 Token 只显示配置状态，普通设置整包保存不携带令牌字段', async () => {
    adminApi.getSubRelaySettings = vi.fn(() =>
      Promise.resolve({
        ...SETTINGS,
        dns_cf_token_configured: true,
        dns_cf_token: 'cf_should_never_render',
      }),
    )
    const wrapper = await mountPage()

    const input = dom('[data-test="in-dns-cf-token"]')
    expect(input.type).toBe('password')
    expect(input.value).toBe('')
    expect(input.getAttribute('autocomplete')).toBe('off')
    expect(dom('[data-test="dns-token-status"]').textContent.trim()).toBe('已配置')
    expect(dom('[data-test="dns-token-hint"]').textContent).toContain('留空复用已保存 Token')
    expect(dom('[data-test="save-dns-token"]').disabled).toBe(true)

    await wrapper.find('[data-test="sw-enable"]').setValue(true)
    await flushPromises()

    const payload = adminApi.updateSubRelaySettings.mock.calls[0][0]
    expect(Object.keys(payload).sort()).toEqual(
      [
        'sub_relay_enabled',
        'sub_panel_enabled',
        'sub_public_url',
        'sub_relay_key',
        'sub_relay_listen',
        'sub_relay_tunnel_port',
        'sub_relay_tunnel_connect_host',
        'sub_relay_tunnel_connect_port',
        'sub_relay_tunnel_origin_host',
      ].sort(),
    )
    expect(payload).not.toHaveProperty('dns_cf_token')
    expect(payload).not.toHaveProperty('dns_cf_token_configured')
    expect(payload).not.toHaveProperty('sub_relay_panel_host')
  })

  it('保存 DNS-01 Token 仅提交新值，成功后清空输入并切到已配置', async () => {
    await mountPage()

    expect(dom('[data-test="dns-token-status"]').textContent.trim()).toBe('未配置')
    expect(dom('[data-test="dns-token-hint"]').textContent).toContain('未配置')
    await typeInto('[data-test="in-dns-cf-token"]', '  cf_secret_token_888  ')
    expect(dom('[data-test="save-dns-token"]').disabled).toBe(false)

    await clickEl('[data-test="save-dns-token"]')

    expect(adminApi.updateSubRelaySettings).toHaveBeenCalledTimes(1)
    expect(adminApi.updateSubRelaySettings).toHaveBeenCalledWith({
      dns_cf_token: 'cf_secret_token_888',
    })
    expect(dom('[data-test="in-dns-cf-token"]').value).toBe('')
    expect(dom('[data-test="dns-token-status"]').textContent.trim()).toBe('已配置')
    expect(dom('[data-test="dns-token-hint"]').textContent).toContain('已配置')
    expect(toast.success).toHaveBeenCalledWith('Cloudflare DNS-01 Token 已保存')
  })

  it('DNS-01 Token 保存失败时保留输入并报告错误', async () => {
    adminApi.updateSubRelaySettings = vi.fn(() =>
      Promise.reject(new Error('token save failed')),
    )
    await mountPage()

    await typeInto('[data-test="in-dns-cf-token"]', 'cf_retry_token')
    await clickEl('[data-test="save-dns-token"]')

    expect(adminApi.updateSubRelaySettings).toHaveBeenCalledWith({
      dns_cf_token: 'cf_retry_token',
    })
    expect(dom('[data-test="in-dns-cf-token"]').value).toBe('cf_retry_token')
    expect(dom('[data-test="dns-token-status"]').textContent.trim()).toBe('未配置')
    expect(toast.error).toHaveBeenCalledWith('token save failed')
  })

  it('旧后端缺新增字段时默认面板直连，列表缺 cert_mode 也按 ACME 兼容', async () => {
    adminApi.getSubRelaySettings = vi.fn(() =>
      Promise.resolve({
        sub_relay_enabled: '0',
        sub_panel_enabled: '1',
        sub_public_url: '',
        sub_relay_key: KEY,
        sub_relay_listen: '0.0.0.0:1919',
        sub_relay_tunnel_port: '11919',
      }),
    )
    adminApi.listSubRelays = vi.fn(() =>
      Promise.resolve({
        items: [{ ...ROWS[0], cert_mode: undefined }],
      }),
    )
    const wrapper = await mountPage()

    expect(dom('[data-test="tunnel-mode-direct"]').checked).toBe(true)
    expect(dom('[data-test="cnix-checklist"]')).toBeNull()
    expect(rowOf(wrapper, 'sub.a.com').text()).toContain('自动 HTTPS')

    await clickEl('[data-test="tunnel-mode-cnix"]')
    expect(dom('[data-test="cnix-target"]').textContent).toBe('面板地址未提供:11919')

    await rowOf(wrapper, 'sub.a.com').find('[data-test="row-edit"]').trigger('click')
    await flushPromises()
    expect(dom('[data-test="cert-acme"]').checked).toBe(true)
    expect(dom('[data-test="cert-selfsigned"]').disabled).toBe(false)
  })

  it('CNIX 模式保存地址/端口与清单，切回面板直连时清空并落库', async () => {
    await mountPage()

    await clickEl('[data-test="tunnel-mode-cnix"]')
    expect(adminApi.updateSubRelaySettings).not.toHaveBeenCalled()
    expect(dom('[data-test="cnix-checklist"]').textContent).toContain(
      'CNIX 官方公开 API 当前不能自动创建规则',
    )
    expect(dom('[data-test="cnix-checklist"]').textContent).toContain(
      '在 CNIX 控制台创建/核对',
    )

    await typeInto('[data-test="in-connect-host"]', ' CNIX.Example.COM ')
    expect(adminApi.updateSubRelaySettings).toHaveBeenLastCalledWith(
      expect.objectContaining({
        sub_relay_tunnel_port: '11919',
        sub_relay_tunnel_connect_host: 'cnix.example.com',
        sub_relay_tunnel_connect_port: '',
      }),
    )

    await typeInto('[data-test="in-connect-port"]', '18443')
    expect(adminApi.updateSubRelaySettings).toHaveBeenLastCalledWith(
      expect.objectContaining({
        sub_relay_tunnel_port: '11919',
        sub_relay_tunnel_connect_host: 'cnix.example.com',
        sub_relay_tunnel_connect_port: '18443',
      }),
    )
    expect(dom('[data-test="cnix-rule"]').textContent).toBe('SUB-PANEL')
    expect(dom('[data-test="cnix-protocol"]').textContent).toBe('TCP')
    expect(dom('[data-test="cnix-host"]').textContent).toBe('cnix.example.com')
    expect(dom('[data-test="cnix-port"]').textContent).toBe('18443')
    expect(dom('[data-test="cnix-target"]').textContent).toBe('panel.example.com:11919')
    expect(dom('[data-test="cnix-enabled"]').textContent).toBe('启用')

    await clickEl('[data-test="tunnel-mode-direct"]')
    expect(adminApi.updateSubRelaySettings).toHaveBeenLastCalledWith(
      expect.objectContaining({
        sub_relay_tunnel_connect_host: '',
        sub_relay_tunnel_connect_port: '',
      }),
    )
    expect(dom('[data-test="cnix-checklist"]')).toBeNull()
    expect(dom('[data-test="tunnel-mode-direct"]').checked).toBe(true)
    expect(toast.success).toHaveBeenCalledWith('已切换为面板直连')
  })

  it('切回直连保存失败时恢复 CNIX 模式与地址/端口', async () => {
    adminApi.getSubRelaySettings = vi.fn(() =>
      Promise.resolve({
        ...SETTINGS,
        sub_relay_tunnel_connect_host: 'cnix.example.com',
        sub_relay_tunnel_connect_port: '18443',
      }),
    )
    adminApi.updateSubRelaySettings = vi.fn(() => Promise.reject(new Error('settings down')))
    await mountPage()

    expect(dom('[data-test="tunnel-mode-cnix"]').checked).toBe(true)
    await clickEl('[data-test="tunnel-mode-direct"]')

    expect(dom('[data-test="tunnel-mode-cnix"]').checked).toBe(true)
    expect(dom('[data-test="in-connect-host"]').value).toBe('cnix.example.com')
    expect(dom('[data-test="in-connect-port"]').value).toBe('18443')
    expect(dom('[data-test="cnix-checklist"]')).toBeTruthy()
    expect(toast.error).toHaveBeenCalledWith('settings down')
  })

  it('CNIX 回源目标地址实时覆盖清单目标，清空保存后回退只读面板地址', async () => {
    const writeText = stubClipboard()
    await mountPage()
    await clickEl('[data-test="tunnel-mode-cnix"]')

    const originInput = dom('[data-test="in-origin-host"]')
    expect(originInput.placeholder).toContain('面板源站公网 IP/域名')
    expect(originInput.placeholder).toContain('不带协议端口')
    expect(originInput.value).toBe('')
    expect(dom('[data-test="cnix-target"]').textContent).toBe('panel.example.com:11919')

    originInput.value = ' Origin.Example.COM '
    originInput.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()
    expect(adminApi.updateSubRelaySettings).not.toHaveBeenCalled()
    expect(dom('[data-test="cnix-target"]').textContent).toBe('Origin.Example.COM:11919')

    originInput.dispatchEvent(new Event('change', { bubbles: true }))
    await flushPromises()
    expect(adminApi.updateSubRelaySettings).toHaveBeenLastCalledWith(
      expect.objectContaining({
        sub_relay_tunnel_origin_host: 'origin.example.com',
        sub_relay_tunnel_port: '11919',
      }),
    )
    expect(dom('[data-test="in-origin-host"]').value).toBe('origin.example.com')
    expect(dom('[data-test="cnix-target"]').textContent).toBe('origin.example.com:11919')
    await clickEl('[data-test="copy-cnix-target"]')
    expect(writeText).toHaveBeenLastCalledWith('origin.example.com:11919')

    await typeInto('[data-test="in-origin-host"]', '   ')
    expect(adminApi.updateSubRelaySettings).toHaveBeenLastCalledWith(
      expect.objectContaining({ sub_relay_tunnel_origin_host: '' }),
    )
    expect(dom('[data-test="in-origin-host"]').value).toBe('')
    expect(dom('[data-test="cnix-target"]').textContent).toBe('panel.example.com:11919')
  })

  it('清空 CNIX 回源目标地址保存失败时恢复原值与清单目标', async () => {
    adminApi.getSubRelaySettings = vi.fn(() =>
      Promise.resolve({
        ...SETTINGS,
        sub_relay_tunnel_connect_host: 'cnix.example.com',
        sub_relay_tunnel_connect_port: '18443',
        sub_relay_tunnel_origin_host: 'origin.example.com',
      }),
    )
    adminApi.updateSubRelaySettings = vi.fn(() => Promise.reject(new Error('origin down')))
    await mountPage()

    expect(dom('[data-test="in-origin-host"]').value).toBe('origin.example.com')
    expect(dom('[data-test="cnix-target"]').textContent).toBe('origin.example.com:11919')
    await typeInto('[data-test="in-origin-host"]', '')

    expect(adminApi.updateSubRelaySettings).toHaveBeenLastCalledWith(
      expect.objectContaining({ sub_relay_tunnel_origin_host: '' }),
    )
    expect(dom('[data-test="in-origin-host"]').value).toBe('origin.example.com')
    expect(dom('[data-test="cnix-target"]').textContent).toBe('origin.example.com:11919')
    expect(toast.error).toHaveBeenCalledWith('origin down')
  })

  it('CNIX 清单可整份复制，也可逐字段复制', async () => {
    adminApi.getSubRelaySettings = vi.fn(() =>
      Promise.resolve({
        ...SETTINGS,
        sub_relay_tunnel_connect_host: 'cnix.example.com',
        sub_relay_tunnel_connect_port: '18443',
      }),
    )
    const writeText = stubClipboard()
    await mountPage()

    await clickEl('[data-test="copy-cnix-all"]')
    expect(writeText).toHaveBeenNthCalledWith(
      1,
      [
        '规则名（建议）：SUB-PANEL',
        '协议：TCP',
        '入口节点 / 地址：cnix.example.com',
        '入口端口：18443',
        '目标：panel.example.com:11919',
        '启用状态：启用',
      ].join('\n'),
    )

    await clickEl('[data-test="copy-cnix-host"]')
    expect(writeText).toHaveBeenNthCalledWith(2, 'cnix.example.com')
    await clickEl('[data-test="copy-cnix-target"]')
    expect(writeText).toHaveBeenNthCalledWith(3, 'panel.example.com:11919')
  })
})

describe('SubRelay.vue — 前置机列表', () => {
  it('配置版本落后于 v2 的机器标「已过期」，最新的不标', async () => {
    const wrapper = await mountPage()

    expect(rowOf(wrapper, 'sub.a.com').text()).not.toContain('已过期')
    expect(rowOf(wrapper, '1.2.3.4').text()).toContain('已过期')
    expect(rowOf(wrapper, 'sub.a.com').text()).toContain('直连')
    expect(rowOf(wrapper, 'sub.a.com').text()).toContain('自签名证书')
    expect(rowOf(wrapper, 'sub.a.com').text()).toContain('香港前置')
    expect(rowOf(wrapper, 'sub.a.com').text()).toContain('5 分钟前')
    expect(rowOf(wrapper, '1.2.3.4').text()).toContain('隧道')
    expect(rowOf(wrapper, '1.2.3.4').text()).toContain('自动 HTTPS')
    expect(rowOf(wrapper, '1.2.3.4').text()).toContain('离线')

    const editButtons = wrapper.findAll('[data-test="row-edit"]')
    expect(editButtons).toHaveLength(2)
    expect(editButtons.every((button) => button.attributes('disabled') === undefined)).toBe(true)
  })

  it('点「测试」按行探测，状态就地更新成在线、过期徽章随之消失', async () => {
    const wrapper = await mountPage()
    expect(rowOf(wrapper, '1.2.3.4').text()).toContain('离线')

    await rowOf(wrapper, '1.2.3.4').find('[data-test="row-probe"]').trigger('click')
    await flushPromises()

    expect(adminApi.probeSubRelay).toHaveBeenCalledWith(2)
    const row = rowOf(wrapper, '1.2.3.4')
    expect(row.text()).toContain('在线')
    expect(row.text()).not.toContain('离线')
    expect(row.text()).not.toContain('已过期')
    expect(toast.success).toHaveBeenCalled()
  })

  it('删除要过二次确认：取消不发请求，确认后删并重新拉列表', async () => {
    const confirmMock = vi.fn(() => false)
    vi.stubGlobal('confirm', confirmMock)
    const wrapper = await mountPage()

    await rowOf(wrapper, '1.2.3.4').find('[data-test="row-delete"]').trigger('click')
    await flushPromises()

    expect(confirmMock).toHaveBeenCalled()
    expect(confirmMock.mock.calls[0][0]).toContain('1.2.3.4')
    expect(adminApi.deleteSubRelay).not.toHaveBeenCalled()
    expect(adminApi.listSubRelays).toHaveBeenCalledTimes(1)

    confirmMock.mockReturnValue(true)
    await rowOf(wrapper, '1.2.3.4').find('[data-test="row-delete"]').trigger('click')
    await flushPromises()

    expect(adminApi.deleteSubRelay).toHaveBeenCalledWith(2)
    expect(adminApi.listSubRelays).toHaveBeenCalledTimes(2)
  })
})

describe('SubRelay.vue — 新增与编辑前置机', () => {
  it('新增默认选择 CNIX 隧道与 3999 端口，提交后切「安装命令」视图', async () => {
    const wrapper = await mountPage()

    await wrapper.find('[data-test="add-relay"]').trigger('click')
    await flushPromises()
    expect(document.body.textContent).toContain('添加前置机')
    expect(dom('[data-test="mode-tunnel"]').checked).toBe(true)

    await typeInto('[data-test="add-addr"]', 'sub.new.com')
    expect(dom('[data-test="add-port"]').value).toBe('3999')
    await typeInto('[data-test="add-note"]', '新机器')

    footerButton('添加').click()
    await flushPromises()

    expect(adminApi.createSubRelay).toHaveBeenCalledWith({
      addr: 'sub.new.com',
      mode: 'tunnel',
      port: 3999,
      cert_mode: 'acme',
      tunnel_connect_host: '',
      tunnel_connect_port: '11919',
      tunnel_origin_host: 'panel.example.com',
      note: '新机器',
    })
    const ta = dom('[data-test="install-command"]')
    expect(ta).toBeTruthy()
    expect(ta.readOnly).toBe(true)
    expect(ta.rows).toBe(3)
    expect(ta.value).toBe(INSTALL_CMD)
    expect(document.body.textContent).toContain('记得在 DNS 给该域名加一条 A 记录指向这台机器')
    expect(adminApi.listSubRelays).toHaveBeenCalledTimes(2)

    footerButton('完成').click()
    await flushPromises()
    expect(dom('[data-test="install-command"]')).toBeNull()
  })

  it('地址填纯 IP 时端口默认 8081；用户改端口并主动选直连后保持直连', async () => {
    const wrapper = await mountPage()

    await wrapper.find('[data-test="add-relay"]').trigger('click')
    await flushPromises()
    expect(dom('[data-test="mode-tunnel"]').checked).toBe(true)

    await typeInto('[data-test="add-addr"]', '1.2.3.4')
    expect(dom('[data-test="add-port"]').value).toBe('8081')

    await typeInto('[data-test="add-port"]', '8443')
    await typeInto('[data-test="add-addr"]', 'sub.new.com')
    expect(dom('[data-test="add-port"]').value).toBe('8443')

    await clickEl('[data-test="mode-direct"]')
    footerButton('添加').click()
    await flushPromises()
    expect(adminApi.createSubRelay).toHaveBeenCalledWith(
      expect.objectContaining({
        mode: 'direct',
        port: 8443,
        cert_mode: 'acme',
        tunnel_connect_host: '',
        tunnel_connect_port: '',
        tunnel_origin_host: '',
      }),
    )
  })

  it('域名可选自签名证书并展示续期说明；改成 IP 时禁用并回退 ACME', async () => {
    const wrapper = await mountPage()

    await wrapper.find('[data-test="add-relay"]').trigger('click')
    await flushPromises()
    await typeInto('[data-test="add-addr"]', 'sub.new.com')
    await clickEl('[data-test="cert-selfsigned"]')

    expect(dom('[data-test="cert-selfsigned"]').checked).toBe(true)
    const info = dom('[data-test="selfsigned-info"]').textContent
    expect(info).toContain('证书含域名 SAN')
    expect(info).toContain('systemd timer 每日检查')
    expect(info).toContain('到期前自动续签并 reload nginx')
    expect(info).toContain('默认不信任自签名证书')
    expect(info).toContain('仅对该行跳过证书校验')

    await typeInto('[data-test="add-addr"]', '1.2.3.4')
    expect(dom('[data-test="cert-selfsigned"]').disabled).toBe(true)
    expect(dom('[data-test="cert-acme"]').checked).toBe(true)
    expect(dom('[data-test="selfsigned-info"]')).toBeNull()
    expect(dom('[data-test="cert-ip-hint"]').textContent).toContain('保持原明文 HTTP 模式')

    footerButton('添加').click()
    await flushPromises()
    expect(adminApi.createSubRelay).toHaveBeenCalledWith(
      expect.objectContaining({ addr: '1.2.3.4', port: 8081, cert_mode: 'acme' }),
    )
  })

  it('编辑行可提交完整配置，保存后刷新列表并提示重新复制安装命令', async () => {
    const wrapper = await mountPage()
    await rowOf(wrapper, 'sub.a.com').find('[data-test="row-edit"]').trigger('click')
    await flushPromises()

    expect(document.body.textContent).toContain('编辑前置机')
    expect(dom('[data-test="add-addr"]').value).toBe('sub.a.com')
    expect(dom('[data-test="mode-direct"]').checked).toBe(true)
    expect(dom('[data-test="add-port"]').value).toBe('443')
    expect(dom('[data-test="cert-selfsigned"]').checked).toBe(true)
    expect(dom('[data-test="add-note"]').value).toBe('香港前置')

    await clickEl('[data-test="mode-tunnel"]')
    await typeInto('[data-test="add-port"]', '8443')
    await typeInto('[data-test="add-cnix-host"]', 'cnix-edit.example.com')
    await typeInto('[data-test="add-cnix-port"]', '26162')
    await typeInto('[data-test="add-cnix-origin"]', 'origin-edit.example.com')
    await typeInto('[data-test="add-note"]', '新备注')
    footerButton('保存').click()
    await flushPromises()

    expect(adminApi.updateSubRelay).toHaveBeenCalledWith(1, {
      addr: 'sub.a.com',
      mode: 'tunnel',
      port: 8443,
      cert_mode: 'selfsigned',
      tunnel_connect_host: 'cnix-edit.example.com',
      tunnel_connect_port: '26162',
      tunnel_origin_host: 'origin-edit.example.com',
      note: '新备注',
    })
    expect(adminApi.subRelayCommand).toHaveBeenCalledWith(1)
    expect(adminApi.listSubRelays).toHaveBeenCalledTimes(2)
    expect(toast.success).toHaveBeenCalledWith(
      expect.stringMatching(/配置已更新.*重新复制安装命令/),
    )
    expect(dom('[data-test="install-command"]').value).toBe(INSTALL_CMD)
    expect(document.body.textContent).toContain('配置已更新')
  })

  it('编辑 IP 行时自签名禁用；保存失败留在表单并报错', async () => {
    adminApi.updateSubRelay = vi.fn(() => Promise.reject(new Error('update down')))
    const wrapper = await mountPage()
    await rowOf(wrapper, '1.2.3.4').find('[data-test="row-edit"]').trigger('click')
    await flushPromises()

    expect(dom('[data-test="add-addr"]').value).toBe('1.2.3.4')
    expect(dom('[data-test="mode-tunnel"]').checked).toBe(true)
    expect(dom('[data-test="cert-acme"]').checked).toBe(true)
    expect(dom('[data-test="cert-selfsigned"]').disabled).toBe(true)

    footerButton('保存').click()
    await flushPromises()

    expect(adminApi.updateSubRelay).toHaveBeenCalledWith(2, {
      addr: '1.2.3.4',
      mode: 'tunnel',
      port: 8081,
      cert_mode: 'acme',
      tunnel_connect_host: '',
      tunnel_connect_port: '11919',
      tunnel_origin_host: 'panel.example.com',
      note: '',
    })
    expect(toast.error).toHaveBeenCalledWith('update down')
    expect(dom('[data-test="add-submit"]')).toBeTruthy()
    expect(adminApi.listSubRelays).toHaveBeenCalledTimes(1)
  })

  it('地址不合法时不提交，只在字段下报错', async () => {
    const wrapper = await mountPage()

    await wrapper.find('[data-test="add-relay"]').trigger('click')
    await flushPromises()

    await typeInto('[data-test="add-addr"]', 'http://sub.new.com/api')
    footerButton('添加').click()
    await flushPromises()

    expect(adminApi.createSubRelay).not.toHaveBeenCalled()
    expect(document.body.textContent).toContain('地址要填 IP 或域名')
  })

  it('全局 CNIX 默认值自动带入弹窗，可分别修改本机端口与 CNIX 入口端口', async () => {
    adminApi.getSubRelaySettings = vi.fn(() =>
      Promise.resolve({
        ...SETTINGS,
        sub_relay_tunnel_connect_host: '163.223.125.8',
        sub_relay_tunnel_connect_port: '26162',
        sub_relay_tunnel_origin_host: '64.90.17.200',
      }),
    )
    const wrapper = await mountPage()

    await wrapper.find('[data-test="add-relay"]').trigger('click')
    await flushPromises()
    expect(dom('[data-test="add-cnix-host"]').value).toBe('163.223.125.8')
    expect(dom('[data-test="add-cnix-port"]').value).toBe('26162')
    expect(dom('[data-test="add-cnix-origin"]').value).toBe('64.90.17.200')

    await typeInto('[data-test="add-addr"]', 'sub2.qdian.sbs')
    await typeInto('[data-test="add-port"]', '3998')
    await typeInto('[data-test="add-cnix-port"]', '26262')
    expect(dom('[data-test="relay-cnix-summary"]').textContent).toContain(
      '163.223.125.8:26262',
    )
    expect(dom('[data-test="relay-cnix-summary"]').textContent).toContain('64.90.17.200:11919')

    footerButton('添加').click()
    await flushPromises()
    expect(adminApi.createSubRelay).toHaveBeenCalledWith({
      addr: 'sub2.qdian.sbs',
      mode: 'tunnel',
      port: 3998,
      cert_mode: 'acme',
      tunnel_connect_host: '163.223.125.8',
      tunnel_connect_port: '26262',
      tunnel_origin_host: '64.90.17.200',
      note: '',
    })
  })
})

describe('SubRelay.vue — 链接预览', () => {
  it('留空沿用面板域名，填了就实时换成对外展示地址并落库', async () => {
    const wrapper = await mountPage()
    const preview = () => wrapper.find('[data-test="preview-url"]').text()

    expect(preview()).toBe('(沿用面板域名)/api/sub/<用户token>')

    await typeInto('[data-test="in-public-url"]', ' https://sub.example.com/ ')
    await flushPromises()

    expect(preview()).toBe('https://sub.example.com/api/sub/<用户token>')
    expect(adminApi.updateSubRelaySettings).toHaveBeenCalledWith(
      expect.objectContaining({ sub_public_url: 'https://sub.example.com' }),
    )
  })
})
