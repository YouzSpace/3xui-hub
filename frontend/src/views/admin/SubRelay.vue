<script setup>
/**
 * 订阅 → 前置入口。
 *
 * 前置机 = 用户能从它拉订阅的另一台机器（自己的 nginx + 证书）。
 * 面板只负责生成安装命令、探测在线状态、列出配置版本，不碰那台机器。
 *
 * 三段（设计见 docs/system-design.md 6.2~6.6）：
 *   1. 开关卡片：启用前置入口 / 面板域名订阅 / 对外展示地址 / 隧道回连 / 共享密钥
 *   2. 前置机列表：地址·备注 / 模式 / 状态 / 配置版本 / 最后探测 / 操作
 *   3. 链接预览：用户最终拿到的订阅地址长什么样
 *
 * 保存策略：这里没有「保存」按钮 —— 开关一拨、输入框一失焦就落库。
 * 保存失败会 toast 并把开关拨回去，页面上看到的永远是「后端已经认了」的状态。
 */
import { ref, computed, watch, onMounted } from 'vue'
import Card from '@/components/ui/Card.vue'
import Button from '@/components/ui/Button.vue'
import Input from '@/components/ui/Input.vue'
import Badge from '@/components/ui/Badge.vue'
import Modal from '@/components/ui/Modal.vue'
import Icon from '@/components/ui/Icon.vue'
import CopyButton from '@/components/ui/CopyButton.vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'
import { useConfirm } from '@/composables/useConfirm'

const toast = useToast()
const { confirm } = useConfirm()

/**
 * 前置机脚本 / nginx 片段的能力版本。
 * 列表里低于它的机器要显式标「已过期」—— 旧脚本没有新规则（比如少了隧道转发），
 * 不提示的话用户会以为「加了就生效」。
 */
const CURRENT_CONFIG_VERSION = 'v2'

// ── 上段：开关与共享设置 ──
const loading = ref(false)
const form = ref({
  sub_relay_enabled: '0',
  sub_panel_enabled: '0',
  sub_public_url: '',
  sub_relay_key: '',
  // 监听地址页面上不开放修改（固定 0.0.0.0:1919），但整包 PUT 时要原样带回去
  sub_relay_listen: '0.0.0.0:1919',
  sub_relay_tunnel_port: '11919',
  sub_relay_tunnel_connect_host: '',
  sub_relay_tunnel_connect_port: '',
  sub_relay_tunnel_origin_host: '',
})
const SETTING_KEYS = Object.keys(form.value)
const panelHost = ref('')
const globalCnixHost = () => String(form.value.sub_relay_tunnel_connect_host ?? '').trim()
const globalCnixPort = () =>
  String(form.value.sub_relay_tunnel_connect_port || form.value.sub_relay_tunnel_port || '').trim()
const globalCnixOrigin = () =>
  String(form.value.sub_relay_tunnel_origin_host ?? '').trim() || panelHost.value
let persistedSettings = { ...form.value }
const tunnelConnectMode = ref('direct')
const tunnelModeSaving = ref(false)
const dnsCfToken = ref('')
const dnsCfTokenConfigured = ref(false)
const dnsCfTokenSaving = ref(false)

async function loadSettings() {
  loading.value = true
  try {
    const data = await adminApi.getSubRelaySettings()
    // 老后端可能少字段：只合并拿到的，缺的留默认值，页面不崩
    if (data && typeof data === 'object') {
      dnsCfTokenConfigured.value = data.dns_cf_token_configured === true
      dnsCfToken.value = ''
      const next = { ...form.value }
      for (const key of SETTING_KEYS) {
        if (data[key] !== undefined) next[key] = data[key]
      }
      panelHost.value =
        typeof data.sub_relay_panel_host === 'string' ? data.sub_relay_panel_host.trim() : ''
      form.value = next
      form.value.sub_relay_tunnel_connect_host = String(
        form.value.sub_relay_tunnel_connect_host ?? '',
      ).trim().toLowerCase()
      form.value.sub_relay_tunnel_connect_port = String(
        form.value.sub_relay_tunnel_connect_port ?? '',
      ).trim()
      form.value.sub_relay_tunnel_origin_host = String(
        form.value.sub_relay_tunnel_origin_host ?? '',
      ).trim().toLowerCase()
      tunnelConnectMode.value =
        form.value.sub_relay_tunnel_connect_host || form.value.sub_relay_tunnel_connect_port
          ? 'cnix'
          : 'direct'
      persistedSettings = { ...form.value }
    }
  } catch (e) {
    toast.error(e?.message || '读取前置入口设置失败，页面仍可继续操作')
  } finally {
    loading.value = false
  }
}

/** 普通设置保存只带 9 个白名单键，绝不夹带只写的 DNS-01 Token。 */
function formPayload() {
  const payload = {}
  for (const key of SETTING_KEYS) payload[key] = form.value[key]
  return payload
}

/** 整包提交当前表单。返回是否成功，调用方据此决定要不要回滚。 */
async function save(message = '已保存') {
  const payload = formPayload()
  try {
    await adminApi.updateSubRelaySettings(payload)
    persistedSettings = { ...payload }
    toast.success(message)
    return true
  } catch (e) {
    toast.error(e?.message || '保存失败')
    return false
  }
}

async function saveDNSCfToken() {
  const raw = String(dnsCfToken.value ?? '')
  if (/[\u0000-\u001f\u007f-\u009f]/.test(raw)) {
    toast.error('DNS-01 Token 不能包含控制字符')
    return false
  }
  const token = raw.trim()
  if (!token) {
    toast.error('请输入要保存的 Cloudflare API Token')
    return false
  }
  if (token.length > 500) {
    toast.error('DNS-01 Token 不能超过 500 个字符')
    return false
  }
  if (/\s/.test(token)) {
    toast.error('DNS-01 Token 不能包含空白字符')
    return false
  }
  dnsCfTokenSaving.value = true
  try {
    const data = await adminApi.updateSubRelaySettings({ dns_cf_token: token })
    dnsCfTokenConfigured.value =
      typeof data?.dns_cf_token_configured === 'boolean'
        ? data.dns_cf_token_configured
        : true
    dnsCfToken.value = ''
    toast.success('Cloudflare DNS-01 Token 已保存')
    return true
  } catch (e) {
    toast.error(e?.message || '保存 DNS-01 Token 失败')
    return false
  } finally {
    dnsCfTokenSaving.value = false
  }
}

/** 开关：先乐观置位再提交，失败拨回去 —— 别让开关停在「看起来开了」的状态 */
async function toggle(key) {
  const prev = form.value[key]
  const next = prev === '1' ? '0' : '1'
  form.value = { ...form.value, [key]: next }
  const ok = await save()
  if (!ok) form.value = { ...form.value, [key]: prev }
}

