<script setup>
/**
 * API 对接方列表（某个平台下的）。
 *
 * 一个对接方 = 一套 key/secret + 一个余额池 + 一份可售套餐清单。
 * secret 只在创建和重置时显示一次，之后只给打码的 key。
 */
import { computed, onMounted, ref } from 'vue'
import Card from '@/components/ui/Card.vue'
import Input from '@/components/ui/Input.vue'
import Button from '@/components/ui/Button.vue'
import Badge from '@/components/ui/Badge.vue'
import Icon from '@/components/ui/Icon.vue'
import Select from '@/components/ui/Select.vue'
import Modal from '@/components/ui/Modal.vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'
import { useConfirm } from '@/composables/useConfirm'

const props = defineProps({
  platform: { type: Object, required: true },
})

const toast = useToast()
const { confirm } = useConfirm()

const list = ref([])
const loading = ref(false)

// 新建弹窗
const creating = ref(false)
const showCreate = ref(false)
const createForm = ref({ name: '', balance: '', remark: '' })

// 详情抽屉
const detail = ref(null)
const detailOpen = ref(false)
const allPlans = ref([])
const selectedPlans = ref([])
const savingPlans = ref(false)
const logs = ref([])
const detailLoading = ref(false)
const recharging = ref(false)
const rechargeForm = ref({ amount: '', note: '' })
const newSecret = ref('')

// 凭证展示弹窗（新建后 / 查看密钥，都用项目自己的 Modal，不用浏览器 alert）
const credOpen = ref(false)
const credTitle = ref('')
const credKey = ref('')
const credSecret = ref('')
const credHint = ref('')

const platformKey = computed(() => props.platform?.key || '')

function yuan(cents) {
  const v = Number(cents || 0)
  return (v / 100).toFixed(2)
}

function toCents(raw) {
  const n = Number(String(raw || '').trim())
  if (!Number.isFinite(n)) return 0
  return Math.round(n * 100)
}

async function load() {
  loading.value = true
  try {
    const data = await adminApi.apiClients(platformKey.value)
    list.value = Array.isArray(data) ? data : []
  } catch (e) {
    toast.error(e.message || '加载失败')
    list.value = []
  } finally {
    loading.value = false
  }
}

async function submitCreate() {
  if (!createForm.value.name.trim()) {
    toast.error('请填写名称')
    return
  }
  creating.value = true
  try {
    const res = await adminApi.apiCreateClient({
      name: createForm.value.name.trim(),
      platform: platformKey.value,
      balance: toCents(createForm.value.balance),
      remark: createForm.value.remark.trim(),
    })
    showCreate.value = false
    createForm.value = { name: '', balance: '', remark: '' }
    await load()
    if (res?.secret) {
      alert(
        '请把下面两项复制给对方，secret 只显示这一次：\n\n' +
          'API Key: ' + res.api_key + '\n' +
          'Secret:  ' + res.secret,
      )
    }
  } catch (e) {
    toast.error(e.message || '创建失败')
  } finally {
    creating.value = false
  }
}

async function openDetail(row) {
  detail.value = row
  selectedPlans.value = Array.isArray(row.allowed_plans) ? [...row.allowed_plans] : []
  detailOpen.value = true
  detailLoading.value = true
  newSecret.value = ''
  rechargeForm.value = { amount: '', note: '' }
  try {
    const data = await adminApi.apiClientLogs(row.id)
    logs.value = Array.isArray(data) ? data : []
  } catch (e) {
    logs.value = []
  } finally {
    detailLoading.value = false
  }
}

async function toggleStatus(row) {
  try {
    await adminApi.apiUpdateClient(row.id, { status: row.status === 1 ? 0 : 1 })
    await load()
    if (detail.value?.id === row.id) {
      detail.value = list.value.find((x) => x.id === row.id) || null
    }
  } catch (e) {
    toast.error(e.message || '操作失败')
  }
}

