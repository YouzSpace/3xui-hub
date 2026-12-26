<script setup>
/**
 * 订阅 → 前置入口。
 *
 * 前置机 = 用户能从它拉订阅的另一台机器（自己的 nginx + 证书）。
 * 面板只负责生成安装命令、探测在线状态、列出配置版本，不碰那台机器。
 *
 * 三段（设计见 docs/system-design.md 6.2~6.6）：
 *   1. 开关卡片：启用前置入口 / 面板域名订阅 / 对外展示地址 / 隧道端口 / 共享密钥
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
const CURRENT_CONFIG_VERSION = 'v1'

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
})

async function loadSettings() {
  loading.value = true
  try {
    const data = await adminApi.getSubRelaySettings()
    // 老后端可能少字段：只合并拿到的，缺的留默认值，页面不崩
    if (data && typeof data === 'object') form.value = { ...form.value, ...data }
  } catch (e) {
    toast.error(e?.message || '读取前置入口设置失败，页面仍可继续操作')
  } finally {
    loading.value = false
  }
}

/** 整包提交当前表单。返回是否成功，调用方据此决定要不要回滚。 */
async function save(message = '已保存') {
  try {
    await adminApi.updateSubRelaySettings({ ...form.value })
    toast.success(message)
    return true
  } catch (e) {
    toast.error(e?.message || '保存失败')
    return false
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
function commit(key) {
  const raw = form.value[key]
  let next = raw
  if (typeof raw === 'string') {
    next = raw.trim()
    // 对外地址存成不带结尾斜杠的形式，拼 /api/sub/xxx 时不会出现双斜杠
    if (key === 'sub_public_url') next = next.replace(/\/+$/, '')
  }
  if (next !== raw) form.value = { ...form.value, [key]: next }
  return save()
}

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
const modeText = (m) => (m === 'tunnel' ? '隧道' : '直连')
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

// ── 添加弹窗 ──
const addOpen = ref(false)
const addStep = ref('form') // form | command
const submitting = ref(false)
const addForm = ref({ addr: '', mode: 'direct', port: '443', note: '' })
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
/** 纯 IP 走 8081（80/443 常被面板自己或别的服务占着），域名走 443（要签证书） */
const defaultPortFor = (addr) => (isIp(addr) ? '8081' : '443')

// 地址一改就跟着调默认端口；用户自己改过端口就别覆盖了
watch(
  () => addForm.value.addr,
  (v) => {
    if (addStep.value !== 'form' || portTouched.value) return
    addForm.value.port = defaultPortFor(v)
  },
)

function openAdd() {
  addForm.value = { addr: '', mode: 'direct', port: '443', note: '' }
  addrError.value = ''
  portTouched.value = false
  installCommand.value = ''
  addStep.value = 'form'
  addOpen.value = true
}

async function submitAdd() {
  addrError.value = ''
  const addr = addForm.value.addr.trim()
  if (!addr) {
    addrError.value = '地址必填：填 IP 或域名'
    return
  }
  if (!isIp(addr) && !isDomain(addr)) {
    addrError.value = '地址要填 IP 或域名，不带 http:// 和路径'
    return
  }
  if (addForm.value.note.length > 128) {
    toast.error('备注最多 128 个字')
    return
  }
  const port = Number(addForm.value.port)
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    toast.error('端口要在 1~65535 之间')
    return
  }
  submitting.value = true
  try {
    const created = await adminApi.createSubRelay({
      addr,
      mode: addForm.value.mode,
      port,
      note: addForm.value.note.trim(),
    })
    let cmd = ''
    if (created?.id != null) {
      try {
        const data = await adminApi.subRelayCommand(created.id)
        cmd = data?.install_command || ''
      } catch {
        // 命令没拿到不挡流程：列表里每行还能再点「复制命令」
      }
    }
    installCommand.value = cmd
    addStep.value = 'command'
    await loadRows()
  } catch (e) {
    toast.error(e?.message || '添加失败')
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
            <label class="sr-field-label" for="sr-tunnel-port">隧道端口</label>
            <Input
              id="sr-tunnel-port"
              v-model="form.sub_relay_tunnel_port"
              type="number"
              data-test="in-tunnel-port"
              :disabled="loading"
              placeholder="11919"
              @change="commit('sub_relay_tunnel_port')"
            />
            <p class="sr-hint">隧道模式的前置机回连面板用这个端口。</p>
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
              </td>
              <td>{{ modeText(row.mode) }}</td>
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

    <!-- 添加前置机：填信息 → 拿安装命令 -->
    <Modal
      v-model="addOpen"
      :title="addStep === 'form' ? '添加前置机' : '安装命令'"
      width="min(560px, 92vw)"
      :persistent="submitting"
    >
      <div v-if="addStep === 'form'" class="sr-stack">
        <div class="sr-field">
          <label class="sr-field-label" for="sr-add-addr">地址</label>
          <Input
            id="sr-add-addr"
            v-model="addForm.addr"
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
            <label class="sr-radio" :class="{ 'is-active': addForm.mode === 'direct' }">
              <input v-model="addForm.mode" type="radio" value="direct" data-test="mode-direct" />
              <span class="sr-radio-main">直连</span>
              <span class="sr-radio-desc">前置机直接回源到面板 1919</span>
            </label>
            <label class="sr-radio" :class="{ 'is-active': addForm.mode === 'tunnel' }">
              <input v-model="addForm.mode" type="radio" value="tunnel" data-test="mode-tunnel" />
              <span class="sr-radio-main">隧道</span>
              <span class="sr-radio-desc">1919 连不通时选这个</span>
            </label>
          </div>
        </div>

        <div class="sr-field">
          <label class="sr-field-label" for="sr-add-port">端口</label>
          <Input
            id="sr-add-port"
            v-model="addForm.port"
            type="number"
            data-test="add-port"
            @update:model-value="portTouched = true"
          />
          <p class="sr-hint">纯 IP 默认 8081，域名默认 443（要签证书）。</p>
        </div>

        <div class="sr-field">
          <label class="sr-field-label" for="sr-add-note">备注</label>
          <Input
            id="sr-add-note"
            v-model="addForm.note"
            maxlength="128"
            data-test="add-note"
            placeholder="可选，比如「香港前置」「某客户专用」"
          />
        </div>
      </div>

      <div v-else class="sr-stack">
        <p class="sr-hint">
          登录 <code class="sr-inline-code">{{ addForm.addr }}</code>，把下面这条命令粘到 root shell 里执行：
          装 nginx、签证书、写反代规则，跑完这台机器就能拉订阅了。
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
          <template v-if="addStep === 'form'">
            <Button variant="secondary" size="sm" @click="addOpen = false">取消</Button>
            <Button
              variant="primary"
              size="sm"
              :loading="submitting"
              data-test="add-submit"
              @click="submitAdd"
            >
              添加
            </Button>
          </template>
          <Button v-else variant="primary" size="sm" data-test="add-done" @click="addOpen = false">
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

.sr-hint {
  margin: 0;
  font-size: var(--text-xs);
  line-height: var(--text-xs-line);
  color: var(--text-muted);
}

.sr-hint--danger {
  color: var(--danger);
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