/** 输入框失焦（原生 change）时提交：先规整取值，再整包保存 */
function normalizeSetting(key, raw) {
  if (typeof raw !== 'string') return raw
  let next = raw.trim()
  // 对外地址存成不带结尾斜杠的形式，拼 /api/sub/xxx 时不会出现双斜杠
  if (key === 'sub_public_url') next = next.replace(/\/+$/, '')
  if (key === 'sub_relay_tunnel_connect_host' || key === 'sub_relay_tunnel_origin_host') {
    next = next.toLowerCase()
  }
  return next
}

async function commit(key) {
  const raw = form.value[key]
  const prev = persistedSettings[key] !== undefined ? persistedSettings[key] : raw
  const next = normalizeSetting(key, raw)
  if (next !== raw) form.value = { ...form.value, [key]: next }
  const ok = await save()
  if (!ok) form.value = { ...form.value, [key]: prev }
  return ok
}

/** CNIX 模式只切本地表单；面板直连才清空回连地址并立即落库。 */
async function setTunnelConnectMode(mode) {
  if (tunnelModeSaving.value || tunnelConnectMode.value === mode) return
  if (mode === 'cnix') {
    tunnelConnectMode.value = 'cnix'
    return
  }
  const prev = {
    host: form.value.sub_relay_tunnel_connect_host,
    port: form.value.sub_relay_tunnel_connect_port,
  }
  tunnelModeSaving.value = true
  tunnelConnectMode.value = 'direct'
  form.value = {
    ...form.value,
    sub_relay_tunnel_connect_host: '',
    sub_relay_tunnel_connect_port: '',
  }
  const ok = await save('已切换为面板直连')
  if (!ok) {
    tunnelConnectMode.value = 'cnix'
    form.value = {
      ...form.value,
      sub_relay_tunnel_connect_host: prev.host,
      sub_relay_tunnel_connect_port: prev.port,
    }
  }
  tunnelModeSaving.value = false
}

const panelTunnelTarget = computed(() => {
  const host =
    String(form.value.sub_relay_tunnel_origin_host ?? '').trim() ||
    panelHost.value ||
    '面板地址未提供'
  const port = form.value.sub_relay_tunnel_port || '—'
  return `${host}:${port}`
})

const cnixChecklistRows = computed(() => [
  { key: 'rule', label: '规则名（建议）', value: 'SUB-PANEL', copyText: 'SUB-PANEL' },
  { key: 'protocol', label: '协议', value: 'TCP', copyText: 'TCP' },
  {
    key: 'host',
    label: '入口节点 / 地址',
    value: form.value.sub_relay_tunnel_connect_host || '待填写',
    copyText: form.value.sub_relay_tunnel_connect_host,
  },
  {
    key: 'port',
    label: '入口端口',
    value: form.value.sub_relay_tunnel_connect_port || '待填写',
    copyText: form.value.sub_relay_tunnel_connect_port,
  },
  {
    key: 'target',
    label: '目标',
    value: panelTunnelTarget.value,
    copyText: panelTunnelTarget.value,
  },
  { key: 'enabled', label: '启用状态', value: '启用', copyText: '启用' },
])

const cnixChecklistText = computed(() =>
  cnixChecklistRows.value.map((row) => `${row.label}：${row.value}`).join('\n'),
)

const regenerating = ref(false)
/** 40 位 [0-9a-zA-Z]：后端只认长度，脚本靠它鉴权，够随机即可 */
function randomKey(len = 40) {
  const alphabet = 'abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789'
  const buf = new Uint8Array(len)
  if (globalThis.crypto?.getRandomValues) globalThis.crypto.getRandomValues(buf)
  else for (let i = 0; i < len; i += 1) buf[i] = Math.floor(Math.random() * 256)
  let out = ''
  for (let i = 0; i < len; i += 1) out += alphabet[buf[i] % alphabet.length]
  return out
}

async function regenerateKey() {
  const ok = await confirm({
    title: '重新生成共享密钥',
    message:
      '生成新密钥后，所有前置机上的旧密钥立即失效：它们会一直返回 403，' +
      '直到用新命令重装那台机器。\n确定继续？',
    confirmText: '重新生成',
    danger: true,
  })
  if (!ok) return
  regenerating.value = true
  const prev = form.value.sub_relay_key
  form.value = { ...form.value, sub_relay_key: randomKey(40) }
  const saved = await save('密钥已更新，记得重装前置机')
  if (!saved) form.value = { ...form.value, sub_relay_key: prev }
  regenerating.value = false
}

// ── 中段：前置机列表 ──
const rows = ref([])
const listLoading = ref(false)
const probeId = ref(null)
const cmdId = ref(null)

async function loadRows() {
  listLoading.value = true
  try {
    const data = await adminApi.listSubRelays()
    rows.value = Array.isArray(data?.items) ? data.items : []
  } catch (e) {
    toast.error(e?.message || '读取前置机列表失败')
    rows.value = []
  } finally {
    listLoading.value = false
  }
}

const statusText = (s) => (s === 'online' ? '在线' : s === 'offline' ? '离线' : '未探测')
const statusClass = (s) =>
  s === 'online' ? 'sr-status--online' : s === 'offline' ? 'sr-status--offline' : 'sr-status--unknown'
const modeText = (m) => (m === 'tunnel' ? 'CNIX 隧道' : '直连')
const certModeText = (m) => (m === 'selfsigned' ? '自签名证书' : '自动 HTTPS')
const isStale = (row) => !!row?.config_version && row.config_version !== CURRENT_CONFIG_VERSION

/** 最后探测时间：能解析就给相对时间，解析不了原样显示（后端格式变了也不至于空白） */
function relativeTime(raw) {
  if (!raw) return '未探测'
  const t = new Date(String(raw).replace(' ', 'T')).getTime()
  if (!Number.isFinite(t)) return String(raw)
  const diff = Date.now() - t
  if (diff < 60_000) return '刚刚'
  const min = Math.floor(diff / 60_000)
  if (min < 60) return `${min} 分钟前`
  const hour = Math.floor(min / 60)
  if (hour < 24) return `${hour} 小时前`
  const day = Math.floor(hour / 24)
  if (day < 30) return `${day} 天前`
  return String(raw)
}

async function copyText(text) {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    /* 落到下面的 execCommand 兜底 */
  }
  try {
    const ta = document.createElement('textarea')
    ta.value = text
    ta.style.position = 'fixed'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    ta.select()
    const ok = document.execCommand('copy')
    document.body.removeChild(ta)
    return !!ok
  } catch {
    return false
  }
}

