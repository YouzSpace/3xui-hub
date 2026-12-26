import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'

/**
 * 订阅 → 前置入口（SubRelay.vue）。
 *
 * 守六件事（设计 docs/system-design.md 6.2~6.6）：
 *  1. 没有前置机时给出空态文案，不是一张空表；
 *  2. 开关一拨就落库（没有「保存」按钮），两态都按后端值渲染；
 *  3. 添加前置机：提交后弹窗切成「安装命令」视图，命令来自 subRelayCommand；
 *  4. 配置版本落后于 v1 的行显式标「已过期」；
 *  5. 「测试」按行探测并把状态就地更新；
 *  6. 删除必须过二次确认，取消时绝不发请求。
 * 另外两条：链接预览随「对外展示地址」实时变化；纯 IP 地址默认端口 8081。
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
}

const ROWS = [
  {
    id: 1,
    addr: 'sub.a.com',
    mode: 'direct',
    port: 443,
    note: '香港前置',
    status: 'online',
    config_version: 'v1',
    last_check_at: new Date(Date.now() - 5 * 60_000).toISOString(),
    last_error: '',
  },
  {
    id: 2,
    addr: '1.2.3.4',
    mode: 'tunnel',
    port: 8081,
    note: '',
    status: 'offline',
    config_version: 'v0',
    last_check_at: '',
    last_error: 'connection refused',
  },
]

const INSTALL_CMD = 'curl -fsSL https://panel.example.com/api/sub-relay/install.sh | sudo bash'

beforeEach(() => {
  vi.clearAllMocks()
  adminApi.getSubRelaySettings = vi.fn(() => Promise.resolve({ ...SETTINGS }))
  adminApi.updateSubRelaySettings = vi.fn(() => Promise.resolve(null))
  adminApi.listSubRelays = vi.fn(() => Promise.resolve({ items: ROWS.map((r) => ({ ...r })) }))
  adminApi.createSubRelay = vi.fn(() => Promise.resolve({ id: 9, install_token: 'tok-9' }))
  adminApi.subRelayCommand = vi.fn(() =>
    Promise.resolve({ install_command: INSTALL_CMD, install_token: 'tok-9' }),
  )
  adminApi.probeSubRelay = vi.fn(() => Promise.resolve({ status: 'online', config_version: 'v1' }))
  adminApi.deleteSubRelay = vi.fn(() => Promise.resolve(null))
})

const mounted = []
afterEach(() => {
  mounted.forEach((w) => w.unmount())
  mounted.length = 0
  document.body.innerHTML = ''
  vi.unstubAllGlobals()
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
  el.dispatchEvent(new Event('input'))
  el.dispatchEvent(new Event('change'))
  await flushPromises()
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

    // 后端给 '0' / '1'：一个关一个开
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
    expect(enable.element.checked).toBe(true)
    expect(toast.success).toHaveBeenCalled()

    // 再拨回去：'1' → '0'
    await panel.setValue(false)
    await flushPromises()
    expect(adminApi.updateSubRelaySettings).toHaveBeenCalledTimes(2)
    expect(adminApi.updateSubRelaySettings.mock.calls[1][0]).toMatchObject({
      sub_panel_enabled: '0',
    })
    // 关掉面板域名订阅时，红字提示要在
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

describe('SubRelay.vue — 前置机列表', () => {
  it('配置版本落后于 v1 的机器标「已过期」，最新的不标', async () => {
    const wrapper = await mountPage()

    expect(rowOf(wrapper, 'sub.a.com').text()).not.toContain('已过期')
    expect(rowOf(wrapper, '1.2.3.4').text()).toContain('已过期')
    // 模式、备注、相对时间都落在行里
    expect(rowOf(wrapper, 'sub.a.com').text()).toContain('直连')
    expect(rowOf(wrapper, 'sub.a.com').text()).toContain('香港前置')
    expect(rowOf(wrapper, 'sub.a.com').text()).toContain('5 分钟前')
    expect(rowOf(wrapper, '1.2.3.4').text()).toContain('隧道')
    expect(rowOf(wrapper, '1.2.3.4').text()).toContain('离线')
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

describe('SubRelay.vue — 添加前置机', () => {
  it('提交后弹窗切「安装命令」视图，命令来自 subRelayCommand', async () => {
    const wrapper = await mountPage()

    await wrapper.find('[data-test="add-relay"]').trigger('click')
    await flushPromises()
    expect(document.body.textContent).toContain('添加前置机')

    await typeInto('[data-test="add-addr"]', 'sub.new.com')
    // 域名 → 端口默认 443
    expect(dom('[data-test="add-port"]').value).toBe('443')
    await typeInto('[data-test="add-note"]', '新机器')

    footerButton('添加').click()
    await flushPromises()

    expect(adminApi.createSubRelay).toHaveBeenCalledWith({
      addr: 'sub.new.com',
      mode: 'direct',
      port: 443,
      note: '新机器',
    })
    // 弹窗切成安装命令视图：只读 textarea + DNS 提示
    const ta = dom('[data-test="install-command"]')
    expect(ta).toBeTruthy()
    expect(ta.readOnly).toBe(true)
    expect(ta.rows).toBe(3)
    expect(ta.value).toBe(INSTALL_CMD)
    expect(document.body.textContent).toContain('记得在 DNS 给该域名加一条 A 记录指向这台机器')
    // 列表已在提交后刷新
    expect(adminApi.listSubRelays).toHaveBeenCalledTimes(2)

    footerButton('完成').click()
    await flushPromises()
    expect(dom('[data-test="install-command"]')).toBeNull()
  })

  it('地址填纯 IP 时端口默认 8081；用户改过端口就不再被覆盖', async () => {
    const wrapper = await mountPage()

    await wrapper.find('[data-test="add-relay"]').trigger('click')
    await flushPromises()

    await typeInto('[data-test="add-addr"]', '1.2.3.4')
    expect(dom('[data-test="add-port"]').value).toBe('8081')

    await typeInto('[data-test="add-port"]', '8443')
    await typeInto('[data-test="add-addr"]', 'sub.new.com')
    expect(dom('[data-test="add-port"]').value).toBe('8443')

    // 隧道模式也要能选上
    dom('[data-test="mode-tunnel"]').click()
    await flushPromises()
    footerButton('添加').click()
    await flushPromises()
    expect(adminApi.createSubRelay).toHaveBeenCalledWith(
      expect.objectContaining({ mode: 'tunnel', port: 8443 }),
    )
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