async function submitRecharge() {
  const cents = toCents(rechargeForm.value.amount)
  if (!cents) {
    toast.error('请输入非 0 金额')
    return
  }
  recharging.value = true
  try {
    await adminApi.apiAdjustBalance(detail.value.id, {
      amount: cents,
      note: rechargeForm.value.note.trim() || (cents > 0 ? '后台充值' : '后台扣减'),
    })
    rechargeForm.value = { amount: '', note: '' }
    await load()
    detail.value = list.value.find((x) => x.id === detail.value.id) || null
    const data = await adminApi.apiClientLogs(detail.value.id)
    logs.value = Array.isArray(data) ? data : []
    toast.success('已记账')
  } catch (e) {
    toast.error(e.message || '操作失败')
  } finally {
    recharging.value = false
  }
}

// secretShown 控制抽屉里是打码还是明文；点「查看」时才去后端要
const secretShown = ref(false)

async function showSecret() {
  if (secretShown.value) {
    secretShown.value = false
    credSecret.value = ''
    return
  }
  try {
    const res = await adminApi.apiGetSecret(detail.value.id)
    credSecret.value = res?.secret || ''
    secretShown.value = true
  } catch (e) {
    toast.error(e.message || '读取密钥失败')
  }
}

async function copyText(text, label) {
  try {
    await navigator.clipboard.writeText(text)
    toast.success(label + ' 已复制')
  } catch (e) {
    toast.error('复制失败，请手动选中复制')
  }
}

async function resetSecret() {
  if (!confirm('重置后旧 Secret 立即失效，对方的请求会全部 401。确定继续？')) return
  try {
    const res = await adminApi.apiResetSecret(detail.value.id)
    newSecret.value = res?.secret || ''
    credTitle.value = '密钥已重置'
    credKey.value = detail.value.api_key_full || ''
    credSecret.value = newSecret.value
    credHint.value = '旧密钥已失效，对方的请求会全部 401。请把新 Secret 发给对方。'
    credOpen.value = true
    secretShown.value = true
  } catch (e) {
    toast.error(e.message || '重置失败')
  }
}

// removeClient 删除对接方（订单保留，Key/Secret 立即失效）
async function removeClient() {
  const d = detail.value
  if (!d) return
  if (
    !(await confirm({
      title: '删除对接方',
      message: `删除「${d.name}」？它的 Key / Secret 会立刻失效，对方所有请求将 401。已经下过的订单会保留。`,
      danger: true,
    }))
  )
    return
  try {
    await adminApi.apiDeleteClient(d.id)
    detailOpen.value = false
    detail.value = null
    toast.success('已删除')
    await load()
  } catch (e) {
    toast.error(e.message || '删除失败')
  }
}

// 可售套餐：一个都不勾 = 不限
async function savePlans() {
  const d = detail.value
  if (!d) return
  savingPlans.value = true
  try {
    await adminApi.apiUpdateClient(d.id, { allowed_plans: selectedPlans.value })
    toast.success('可售套餐已保存')
    await load()
  } catch (e) {
    toast.error(e.message || '保存失败')
  } finally {
    savingPlans.value = false
  }
}

async function loadAllPlans() {
  try {
    const res = await adminApi.listPlans({ page: 1, page_size: 200 })
    const rows = Array.isArray(res) ? res : res?.items || res?.list || []
    allPlans.value = rows.filter((p) => p.is_active !== 0 && p.is_active !== false)
  } catch (e) {
    allPlans.value = []
  }
}

onMounted(() => {
  load()
  loadAllPlans()
})
</script>