async function copyCommand(row) {
  cmdId.value = row.id
  try {
    const data = await adminApi.subRelayCommand(row.id)
    const text = data?.install_command || ''
    if (!text) {
      toast.error('没拿到安装命令，请稍后重试')
      return
    }
    const ok = await copyText(text)
    if (ok) toast.success('安装命令已复制')
    else toast.error('复制失败，请手动复制')
  } catch (e) {
    toast.error(e?.message || '获取安装命令失败')
  } finally {
    cmdId.value = null
  }
}

async function probe(row) {
  probeId.value = row.id
  try {
    const data = await adminApi.probeSubRelay(row.id)
    const patch = {
      status: data?.status ?? row.status,
      config_version: data?.config_version ?? row.config_version,
      last_error: data?.error ?? row.last_error ?? '',
      // 探测接口不回时间：刚探测完就是「刚刚」
      last_check_at: data?.last_check_at || new Date().toISOString(),
    }
    rows.value = rows.value.map((r) => (r.id === row.id ? { ...r, ...patch } : r))
    if (patch.status === 'online') {
      toast.success(data?.latency_ms != null ? `在线 · ${data.latency_ms}ms` : '在线')
    } else {
      toast.error(data?.error || '离线')
    }
  } catch (e) {
    toast.error(e?.message || '测试失败')
  } finally {
    probeId.value = null
  }
}

async function remove(row) {
  const ok = await confirm({
    title: '删除前置机',
    message: `删除「${row.addr}」？这台机器上的订阅入口会立即失效，走它拉订阅的用户会连不上。`,
    confirmText: '删除',
    danger: true,
  })
  if (!ok) return
  try {
    await adminApi.deleteSubRelay(row.id)
    toast.success('已删除')
    await loadRows()
  } catch (e) {
    toast.error(e?.message || '删除失败')
  }
}

// ── 新增 / 编辑弹窗 ──
const relayOpen = ref(false)
const relayStep = ref('form') // form | command
const editingId = ref(null)
const submitting = ref(false)
const relayForm = ref({
  addr: '',
  mode: 'tunnel',
  port: '3999',
  cert_mode: 'acme',
  tunnel_connect_host: '',
  tunnel_connect_port: '',
  tunnel_origin_host: '',
  note: '',
})
const addrError = ref('')
const portTouched = ref(false)
const installCommand = ref('')

const IPV4_RE = /^\d{1,3}(\.\d{1,3}){3}$/
const DOMAIN_RE = /^(?=.{1,253}$)([a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)+[a-zA-Z]{2,}$/

function isIp(raw) {
  const s = String(raw || '').trim()
  if (!s) return false
  if (IPV4_RE.test(s)) return s.split('.').every((n) => Number(n) <= 255)
  // IPv6：带冒号且只有十六进制字符 / 冒号 / 点
  return s.includes(':') && /^[0-9a-fA-F:.]+$/.test(s)
}
const isDomain = (raw) => DOMAIN_RE.test(String(raw || '').trim())
/** 纯 IP 走 8081（80/443 常被面板自己或别的服务占着），域名默认 CNIX 常用端口 3999 */
const defaultPortFor = (addr) => (isIp(addr) ? '8081' : '3999')
const canUseSelfSigned = computed(() => isDomain(relayForm.value.addr))

const relayCnixTarget = computed(() => {
  const host =
    String(relayForm.value.tunnel_origin_host ?? '').trim() ||
    panelHost.value ||
    '面板地址未提供'
  const port = form.value.sub_relay_tunnel_port || '—'
  return `${host}:${port}`
})

const rowCnixPort = (row) => {
  const raw = row?.tunnel_connect_port
  if (raw == null || raw === '') return ''
  const port = Number(raw)
  return Number.isInteger(port) && port > 0 && port <= 65535 ? String(port) : ''
}

const rowCnixEntry = (row) => {
  const host = String(row?.tunnel_connect_host ?? '').trim() || globalCnixHost()
  const port = rowCnixPort(row) || globalCnixPort()
  if (!host && !port) return '未配置入口'
  return `${host || '面板地址'}:${port || '—'}`
}

// 地址一改就跟着调默认端口；用户自己改过端口就别覆盖了。IP 不可选自签名证书。
watch(
  () => relayForm.value.addr,
  (v) => {
    if (relayStep.value !== 'form') return
    if (!portTouched.value) relayForm.value.port = defaultPortFor(v)
    if (isIp(v) && relayForm.value.cert_mode === 'selfsigned') {
      relayForm.value.cert_mode = 'acme'
    }
  },
)

function openAdd() {
  editingId.value = null
  relayForm.value = {
    addr: '',
    mode: 'tunnel',
    port: '3999',
    cert_mode: 'acme',
    tunnel_connect_host: globalCnixHost(),
    tunnel_connect_port: globalCnixPort(),
    tunnel_origin_host: globalCnixOrigin(),
    note: '',
  }
  addrError.value = ''
  portTouched.value = false
  installCommand.value = ''
  relayStep.value = 'form'
  relayOpen.value = true
}

function openEdit(row) {
  const addr = String(row?.addr ?? '').trim()
  editingId.value = row?.id ?? null
  relayForm.value = {
    addr,
    mode: row?.mode === 'tunnel' ? 'tunnel' : 'direct',
    port: row?.port == null || row.port === '' ? defaultPortFor(addr) : String(row.port),
    cert_mode: row?.cert_mode === 'selfsigned' && isDomain(addr) ? 'selfsigned' : 'acme',
    tunnel_connect_host: String(row?.tunnel_connect_host ?? '').trim() || globalCnixHost(),
    tunnel_connect_port: rowCnixPort(row) || globalCnixPort(),
    tunnel_origin_host: String(row?.tunnel_origin_host ?? '').trim() || globalCnixOrigin(),
    note: String(row?.note ?? ''),
  }
  addrError.value = ''
  portTouched.value = true
  installCommand.value = ''
  relayStep.value = 'form'
  relayOpen.value = true
}

async function submitRelay() {
  addrError.value = ''
  const addr = String(relayForm.value.addr || '').trim()
  if (!addr) {
    addrError.value = '地址必填：填 IP 或域名'
    return
  }
  if (!isIp(addr) && !isDomain(addr)) {
    addrError.value = '地址要填 IP 或域名，不带 http:// 和路径'
    return
  }
  if (String(relayForm.value.note || '').length > 128) {
    toast.error('备注最多 128 个字')
    return
  }
  const port = Number(relayForm.value.port)
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    toast.error('端口要在 1~65535 之间')
    return
  }
  const certMode =
    canUseSelfSigned.value && relayForm.value.cert_mode === 'selfsigned' ? 'selfsigned' : 'acme'
  if (relayForm.value.cert_mode !== certMode) relayForm.value.cert_mode = certMode
  const isTunnel = relayForm.value.mode === 'tunnel'
  const payload = {
    addr,
    mode: relayForm.value.mode === 'tunnel' ? 'tunnel' : 'direct',
    port,
    cert_mode: certMode,
    tunnel_connect_host: isTunnel
      ? String(relayForm.value.tunnel_connect_host ?? '').trim().toLowerCase()
      : '',
    tunnel_connect_port: isTunnel
      ? String(relayForm.value.tunnel_connect_port ?? '').trim()
      : '',
    tunnel_origin_host: isTunnel
      ? String(relayForm.value.tunnel_origin_host ?? '').trim().toLowerCase()
      : '',
    note: String(relayForm.value.note || '').trim(),
  }
  const isEdit = editingId.value != null
  let targetId = editingId.value
  submitting.value = true
  try {
    if (isEdit) {
      await adminApi.updateSubRelay(targetId, payload)
    } else {
      const created = await adminApi.createSubRelay(payload)
      targetId = created?.id
    }
    let cmd = ''
    if (targetId != null) {
      try {
        const data = await adminApi.subRelayCommand(targetId)
        cmd = data?.install_command || ''
      } catch {
        // 命令没拿到不挡流程：列表里每行还能再点「复制命令」
      }
    }
    installCommand.value = cmd
    relayStep.value = 'command'
    await loadRows()
    if (isEdit) toast.success('配置已更新，需要重新复制安装命令并执行')
  } catch (e) {
    toast.error(e?.message || (isEdit ? '修改失败' : '添加失败'))
  } finally {
    submitting.value = false
  }
}

