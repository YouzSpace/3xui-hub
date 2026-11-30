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
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'

const props = defineProps({
  platform: { type: Object, required: true },
})

const toast = useToast()

const list = ref([])
const loading = ref(false)

// 新建弹窗
const creating = ref(false)
const showCreate = ref(false)
const createForm = ref({ name: '', balance: '', remark: '' })

// 详情抽屉
const detail = ref(null)
const logs = ref([])
const detailLoading = ref(false)
const recharging = ref(false)
const rechargeForm = ref({ amount: '', note: '' })
const newSecret = ref('')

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

async function resetSecret() {
  if (!confirm('重置后旧 Secret 立即失效，对方的请求会全部 401。确定继续？')) return
  try {
    const res = await adminApi.apiResetSecret(detail.value.id)
    newSecret.value = res?.secret || ''
    toast.success('已重置')
  } catch (e) {
    toast.error(e.message || '重置失败')
  }
}

onMounted(load)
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
            <th class="ta-r">可售套餐</th>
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
            <td class="ta-r">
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

    <!-- 详情抽屉 -->
    <div v-if="detail" class="apic-mask" @click.self="detail = null">
      <div class="apic-drawer">
        <div class="apic-drawer-head">
          <div>
            <h3>{{ detail.name }}</h3>
            <p class="apic-sub">{{ platform.label }} · {{ detail.status === 1 ? '启用中' : '已停用' }}</p>
          </div>
          <button type="button" class="apic-close" @click="detail = null">×</button>
        </div>

        <section class="apic-sec">
          <h4>凭证</h4>
          <div class="apic-kv">
            <span>API Key</span>
            <code>{{ detail.api_key_full }}</code>
          </div>
          <div class="apic-kv">
            <span>Secret</span>
            <code>••••••••••••</code>
            <button type="button" class="apic-link" @click="resetSecret">重置</button>
          </div>
          <div v-if="newSecret" class="apic-warn">
            新 Secret（只显示这一次）：<code>{{ newSecret }}</code>
          </div>
        </section>

        <section class="apic-sec">
          <h4>余额</h4>
          <div class="apic-balance">¥{{ yuan(detail.balance) }}</div>
          <div class="apic-inline">
            <Input v-model="rechargeForm.amount" placeholder="金额，负数为扣减" />
            <Input v-model="rechargeForm.note" placeholder="备注" />
            <Button size="sm" variant="primary" :loading="recharging" @click="submitRecharge">记账</Button>
          </div>
          <ul class="apic-logs">
            <li v-for="l in logs" :key="l.id">
              <span class="apic-sub">{{ String(l.created_at).replace('T', ' ').slice(0, 16) }}</span>
              <span :class="l.amount > 0 ? 'apic-plus' : 'apic-minus'">
                {{ l.amount > 0 ? '+' : '' }}{{ yuan(l.amount) }}
              </span>
              <span class="apic-sub">余 {{ yuan(l.balance_after) }}</span>
              <span class="apic-sub apic-ellipsis">{{ l.note }}</span>
            </li>
            <li v-if="!logs.length && !detailLoading" class="apic-sub">还没有流水</li>
          </ul>
        </section>

        <section class="apic-sec">
          <h4>可售套餐</h4>
          <p class="apic-hint">
            {{
              detail.allowed_plans?.length
                ? '已限定的套餐：' + detail.allowed_plans.join(', ')
                : '当前不限（所有上架套餐都能卖）。要限定请在下面接口里设置 allowed_plans。'
            }}
          </p>
        </section>
      </div>
    </div>
  </div>
</template>

<style scoped>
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
.apic-drawer {
  position: absolute;
  top: 0;
  right: 0;
  bottom: 0;
  width: min(520px, 100vw);
  background: var(--bg-surface);
  padding: var(--space-4);
  overflow-y: auto;
  box-shadow: -8px 0 24px rgba(0, 0, 0, 0.12);
}
.apic-drawer-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  margin-bottom: var(--space-4);
}
.apic-drawer-head h3 {
  margin: 0;
  font-size: var(--text-lg);
}
.apic-close {
  background: none;
  border: none;
  font-size: 22px;
  line-height: 1;
  color: var(--text-muted);
  cursor: pointer;
}
.apic-sec {
  padding: var(--space-3) 0;
  border-top: 1px solid var(--border-subtle);
}
.apic-sec h4 {
  margin: 0 0 var(--space-2);
  font-size: var(--text-sm);
  color: var(--text-secondary);
}
.apic-kv {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: 4px 0;
  font-size: var(--text-sm);
}
.apic-kv > span {
  min-width: 72px;
  color: var(--text-muted);
}
.apic-kv code {
  font-family: var(--font-mono, monospace);
  font-size: var(--text-xs);
  background: var(--bg-elevated);
  padding: 2px 6px;
  border-radius: 4px;
  word-break: break-all;
}
.apic-warn {
  margin-top: var(--space-2);
  padding: var(--space-2);
  border-radius: var(--radius-md);
  background: var(--bg-elevated);
  font-size: var(--text-xs);
  color: var(--warning, #b45309);
  line-height: 1.6;
}
.apic-balance {
  font-size: 26px;
  font-weight: 600;
  font-variant-numeric: tabular-nums;
  margin-bottom: var(--space-2);
}
.apic-inline {
  display: flex;
  gap: var(--space-2);
  margin-bottom: var(--space-3);
}
.apic-logs {
  list-style: none;
  margin: 0;
  padding: 0;
  font-size: var(--text-xs);
}
.apic-logs li {
  display: flex;
  gap: var(--space-2);
  padding: 5px 0;
  border-bottom: 1px solid var(--border-subtle);
}
.apic-plus {
  color: var(--success, #16a34a);
  font-variant-numeric: tabular-nums;
}
.apic-minus {
  color: var(--danger, #dc2626);
  font-variant-numeric: tabular-nums;
}
.apic-ellipsis {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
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
  }
}
</style>