<template>
  <div class="apic">
    <div class="apic-head">
      <span class="apic-count">
        {{ list.length }} 个对接方
        <span v-if="loading" class="apic-loading">加载中…</span>
      </span>
      <Button variant="primary" size="sm" @click="showCreate = true">
        <Icon name="plus" :size="15" /> 新建对接方
      </Button>
    </div>

    <Card :padding="false">
      <div v-if="!list.length && !loading" class="apic-empty">
        还没有对接方。新建后把 Key / Secret 给对方，它就能调这套接口了。
      </div>
      <table v-else class="apic-table">
        <thead>
          <tr>
            <th>名称</th>
            <th>API Key</th>
            <th class="ta-r">余额</th>
            <th>可售套餐</th>
            <th>最后调用</th>
            <th>状态</th>
            <th></th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="row in list" :key="row.id" @click="openDetail(row)">
            <td>
              <div class="apic-name">{{ row.name }}</div>
              <div v-if="row.remark" class="apic-sub">{{ row.remark }}</div>
            </td>
            <td class="apic-mono">{{ row.api_key }}</td>
            <td class="ta-r apic-money">¥{{ yuan(row.balance) }}</td>
            <td>
              {{ row.allowed_plans?.length ? row.allowed_plans.length + ' 个' : '全部' }}
            </td>
            <td class="apic-sub">{{ row.last_called_at || '从未' }}</td>
            <td>
              <Badge :variant="row.status === 1 ? 'success' : 'default'">
                {{ row.status === 1 ? '启用' : '停用' }}
              </Badge>
            </td>
            <td class="ta-r">
              <button type="button" class="apic-link" @click.stop="toggleStatus(row)">
                {{ row.status === 1 ? '停用' : '启用' }}
              </button>
            </td>
          </tr>
        </tbody>
      </table>
    </Card>

    <!-- 新建弹窗 -->
    <div v-if="showCreate" class="apic-mask" @click.self="showCreate = false">
      <Card class="apic-dialog">
        <h3 class="apic-dialog-title">新建对接方</h3>
        <div class="apic-field">
          <label>名称</label>
          <Input v-model="createForm.name" placeholder="某某发卡站" />
        </div>
        <div class="apic-field">
          <label>初始余额（元）</label>
          <Input v-model="createForm.balance" placeholder="0.00" />
          <p class="apic-hint">对方先充值才能下单；这里填 0 也行，之后在详情里充。</p>
        </div>
        <div class="apic-field">
          <label>备注</label>
          <Input v-model="createForm.remark" placeholder="可选" />
        </div>
        <div class="apic-dialog-actions">
          <Button variant="secondary" size="sm" @click="showCreate = false">取消</Button>
          <Button variant="primary" size="sm" :loading="creating" @click="submitCreate">创建</Button>
        </div>
      </Card>
    </div>

    <!-- 详情弹窗：结构和「余额 → 调整余额」那页一致（.ch-form + .ch-field） -->
    <Modal v-model="detailOpen" :title="detail?.name || '对接方'" width="520px">
      <div class="ch-form">
        <p class="ch-desc">
          {{ platform.label }} · {{ detail?.status === 1 ? '启用中' : '已停用' }}
        </p>

        <label class="ch-field">
          <span>API Key</span>
          <div class="apic-line">
            <code>{{ detail?.api_key_full }}</code>
            <button type="button" class="apic-link" @click="copyText(detail?.api_key_full || '', 'API Key')">
              复制
            </button>
          </div>
        </label>

        <label class="ch-field">
          <span>Secret</span>
          <div class="apic-line">
            <code>{{ secretShown ? credSecret || '…' : '••••••••••••••••' }}</code>
            <button type="button" class="apic-link" @click="showSecret">
              {{ secretShown ? '隐藏' : '查看' }}
            </button>
            <button type="button" class="apic-link" @click="resetSecret">重置</button>
          </div>
        </label>

        <label class="ch-field">
          <span>当前余额</span>
          <div class="apic-amount">¥{{ yuan(detail?.balance) }}</div>
        </label>

        <div class="apic-inline">
          <label class="ch-field apic-grow">
            <span>金额（元，负数为扣减）</span>
            <Input v-model="rechargeForm.amount" placeholder="例如 100.00" />
          </label>
          <label class="ch-field apic-grow">
            <span>备注（可选）</span>
            <Input v-model="rechargeForm.note" placeholder="例如 银行转账" />
          </label>
          <Button
            size="sm"
            variant="primary"
            :loading="recharging"
            class="apic-inline-btn"
            @click="submitRecharge"
          >
            记账
          </Button>
        </div>

        <div class="apic-logs">
          <p class="apic-logs-title">最近流水</p>
          <ul v-if="logs.length" class="apic-logs-list">
            <li v-for="l in logs" :key="l.id" class="apic-log">
              <span class="apic-log-amt" :class="l.amount > 0 ? 'is-in' : 'is-out'">
                {{ l.amount > 0 ? '+' : '' }}{{ yuan(l.amount) }}
              </span>
              <span class="apic-sub">余 {{ yuan(l.balance_after) }}</span>
              <span class="apic-sub">{{ String(l.created_at).replace('T', ' ').slice(0, 16) }}</span>
              <span class="apic-sub apic-ellipsis" :title="l.note">{{ l.note }}</span>
            </li>
          </ul>
          <p v-else class="apic-sub">{{ detailLoading ? '加载中…' : '还没有余额变动' }}</p>
        </div>

        <div class="ch-field">
          <span>可售套餐</span>
          <div class="apic-plans">
            <label v-for="p in allPlans" :key="p.id" class="ch-check-row">
              <input v-model="selectedPlans" type="checkbox" :value="p.id" />
              <span class="apic-plan-name">{{ p.name }}</span>
              <span class="apic-sub">{{ p.months }} 个月 · ¥{{ yuan(Math.round(Number(p.price || 0) * 100)) }}</span>
            </label>
            <p v-if="!allPlans.length" class="apic-sub">后台还没有套餐</p>
          </div>
          <div class="apic-plan-actions">
            <Button size="sm" variant="secondary" :loading="savingPlans" @click="savePlans">保存</Button>
            <span class="apic-sub">一个都不勾 = 不限，所有上架套餐都能卖</span>
          </div>
        </div>
      </div>

      <template #footer>
        <Button variant="danger" size="sm" @click="removeClient">删除</Button>
        <Button variant="secondary" size="sm" @click="detailOpen = false">关闭</Button>
      </template>
    </Modal>

    <!-- 凭证展示：新建 / 重置 / 查看都用它 -->
    <Modal v-model="credOpen" :title="credTitle" width="520px">
      <div class="apic-cred">
        <div class="apic-cred-row">
          <span>API Key</span>
          <code>{{ credKey }}</code>
          <button type="button" class="apic-link" @click="copyText(credKey, 'API Key')">复制</button>
        </div>
        <div class="apic-cred-row">
          <span>Secret</span>
          <code>{{ credSecret }}</code>
          <button type="button" class="apic-link" @click="copyText(credSecret, 'Secret')">复制</button>
        </div>
        <p class="apic-hint">{{ credHint }}</p>
      </div>
    </Modal>
  </div>