// ── 下段：链接预览 ──
const previewUrl = computed(() => {
  const base = (form.value.sub_public_url || '').trim().replace(/\/+$/, '')
  return `${base || '(沿用面板域名)'}/api/sub/<用户token>`
})

onMounted(() => {
  loadSettings()
  loadRows()
})
</script>

<template>
  <div class="sr-page">
    <!-- 上段 · 开关卡片 -->
    <Card data-test="relay-switches">
      <div class="sr-stack">
        <div class="sr-switch-row">
          <label class="ch-switch">
            <input
              type="checkbox"
              class="ch-switch-input"
              aria-label="启用前置入口"
              data-test="sw-enable"
              :checked="form.sub_relay_enabled === '1'"
              :disabled="loading"
              @change="toggle('sub_relay_enabled')"
            />
            <span class="ch-switch-slider"></span>
          </label>
          <div class="sr-switch-text">
            <span class="sr-switch-label">启用前置入口</span>
            <span class="sr-switch-desc">打开后监听 1919 并启用前置机列表</span>
          </div>
        </div>

        <div class="sr-switch-row">
          <label class="ch-switch">
            <input
              type="checkbox"
              class="ch-switch-input"
              aria-label="面板域名订阅"
              data-test="sw-panel"
              :checked="form.sub_panel_enabled === '1'"
              :disabled="loading"
              @change="toggle('sub_panel_enabled')"
            />
            <span class="ch-switch-slider"></span>
          </label>
          <div class="sr-switch-text">
            <span class="sr-switch-label">面板域名订阅</span>
            <span
              class="sr-switch-desc"
              :class="{ 'sr-switch-desc--danger': form.sub_panel_enabled !== '1' }"
            >
              关闭后老用户的旧链接立即失效
            </span>
          </div>
        </div>

        <div class="sr-fields">
          <div class="sr-field sr-field--full">
            <label class="sr-field-label" for="sr-public-url">对外展示地址</label>
            <Input
              id="sr-public-url"
              v-model="form.sub_public_url"
              data-test="in-public-url"
              :disabled="loading"
              placeholder="https://sub.example.com"
              @change="commit('sub_public_url')"
            />
            <p class="sr-hint">留空 = 沿用面板域名；填了就按它下发订阅地址（不带结尾斜杠）。</p>
          </div>

          <div class="sr-field">
            <label class="sr-field-label" for="sr-tunnel-port">面板本机监听端口</label>
            <Input
              id="sr-tunnel-port"
              v-model="form.sub_relay_tunnel_port"
              type="number"
              data-test="in-tunnel-port"
              :disabled="loading"
              placeholder="11919"
              @change="commit('sub_relay_tunnel_port')"
            />
            <p class="sr-hint">面板本机 gost 的监听端口，不是 CNIX 对外入口端口。</p>
          </div>

          <div class="sr-field sr-field--full">
            <span class="sr-field-label">隧道回连方式</span>
            <div class="sr-radios">
              <label
                class="sr-radio"
                :class="{ 'is-active': tunnelConnectMode === 'direct' }"
              >
                <input
                  type="radio"
                  name="sr-tunnel-connect-mode"
                  :checked="tunnelConnectMode === 'direct'"
                  :disabled="loading || tunnelModeSaving"
                  data-test="tunnel-mode-direct"
                  @change="setTunnelConnectMode('direct')"
                />
                <span class="sr-radio-main">面板直连</span>
                <span class="sr-radio-desc">
                  清空 CNIX 入口，前置机直接回连面板域名的本机监听端口
                </span>
              </label>
              <label class="sr-radio" :class="{ 'is-active': tunnelConnectMode === 'cnix' }">
                <input
                  type="radio"
                  name="sr-tunnel-connect-mode"
                  :checked="tunnelConnectMode === 'cnix'"
                  :disabled="loading || tunnelModeSaving"
                  data-test="tunnel-mode-cnix"
                  @change="setTunnelConnectMode('cnix')"
                />
                <span class="sr-radio-main">CNIX 转发（推荐）</span>
                <span class="sr-radio-desc">
                  前置机连接 CNIX 入口并自动上报心跳，CNIX TCP 转发到面板本机端口
                </span>
              </label>
            </div>
            <p class="sr-hint">保存后，已安装的隧道前置机都需要重新复制安装命令并执行。</p>
          </div>

          <template v-if="tunnelConnectMode === 'cnix'">
            <div class="sr-field">
              <label class="sr-field-label" for="sr-connect-host">默认 CNIX 入口地址</label>
              <Input
                id="sr-connect-host"
                v-model="form.sub_relay_tunnel_connect_host"
                mono
                data-test="in-connect-host"
                :disabled="loading"
                placeholder="cnix.example.com 或 1.2.3.4"
                @change="commit('sub_relay_tunnel_connect_host')"
              />
              <p class="sr-hint">
                CNIX 规则的入口节点/地址，不带协议、端口和路径；新增前置机默认带入，可在弹窗逐台修改。多条 CNIX 规则都转发到面板同一个落地 gost 即可。
              </p>
            </div>

            <div class="sr-field">
              <label class="sr-field-label" for="sr-connect-port">默认 CNIX 入口端口</label>
              <Input
                id="sr-connect-port"
                v-model="form.sub_relay_tunnel_connect_port"
                type="number"
                data-test="in-connect-port"
                :disabled="loading"
                placeholder="18443"
                @change="commit('sub_relay_tunnel_connect_port')"
              />
              <p class="sr-hint">
                留空 = 沿用面板本机监听端口；每台前置机可填写自己的 CNIX 入口端口（不同规则转发到同一个面板落地端口）。
              </p>
            </div>

            <div class="sr-field sr-field--full">
              <label class="sr-field-label" for="sr-origin-host">默认 CNIX 回源目标地址</label>
              <Input
                id="sr-origin-host"
                v-model="form.sub_relay_tunnel_origin_host"
                mono
                data-test="in-origin-host"
                :disabled="loading"
                placeholder="面板源站公网 IP/域名（不带协议端口）"
                @change="commit('sub_relay_tunnel_origin_host')"
              />
              <p class="sr-hint">
                仅用于生成 CNIX 清单里的目标地址；留空时回退到面板识别出的只读地址。所有 CNIX 规则都指向这一个落地 gost。
              </p>
            </div>

            <div class="sr-field sr-field--full">
              <div class="sr-cnix-guide" data-test="cnix-checklist">
                <div class="sr-cnix-head">
                  <div class="sr-cnix-intro">
                    <h3 class="sr-cnix-title">CNIX 控制台填写清单</h3>
                    <p class="sr-hint">
                      CNIX 官方公开 API
                      当前不能自动创建规则；首次请在 CNIX 控制台创建/核对以下配置：可以建一条或多条 CNIX 规则，每条都转发到面板同一个落地端口（面板只跑一个落地 gost）；不同前置机可在添加/编辑弹窗填写各自的入口地址与端口。规则就绪后，选择
                      CNIX 隧道的安装脚本会自动部署 gost、续期证书并每 30 秒上报健康心跳，无需再手工点「测试」。
                    </p>
                  </div>
                  <CopyButton
                    :text="cnixChecklistText"
                    label="复制清单"
                    data-test="copy-cnix-all"
                  />
                </div>

                <div class="sr-cnix-list">
                  <div v-for="row in cnixChecklistRows" :key="row.key" class="sr-cnix-row">
                    <span class="sr-cnix-label">{{ row.label }}</span>
                    <code class="sr-cnix-value" :data-test="`cnix-${row.key}`">{{ row.value }}</code>
                    <CopyButton
                      :text="row.copyText"
                      label="复制"
                      :data-test="`copy-cnix-${row.key}`"
                    />
                  </div>
                </div>
                <p class="sr-hint sr-cnix-foot">
                  目标地址优先使用你填写的回源目标地址，留空时使用面板识别出的只读地址；CNIX
                  请透传到该目标，不要直接映射到 1919。
                </p>
              </div>
            </div>
          </template>

          <div class="sr-field sr-field--full">
            <div class="sr-token-head">
              <label class="sr-field-label" for="sr-dns-cf-token">Cloudflare DNS-01 Token</label>
              <Badge
                :variant="dnsCfTokenConfigured ? 'success' : 'info'"
                dot
                data-test="dns-token-status"
              >
                {{ dnsCfTokenConfigured ? '已配置' : '未配置' }}
              </Badge>
            </div>
            <div class="sr-key">
              <Input
                id="sr-dns-cf-token"
                v-model="dnsCfToken"
                type="password"
                mono
                autocomplete="off"
                spellcheck="false"
                data-test="in-dns-cf-token"
                :disabled="loading || dnsCfTokenSaving"
                :placeholder="
                  dnsCfTokenConfigured
                    ? '留空保持当前 Token，填写新值可覆盖'
                    : '粘贴 Cloudflare API Token（只写不回显）'
                "
              />
              <Button
                variant="secondary"
                size="sm"
                :loading="dnsCfTokenSaving"
                :disabled="loading || dnsCfTokenSaving || !dnsCfToken.trim()"
                data-test="save-dns-token"
                @click="saveDNSCfToken"
              >
                保存 Token
              </Button>
            </div>
            <p class="sr-hint" data-test="dns-token-hint">
              <template v-if="dnsCfTokenConfigured">
                已配置：留空复用已保存 Token，填写新值并保存会覆盖；输入内容不会回显。
              </template>
              <template v-else>
                未配置：CNIX 隧道 + 自动 HTTPS 的域名会用它走 DNS-01；Token
                只写不回显，已有配置时留空复用。
              </template>
            </p>
          </div>

          <div class="sr-field sr-field--full">
            <label class="sr-field-label" for="sr-relay-key">共享密钥</label>
            <div class="sr-key">
              <Input
                id="sr-relay-key"
                :model-value="form.sub_relay_key"
                mono
                readonly
                data-test="in-relay-key"
                placeholder="尚未生成"
              />
              <CopyButton :text="form.sub_relay_key" label="复制" />
              <Button
                variant="secondary"
                size="sm"
                :loading="regenerating"
                :disabled="loading"
                data-test="regen-key"
                @click="regenerateKey"
              >
                <Icon name="refresh" :size="16" /> 重新生成
              </Button>
            </div>
            <p class="sr-hint">前置机靠它证明「我是面板发的」，重新生成后所有前置机都要重装。</p>
          </div>
        </div>
      </div>
    </Card>

    <!-- 中段 · 前置机列表 -->
    <Card :padding="false" data-test="relay-list">
      <div class="sr-list-head">
        <h2 class="sr-card-title">前置机</h2>
        <Button variant="primary" size="sm" data-test="add-relay" @click="openAdd">
          <Icon name="plus" :size="16" /> 添加前置机
        </Button>
      </div>

      <div v-if="!rows.length" class="ch-empty" data-test="relay-empty">
        {{ listLoading ? '加载中…' : '还没有前置机。添加后，用户可以从这台机器拉订阅。' }}
      </div>
      <div v-else class="sr-table-wrap">
        <table class="sr-table">
          <thead>
            <tr>
              <th>地址 / 备注</th>
              <th>模式</th>
              <th>状态</th>
              <th>配置版本</th>
              <th>最后探测</th>
              <th class="sr-ops-head">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="row in rows" :key="row.id">
              <td>
                <div class="sr-addr">{{ row.addr }}:{{ row.port }}</div>
                <div v-if="row.note" class="sr-sub">{{ row.note }}</div>
                <div v-if="row.mode === 'tunnel'" class="sr-sub" data-test="row-cnix">
                  CNIX {{ rowCnixEntry(row) }}
                </div>
              </td>
              <td>
                <div>{{ modeText(row.mode) }}</div>
                <div class="sr-sub" data-test="row-cert-mode">{{ certModeText(row.cert_mode) }}</div>
              </td>
              <td>
                <span class="sr-status" :class="statusClass(row.status)" :title="row.last_error || ''">
                  <span v-if="row.status === 'online'" class="sr-dot" aria-hidden="true">●</span>
                  <span v-else-if="row.status === 'offline'" class="sr-dot" aria-hidden="true">○</span>
                  {{ statusText(row.status) }}
                </span>
              </td>
              <td>
                <span v-if="row.config_version" class="sr-ver">
                  {{ row.config_version }}
                  <Badge v-if="isStale(row)" variant="danger">已过期</Badge>
                </span>
                <span v-else class="sr-sub">—</span>
              </td>
              <td class="sr-sub">{{ relativeTime(row.last_check_at) }}</td>
              <td>
                <div class="sr-ops">
                  <Button
                    variant="ghost"
                    size="sm"
                    :loading="cmdId === row.id"
                    data-test="row-command"
                    @click="copyCommand(row)"
                  >
                    <Icon name="copy" :size="16" /> 复制命令
                  </Button>
                  <Button
                    variant="ghost"
                    size="sm"
                    data-test="row-edit"
                    @click="openEdit(row)"
                  >
                    <Icon name="edit" :size="16" /> 编辑
                  </Button>
                  <Button
                    variant="ghost"
                    size="sm"
                    :loading="probeId === row.id"
                    data-test="row-probe"
                    @click="probe(row)"
                  >
                    <Icon name="play" :size="16" /> 测试
                  </Button>
                  <Button
                    variant="ghost"
                    size="sm"
                    class="sr-del"
                    data-test="row-delete"
                    @click="remove(row)"
                  >
                    <Icon name="trash" :size="16" /> 删除
                  </Button>
                </div>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </Card>

    <!-- 下段 · 链接预览 -->
    <Card data-test="relay-preview">
      <h2 class="sr-card-title">用户拿到的订阅地址</h2>
      <div class="sr-preview">
        <Icon name="link" :size="16" class="sr-preview-icon" />
        <code class="sr-preview-url" data-test="preview-url">{{ previewUrl }}</code>
      </div>
      <p class="sr-hint">对外展示地址留空则沿用面板域名；改完这个地址，新下发的订阅链接立刻跟着变。</p>
    </Card>

    <!-- 新增 / 编辑前置机：填信息 → 拿安装命令 -->
    <Modal
      v-model="relayOpen"
      :title="
        relayStep === 'form' ? (editingId != null ? '编辑前置机' : '添加前置机') : '安装命令'
      "
      width="min(560px, 92vw)"
      :persistent="submitting"
    >
      <div v-if="relayStep === 'form'" class="sr-stack">
        <div class="sr-field">
          <label class="sr-field-label" for="sr-add-addr">地址</label>
          <Input
            id="sr-add-addr"
            v-model="relayForm.addr"
            mono
            data-test="add-addr"
            placeholder="sub.example.com 或 1.2.3.4"
            :invalid="!!addrError"
          />
          <p v-if="addrError" class="sr-hint sr-hint--danger">{{ addrError }}</p>
          <p v-else class="sr-hint">IP 或域名，不带 http:// 和路径；域名要能解析到这台机器。</p>
        </div>

        <div class="sr-field">
          <span class="sr-field-label">模式</span>
          <div class="sr-radios">
            <label class="sr-radio" :class="{ 'is-active': relayForm.mode === 'direct' }">
              <input
                v-model="relayForm.mode"
                type="radio"
                value="direct"
                data-test="mode-direct"
              />
              <span class="sr-radio-main">直连</span>
              <span class="sr-radio-desc">保留旧方式：直接回源面板 1919，不启用 CNIX 心跳</span>
            </label>
            <label class="sr-radio" :class="{ 'is-active': relayForm.mode === 'tunnel' }">
              <input
                v-model="relayForm.mode"
                type="radio"
                value="tunnel"
                data-test="mode-tunnel"
              />
              <span class="sr-radio-main">CNIX 隧道（默认推荐）</span>
              <span class="sr-radio-desc">自动安装 gost、续期证书并每 30 秒上报心跳</span>
            </label>
          </div>
        </div>

        <div
          v-if="relayForm.mode === 'tunnel'"
          class="sr-relay-cnix"
          data-test="relay-cnix-fields"
        >
          <p class="sr-relay-cnix-title">CNIX 转发参数（可多条规则指向同一落地）</p>
          <div class="sr-field">
            <label class="sr-field-label" for="sr-add-cnix-host">CNIX 入口地址</label>
            <Input
              id="sr-add-cnix-host"
              v-model="relayForm.tunnel_connect_host"
              mono
              data-test="add-cnix-host"
              placeholder="如 163.223.125.8，留空沿用全局"
            />
            <p class="sr-hint">CNIX 规则的入口节点 / 地址，不带协议、路径或端口。</p>
          </div>
          <div class="sr-field">
            <label class="sr-field-label" for="sr-add-cnix-port">CNIX 入口端口</label>
            <Input
              id="sr-add-cnix-port"
              v-model="relayForm.tunnel_connect_port"
              type="number"
              data-test="add-cnix-port"
              placeholder="如 26162，留空沿用全局"
            />
            <p class="sr-hint">每台前置机可填自己的 CNIX 入口端口；不同 CNIX 规则都转发到面板同一个落地 gost 即可。</p>
          </div>
          <div class="sr-field">
            <label class="sr-field-label" for="sr-add-cnix-origin">CNIX 回源目标地址</label>
            <Input
              id="sr-add-cnix-origin"
              v-model="relayForm.tunnel_origin_host"
              mono
              data-test="add-cnix-origin"
              placeholder="面板源站公网 IP/域名（不带协议端口）"
            />
            <p class="sr-hint">
              用于生成这台前置机的 CNIX 清单目标：{{ relayCnixTarget }}（面板 gost 隧道端口，不是本机端口）。
            </p>
          </div>
          <p class="sr-hint" data-test="relay-cnix-summary">
            当前入口 {{ relayForm.tunnel_connect_host || '待填写' }}:{{
              relayForm.tunnel_connect_port || '待填写'
            }}
            → 回源目的地 {{ relayCnixTarget }}（关键：必须指向面板的落地 gost 端口）
          </p>
        </div>

        <div class="sr-field">
          <label class="sr-field-label" for="sr-add-port">对外服务端口</label>
          <Input
            id="sr-add-port"
            v-model="relayForm.port"
            type="number"
            data-test="add-port"
            @update:model-value="portTouched = true"
          />
          <p class="sr-hint">
            前置机 nginx 对外监听端口：纯 IP 默认 8081，域名默认 3999，可直接修改；不是 CNIX 入口端口。
          </p>
        </div>

        <div class="sr-field">
          <span class="sr-field-label">证书模式</span>
          <div class="sr-radios">
            <label class="sr-radio" :class="{ 'is-active': relayForm.cert_mode === 'acme' }">
              <input
                v-model="relayForm.cert_mode"
                type="radio"
                value="acme"
                data-test="cert-acme"
              />
              <span class="sr-radio-main">自动 HTTPS（Let's Encrypt）</span>
              <span class="sr-radio-desc">
                {{
                  relayForm.mode === 'tunnel'
                    ? 'CNIX 域名走 DNS-01，自动签发并续期'
                    : '直连沿用 HTTP-01，自动签发并续期'
                }}
              </span>
            </label>
            <label
              class="sr-radio"
              :class="{
                'is-active': relayForm.cert_mode === 'selfsigned',
                'is-disabled': !canUseSelfSigned,
              }"
              :title="!canUseSelfSigned ? '自签名证书仅支持域名' : ''"
            >
              <input
                v-model="relayForm.cert_mode"
                type="radio"
                value="selfsigned"
                :disabled="!canUseSelfSigned"
                data-test="cert-selfsigned"
              />
              <span class="sr-radio-main">自签名证书（兼容旧配置）</span>
              <span class="sr-radio-desc">仅域名可选；到期前自动续期</span>
            </label>
          </div>
          <p v-if="isIp(relayForm.addr)" class="sr-hint sr-hint--warning" data-test="cert-ip-hint">
            当前地址是 IP，无域名证书，前置入口保持原明文 HTTP 模式。
          </p>
          <p v-else class="sr-hint">自签名证书仅域名可选；IP 地址保持原明文 HTTP 模式。</p>
        </div>

        <div
          v-if="relayForm.cert_mode === 'selfsigned' && canUseSelfSigned"
          class="sr-cert-note"
          data-test="selfsigned-info"
        >
          <strong class="sr-cert-note-title">自签名证书说明</strong>
          <ul class="sr-cert-note-list">
            <li>证书含域名 SAN，客户端可用当前域名完成校验。</li>
            <li>面板通过 systemd timer 每日检查，到期前自动续签并 reload nginx。</li>
            <li>
              浏览器和操作系统默认不信任自签名证书；面板探针仅对该行跳过证书校验。
            </li>
          </ul>
        </div>

        <div class="sr-field">
          <label class="sr-field-label" for="sr-add-note">备注</label>
          <Input
            id="sr-add-note"
            v-model="relayForm.note"
            maxlength="128"
            data-test="add-note"
            placeholder="可选，比如「香港前置」「某客户专用」"
          />
        </div>
      </div>

      <div v-else class="sr-stack">
        <p class="sr-hint">
          <template v-if="editingId != null">
            配置已更新。请登录 <code class="sr-inline-code">{{ relayForm.addr }}</code>，
            重新复制下面安装命令并执行：
          </template>
          <template v-else>
            登录 <code class="sr-inline-code">{{ relayForm.addr }}</code>，把下面这条命令粘到 root
            shell 里执行：自动装 nginx、证书与 CNIX gost，跑完立即做健康检查并上报在线状态。
          </template>
        </p>
        <textarea
          class="sr-cmd"
          rows="3"
          readonly
          data-test="install-command"
          :value="installCommand"
        ></textarea>
        <p v-if="!installCommand" class="sr-hint sr-hint--danger">
          没拿到安装命令。关掉弹窗后，在列表里点这台机器的「复制命令」再试一次。
        </p>
        <p class="sr-hint">记得在 DNS 给该域名加一条 A 记录指向这台机器。</p>
      </div>

      <template #footer>
        <div class="sr-modal-actions">
          <template v-if="relayStep === 'form'">
            <Button variant="secondary" size="sm" @click="relayOpen = false">取消</Button>
            <Button
              variant="primary"
              size="sm"
              :loading="submitting"
              data-test="add-submit"
              @click="submitRelay"
            >
              {{ editingId != null ? '保存' : '添加' }}
            </Button>
          </template>
          <Button v-else variant="primary" size="sm" data-test="add-done" @click="relayOpen = false">
            完成
          </Button>
        </div>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
.sr-page {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
}

.sr-stack {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
}

/* ===== 上段：开关卡片 ===== */
.sr-switch-row {
  display: flex;
  align-items: center;
  gap: var(--space-3);
}

.sr-switch-text {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  min-width: 0;
}

.sr-switch-label {
  font-size: var(--text-sm);
  font-weight: var(--font-medium);
  color: var(--text-primary);
}

.sr-switch-desc {
  font-size: var(--text-xs);
  color: var(--text-muted);
}

.sr-switch-desc--danger {
  color: var(--danger);
}

.sr-fields {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: var(--space-4);
  padding-top: var(--space-2);
  border-top: 1px solid var(--border-subtle);
}

.sr-field {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  min-width: 0;
}

.sr-field--full {
  grid-column: 1 / -1;
}

.sr-field-label {
  font-size: var(--text-xs);
  color: var(--text-secondary);
}

.sr-token-head {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.sr-hint {
  margin: 0;
  font-size: var(--text-xs);
  line-height: var(--text-xs-line);
  color: var(--text-muted);
}

.sr-hint--danger {
  color: var(--danger);
}

.sr-hint--warning {
  color: var(--warning);
}

.sr-key {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  min-width: 0;
}

.sr-key > :first-child {
  flex: 1;
  min-width: 0;
}

.sr-cnix-guide {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  padding: var(--space-4);
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-lg);
  background: var(--bg-elevated);
}