</template>

<style scoped>
/* 凭证行：标签在上、值是一块可复制的内容 + 右侧操作 */
.apic-line {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}
.apic-line code {
  flex: 1;
  min-width: 0;
  padding: 8px 10px;
  border-radius: var(--radius-md);
  background: var(--bg-elevated);
  font-family: var(--font-mono, monospace);
  font-size: var(--text-xs);
  line-height: 1.5;
  word-break: break-all;
  color: var(--text-primary);
}
.apic-amount {
  font-size: 22px;
  font-weight: 600;
  font-variant-numeric: tabular-nums;
  color: var(--text-primary);
}
/* 记账：两个输入 + 按钮同一行，按钮贴底对齐输入框 */
.apic-inline {
  display: flex;
  align-items: flex-end;
  gap: var(--space-2);
}
.apic-grow {
  flex: 1;
  min-width: 0;
}
.apic-inline-btn {
  margin-bottom: 1px;
}
.apic-logs {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.apic-logs-title {
  margin: 0;
  font-size: var(--text-sm);
  color: var(--text-secondary);
}
.apic-logs-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  max-height: 180px;
  overflow-y: auto;
}
.apic-log {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  font-size: var(--text-xs);
  padding: 5px 0;
  border-bottom: 1px solid var(--border-subtle);
}
.apic-log:last-child {
  border-bottom: 0;
}
.apic-log-amt {
  min-width: 72px;
  font-variant-numeric: tabular-nums;
}
.apic-log-amt.is-in {
  color: var(--success, #16a34a);
}
.apic-log-amt.is-out {
  color: var(--danger, #dc2626);
}
.apic-plans {
  display: flex;
  flex-direction: column;
  gap: 6px;
  max-height: 220px;
  overflow-y: auto;
  padding: 2px 0;
}
.apic-plan-name {
  color: var(--text-primary);
}
.apic-plan-actions {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin-top: var(--space-1);
}
.apic-wrap {
  margin: 0;
  line-height: 1.6;
}
.apic {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}
.apic-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}
.apic-count {
  font-size: var(--text-sm);
  color: var(--text-secondary);
}
.apic-loading {
  margin-left: 6px;
  color: var(--text-muted);
}
.apic-empty {
  padding: var(--space-6);
  text-align: center;
  color: var(--text-muted);
  font-size: var(--text-sm);
}
.apic-table {
  width: 100%;
  border-collapse: collapse;
  font-size: var(--text-sm);
}
.apic-table th {
  padding: 10px 12px;
  text-align: left;
  font-weight: 500;
  color: var(--text-muted);
  border-bottom: 1px solid var(--border-subtle);
  white-space: nowrap;
}
.apic-table td {
  padding: 10px 12px;
  border-bottom: 1px solid var(--border-subtle);
  color: var(--text-primary);
}
.apic-table tbody tr {
  cursor: pointer;
}
.apic-table tbody tr:hover {
  background: var(--bg-elevated);
}
.ta-r {
  text-align: right;
}
.apic-name {
  font-weight: 500;
}
.apic-sub {
  font-size: var(--text-xs);
  color: var(--text-muted);
}
.apic-mono {
  font-family: var(--font-mono, monospace);
  font-size: var(--text-xs);
  color: var(--text-secondary);
}
.apic-money {
  font-variant-numeric: tabular-nums;
}
.apic-link {
  background: none;
  border: none;
  padding: 0;
  color: var(--accent);
  font-size: var(--text-xs);
  cursor: pointer;
}
.apic-mask {
  position: fixed;
  inset: 0;
  background: rgba(0, 0, 0, 0.35);
  display: flex;
  align-items: center;
  justify-content: center;
  z-index: 60;
}
.apic-dialog {
  width: min(440px, calc(100vw - 32px));
}
.apic-dialog-title {
  margin: 0 0 var(--space-3);
  font-size: var(--text-lg);
}
.apic-dialog-actions {
  display: flex;
  justify-content: flex-end;
  gap: var(--space-2);
  margin-top: var(--space-4);
}
.apic-field {
  margin-bottom: var(--space-3);
}
.apic-field label {
  display: block;
  margin-bottom: 6px;
  font-size: var(--text-sm);
  color: var(--text-secondary);
}
.apic-hint {
  margin: 4px 0 0;
  font-size: var(--text-xs);
  color: var(--text-muted);
  line-height: 1.6;
}
@media (max-width: 767px) {
  .apic-table th:nth-child(2),
  .apic-table td:nth-child(2),
  .apic-table th:nth-child(4),
  .apic-table td:nth-child(4) {
    display: none;
  }
  .apic-inline {
    flex-direction: column;
    align-items: stretch;
  }
  .apic-inline-btn {
    margin-bottom: 0;
    width: 100%;
  }
  .apic-plans {
    max-height: 180px;
  }
  /* 窄屏：值占满一行，复制/查看/重置换到下一行，避免和长密钥挤在一起 */
  .apic-line {
    flex-wrap: wrap;
  }
  .apic-line code {
    flex-basis: 100%;
  }
  .apic-plan-actions {
    flex-direction: column;
    align-items: stretch;
    gap: 6px;
  }
}
</style>