.sr-cnix-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--space-3);
}

.sr-cnix-intro {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  min-width: 0;
}

.sr-cnix-title {
  margin: 0;
  font-size: var(--text-sm);
  font-weight: var(--font-semibold);
  color: var(--text-primary);
}

.sr-cnix-list {
  overflow: hidden;
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-md);
  background: var(--bg-base);
}

.sr-cnix-row {
  display: grid;
  grid-template-columns: minmax(110px, 0.8fr) minmax(0, 1.5fr) auto;
  align-items: center;
  gap: var(--space-2);
  padding: var(--space-2) var(--space-3);
}

.sr-cnix-row + .sr-cnix-row {
  border-top: 1px solid var(--border-subtle);
}

.sr-cnix-label {
  font-size: var(--text-xs);
  color: var(--text-muted);
}

.sr-cnix-value {
  min-width: 0;
  font-family: var(--font-mono);
  font-size: var(--text-xs);
  color: var(--text-primary);
  overflow-wrap: anywhere;
}

.sr-cnix-foot {
  padding-top: var(--space-1);
}

.sr-relay-cnix {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  padding: var(--space-3);
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-md);
  background: var(--bg-elevated);
}

.sr-relay-cnix-title {
  margin: 0;
  font-size: var(--text-xs);
  font-weight: var(--font-semibold);
  color: var(--text-secondary);
}

/* ===== 中段：前置机列表 ===== */
.sr-card-title {
  margin: 0;
  font-size: var(--text-base);
  font-weight: var(--font-semibold);
  color: var(--text-primary);
}

.sr-list-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-3);
  padding: var(--space-4) var(--space-6);
  border-bottom: 1px solid var(--border-subtle);
}

.sr-table-wrap {
  overflow-x: auto;
}

.sr-table {
  width: 100%;
  border-collapse: collapse;
  font-size: var(--text-sm);
}

.sr-table th {
  padding: var(--space-2) var(--space-4);
  text-align: left;
  font-weight: var(--font-medium);
  color: var(--text-muted);
  background: var(--bg-elevated);
  border-bottom: 1px solid var(--border-subtle);
  white-space: nowrap;
}

.sr-table td {
  height: var(--space-12);
  padding: var(--space-2) var(--space-4);
  border-bottom: 1px solid var(--border-subtle);
  color: var(--text-primary);
  vertical-align: middle;
}

.sr-table tbody tr:last-child td {
  border-bottom: none;
}

.sr-table tbody tr:hover {
  background: var(--bg-elevated);
}

.sr-addr {
  font-family: var(--font-mono);
  font-size: var(--text-sm);
  color: var(--text-primary);
}

.sr-sub {
  font-size: var(--text-xs);
  color: var(--text-muted);
}

.sr-status {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
  white-space: nowrap;
}

.sr-status--online {
  color: var(--success);
}

.sr-status--offline {
  color: var(--text-secondary);
}

.sr-status--unknown {
  color: var(--text-muted);
}

.sr-dot {
  font-size: var(--text-xs);
  line-height: 1;
}

.sr-ver {
  display: inline-flex;
  align-items: center;
  gap: var(--space-2);
  font-family: var(--font-mono);
  font-size: var(--text-xs);
}

.sr-ops-head {
  text-align: right;
}

.sr-ops {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: var(--space-1);
  white-space: nowrap;
}

.sr-del {
  color: var(--danger);
}

.sr-del:hover:not(:disabled) {
  color: var(--danger);
  background: var(--danger-muted);
}

/* ===== 下段：链接预览 ===== */
.sr-preview {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: var(--space-3) 0;
  padding: var(--space-3) var(--space-4);
  background: var(--bg-elevated);
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-md);
}

.sr-preview-icon {
  flex: none;
  color: var(--text-muted);
}

.sr-preview-url {
  font-family: var(--font-mono);
  font-size: var(--text-sm);
  color: var(--text-primary);
  word-break: break-all;
}

/* ===== 添加弹窗 ===== */
.sr-radios {
  display: flex;
  gap: var(--space-2);
}

.sr-radio {
  position: relative;
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  flex: 1;
  min-width: 0;
  padding: var(--space-3);
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-lg);
  cursor: pointer;
  transition: border-color var(--duration-fast) var(--ease-out);
}

.sr-radio:hover {
  border-color: var(--border-strong);
}

.sr-radio.is-disabled {
  cursor: not-allowed;
  opacity: 0.55;
}

.sr-radio.is-disabled:hover {
  border-color: var(--border-subtle);
}

/* 原生 radio 藏掉后焦点环也跟着没了：键盘走到这里得看得出来 */
.sr-radio:focus-within {
  border-color: var(--accent);
  box-shadow: var(--glow-accent);
}

.sr-radio.is-active {
  border-color: var(--accent);
  background: var(--bg-elevated);
}

.sr-radio input {
  position: absolute;
  opacity: 0;
  pointer-events: none;
}

.sr-radio-main {
  font-size: var(--text-sm);
  font-weight: var(--font-medium);
  color: var(--text-primary);
}

.sr-radio-desc {
  font-size: var(--text-xs);
  color: var(--text-muted);
}

.sr-cert-note {
  padding: var(--space-3);
  border: 1px solid var(--warning);
  border-radius: var(--radius-md);
  background: var(--warning-muted);
  color: var(--text-primary);
}

.sr-cert-note-title {
  display: block;
  font-size: var(--text-sm);
  font-weight: var(--font-semibold);
}

.sr-cert-note-list {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  margin: var(--space-2) 0 0;
  padding-left: 1.25rem;
  font-size: var(--text-xs);
  line-height: var(--text-xs-line);
}

.sr-cmd {
  width: 100%;
  padding: var(--space-3);
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-md);
  background: var(--bg-elevated);
  color: var(--text-primary);
  font-family: var(--font-mono);
  font-size: var(--text-xs);
  line-height: var(--text-xs-line);
  resize: vertical;
}

.sr-inline-code {
  padding: 0 var(--space-1);
  border-radius: var(--radius-sm);
  background: var(--bg-elevated);
  font-family: var(--font-mono);
  font-size: var(--text-xs);
}

.sr-modal-actions {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: var(--space-2);
  width: 100%;
}

/* ===== ≤768px：开关卡片单列，按钮整行 ===== */
@media (max-width: 768px) {
  .sr-switch-row {
    align-items: flex-start;
  }

  .sr-fields {
    grid-template-columns: minmax(0, 1fr);
  }

  .sr-key {
    flex-wrap: wrap;
  }

  .sr-key > :first-child {
    flex-basis: 100%;
  }

  .sr-key button {
    flex: 1 1 100%;
  }

  .sr-cnix-head {
    flex-direction: column;
    align-items: stretch;
  }

  .sr-cnix-row {
    grid-template-columns: minmax(0, 1fr) auto;
  }

  .sr-cnix-label {
    grid-column: 1 / -1;
  }

  .sr-list-head {
    flex-direction: column;
    align-items: stretch;
    padding: var(--space-3) var(--space-4);
  }

  .sr-radios {
    flex-direction: column;
  }

  .sr-modal-actions {
    flex-direction: column-reverse;
    align-items: stretch;
  }

  .sr-modal-actions button {
    width: 100%;
  }
}
</style>
