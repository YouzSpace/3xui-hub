<script setup>
/**
 * 手动发信（原「批量发信」）。
 *
 * 拆成独立组件的原因：原来整张批量发信卡和邮箱配置、通知、定时共处一个 1500 行的
 * Email.vue —— 正文框每敲一个字都会让整个页面的渲染函数重跑一遍（体感发卡）。
 * 迁到这里后状态和渲染都只属于本卡片，且刷新 / 切页回来后还能从后端任务表恢复进度。
 *
 * 为兼容旧入口，接口仍是 POST /admin-api/email/batch-send（mode=single|filter|all）；
 * single 现在支持任意邮箱（含未注册用户）并以换行 / 逗号分隔多个收件人。
 */
import { ref, computed, watch, onMounted, onUnmounted } from 'vue'
import { useToast } from '@/components/ui/Toast.vue'
import { adminApi } from '@/api/admin'
import Card from '@/components/ui/Card.vue'
import Button from '@/components/ui/Button.vue'
import Input from '@/components/ui/Input.vue'
import Select from '@/components/ui/Select.vue'
import MultiSelect from '@/components/ui/MultiSelect.vue'
import Badge from '@/components/ui/Badge.vue'

const props = defineProps({
  // 当前是否停留在「手动发信」Tab：不在时停轮询（切回来再续）
  active: { type: Boolean, default: false },
})

const toast = useToast()

const VARS = [
  '{{email}}', '{{user_id}}', '{{site_title}}', '{{used}}', '{{limit}}',
  '{{percent}}', '{{plan_name}}', '{{expire_date}}', '{{days_left}}', '{{subscribe_url}}',
]

const modeOptions = [
  { label: '指定收件人', value: 'single' },
  { label: '按条件筛选', value: 'filter' },
  { label: '全部用户', value: 'all' },
]

const userStatusOptions = [
  { label: '正常（未过期、未超量）', value: 'normal' },
  { label: '已耗尽（过期或超量）', value: 'depleted' },
  { label: '不限状态', value: 'all' },
]

const NO_PLAN_OPTION = { label: '未购买过套餐', value: 0 }
const planOptions = ref([])
const batchPlanOptions = computed(() => [
  NO_PLAN_OPTION,
  ...planOptions.value.map((p) => ({ label: p.name, value: p.id })),
])

let plansLoaded = false
const loadPlans = async () => {
  if (plansLoaded) return
  try {
    const plans = await adminApi.listPlans({ all: 1 })
    planOptions.value = Array.isArray(plans) ? plans : []
    plansLoaded = true
  } catch (e) {
    planOptions.value = []
  }
}

const batch = ref({
  mode: 'single', // single=指定收件人（支持未注册邮箱） / filter=按条件 / all=全部用户
  subject: '',
  body: '',
  plan_ids: [],
  include_no_plan: false,
  user_status: 'normal',
  single_query: '',
})

const batchSending = ref(false)
// 当前展示的任务（提交成功后 / 从服务端任务表恢复）
const lastTask = ref(null)
const progress = ref(null)
const finished = ref(false)
const estimateSeconds = ref(0)
const rateLimited = ref(null)

const batchPercent = computed(() => {
  const p = progress.value
  const total = Number(p?.total) || 0
  if (total <= 0) return 0
  const done = (Number(p.sent) || 0) + (Number(p.failed) || 0)
  return Math.max(0, Math.min(100, Math.round((done / total) * 100)))
})

// 预计时长文案：同旧版口径（<60 秒按秒显示，否则向上取整到分钟）
const batchEstimateText = computed(() => {
  const sec = Math.max(0, Number(estimateSeconds.value) || 0)
  if (sec <= 0) return ''
  if (sec < 60) return `预计 ${sec} 秒内发完`
  return `预计 ${Math.ceil(sec / 60)} 分钟内发完`
})

// ===== 任务进度轮询 =====
let pollTimer = null
let pollSeq = 0

const stopPolling = () => {
  if (pollTimer) {
    clearTimeout(pollTimer)
    pollTimer = null
  }
  pollSeq++
}

const pollOnce = async () => {
  const id = lastTask.value?.batch_id
  if (!id) return
  const seq = ++pollSeq
  try {
    const p = await adminApi.mailBatchProgress(id)
    if (seq !== pollSeq) return
    if (p) {
      progress.value = p
      if (p.done === true || p.status === 'interrupted') {
        finished.value = true
        return
      }
    }
  } catch (e) {
    // 轮询失败保持静默，下一轮自己重试；不打断正在看页面的人
    if (seq !== pollSeq) return
  }
  if (seq !== pollSeq || !props.active) return
  pollTimer = setTimeout(() => {
    pollTimer = null
    if (seq === pollSeq) pollOnce()
  }, 5000)
}

const startPolling = () => {
  stopPolling()
  if (!props.active || !lastTask.value?.batch_id) return
  pollOnce()
}

// 从批量发信响应 / 任务列表项统一归一到本组件的展示结构
const applyTask = (t) => {
  lastTask.value = {
    batch_id: t.batch_id,
    total: t.total,
    mode: t.mode || '',
    subject: t.subject || '',
    created_at: t.created_at || null,
  }
  progress.value = {
    batch_id: t.batch_id,
    total: t.total,
    sent: t.sent ?? 0,
    failed: t.failed ?? 0,
    remaining: t.remaining ?? 0,
    done: t.done === true,
    status: t.status || (t.done ? 'done' : 'running'),
  }
  finished.value = t.done === true || t.status === 'interrupted'
}

let restored = false
const restoreLatest = async () => {
  if (restored) return
  restored = true
  try {
    const res = await adminApi.mailBatchList(5)
    const items = Array.isArray(res?.items) ? res.items : []
    // 只恢复「当前还在跑」或「最近一次」的任务；没有任务则保持空态
    if (!lastTask.value && items.length) {
      applyTask(items[0])
      if (props.active && !finished.value) startPolling()
    }
  } catch (e) {
    restored = false // 下一次进入 Tab 再试
  }
}

watch(
  () => props.active,
  (on) => {
    if (on) {
      restoreLatest()
      if (!lastTask.value) return
      if (!finished.value) startPolling()
    } else {
      stopPolling()
    }
  },
  { immediate: true }
)

// 「按条件筛选」才需要套餐下拉：首次切到该模式时再加载，别每次进页面都多打一个全量套餐请求
watch(
  () => batch.value.mode,
  (m) => {
    if (m !== 'single') loadPlans()
  },
  { immediate: true }
)

const splitPlanSelection = (ids) => {
  const arr = Array.isArray(ids) ? ids : []
  const planIds = arr.filter((id) => Number(id) > 0).map((id) => Number(id))
  return { plan_ids: planIds, include_no_plan: arr.some((id) => Number(id) === 0) }
}

const onBatchSend = async () => {
  if (!batch.value.subject.trim()) return toast.error('请填写邮件标题')
  if (!batch.value.body.trim()) return toast.error('请填写邮件内容')
  if (batch.value.mode === 'single' && !batch.value.single_query.trim()) {
    return toast.error('请填写收件人（邮箱或用户 ID）')
  }
  batchSending.value = true
  stopPolling()
  try {
    const res = await adminApi.batchSendEmail({
      ...batch.value,
      ...splitPlanSelection(batch.value.plan_ids),
    })
    applyTask({
      batch_id: res.batch_id,
      total: res.total,
      mode: batch.value.mode,
      subject: batch.value.subject,
      created_at: new Date().toISOString(),
      sent: 0,
      failed: 0,
      remaining: res.total,
      done: false,
      status: 'running',
    })
    finished.value = false
    estimateSeconds.value = res.estimate_seconds
    rateLimited.value = res.rate_limited ?? null
    toast.success(`已加入发送队列，共 ${res.total} 封`)
    if (props.active) startPolling()
  } catch (e) {
    toast.error(e?.message || '发送失败')
  } finally {
    batchSending.value = false
  }
}

const statusText = computed(() => {
  const p = progress.value
  if (!p) return ''
  if (p.status === 'interrupted') return '已中断'
  if (finished.value) return '已完成'
  if ((p.sent || 0) + (p.failed || 0) > 0) return '发送中'
  return '排队中'
})

const statusClass = computed(() => {
  const p = progress.value
  if (!p) return ''
  if (p.status === 'interrupted') return 'is-warn'
  if (finished.value) return 'is-ok'
  return 'is-running'
})

onMounted(() => {
  if (props.active) restoreLatest()
})
onUnmounted(stopPolling)
</script>

<template>
  <Card class="email-card email-card-full mm-card">
    <template #header>
      <div class="mm-head">
        <div>
          <h2>手动发信</h2>
          <p class="mm-sub">填写收件人后发送；未注册的邮箱也可以直接发。也可以按条件或全部用户群发。</p>
        </div>
      </div>
    </template>

    <div class="mm-grid">
      <div class="mm-form">
        <div class="mm-field">
          <div class="mm-field-head">
            <span class="email-label">发送对象</span>
            <div class="mm-mode-tabs" role="tablist" aria-label="发送对象方式">
              <button
                v-for="m in modeOptions"
                :key="m.value"
                type="button"
                class="mm-mode-tab"
                :class="{ 'is-active': batch.mode === m.value }"
                @click="batch.mode = m.value"
              >{{ m.label }}</button>
            </div>
          </div>

          <template v-if="batch.mode === 'single'">
            <textarea
              v-model="batch.single_query"
              class="mm-addresses"
              rows="3"
              placeholder="收件邮箱，或用户 ID（多个用换行 / 逗号分隔）"
            ></textarea>
            <p class="mm-hint">支持尚未注册的邮箱。多个收件人用换行、逗号或空格分隔即可（一次最多 500 个）。</p>
          </template>

          <template v-else-if="batch.mode === 'filter'">
            <div class="mm-two">
              <div>
                <label class="email-label">用户状态</label>
                <Select v-model="batch.user_status" :options="userStatusOptions" />
              </div>
              <div>
                <label class="email-label">限定套餐（可选，可多选）</label>
                <MultiSelect
                  v-model="batch.plan_ids"
                  :options="batchPlanOptions"
                  placeholder="不限套餐"
                />
              </div>
            </div>
          </template>

          <p v-else class="mm-hint mm-all-note">
            发给所有已启用账号（含未购买过套餐、已过期、已超量的人）；<strong>被封禁的账号不会收到</strong>。
          </p>
        </div>

        <div class="mm-field">
          <label class="email-label">邮件标题</label>
          <Input v-model="batch.subject" placeholder="例如：您的套餐即将到期" />
        </div>

        <div class="mm-field">
          <div class="mm-field-head">
            <span class="email-label">邮件正文</span>
          </div>
          <textarea
            v-model="batch.body"
            class="email-template mm-body"
            rows="10"
            placeholder="邮件内容，支持下方变量"
          ></textarea>
          <div class="email-vars mm-vars">
            <span class="email-vars-label">可用变量：</span>
            <code v-for="v in VARS" :key="v" class="email-var">{{ v }}</code>
          </div>
        </div>

        <div class="mm-foot">
          <Button :loading="batchSending" @click="onBatchSend">
            {{ batch.mode === 'single' ? '发送' : '加入发送队列' }}
          </Button>
        </div>
      </div>

      <aside class="mm-side">
        <div class="mm-side-head">
          <span class="mm-side-title">发送进度</span>
          <span v-if="progress" class="mm-pill" :class="statusClass">{{ statusText }}</span>
        </div>

        <template v-if="progress">
          <p class="mm-count">已发 {{ progress.sent }} / {{ progress.total }}</p>
          <div
            class="mm-track"
            role="progressbar"
            :aria-valuenow="batchPercent"
            aria-valuemin="0"
            aria-valuemax="100"
          >
            <span class="mm-fill" :style="{ width: batchPercent + '%' }"></span>
          </div>
          <p class="mm-meta">
            <span v-if="progress.failed > 0" class="mm-failed">失败 {{ progress.failed }} 封</span>
            <span v-if="!finished && progress.remaining > 0">剩余 {{ progress.remaining }} 封</span>
            <span v-if="rateLimited">每分钟 {{ rateLimited }} 封</span>
          </p>
          <p v-if="finished && progress.status !== 'interrupted'" class="email-progress-done">
            发送完成（成功 {{ progress.sent }} / 失败 {{ progress.failed }}）
          </p>
          <p v-if="progress.status === 'interrupted'" class="mm-interrupted">
            发送中断：成功 {{ progress.sent }} / 失败 {{ progress.failed }}，还有 {{ progress.remaining }} 封未发（服务重启过？）。
          </p>
          <p v-if="progress.failed > 0" class="email-progress-hint--failed mm-fail-hint">
            失败 {{ progress.failed }} 封，去「日志」Tab 看原因
          </p>
          <p v-if="!finished && batchEstimateText" class="mm-estimate">{{ batchEstimateText }}</p>
          <p class="mm-restore">进度已保存在「日志」里，刷新页面后仍会保留。</p>
        </template>
        <p v-else class="mm-empty">
          发送后进度会显示在这里；刷新页面后可在「日志」里继续查看。
        </p>
      </aside>
    </div>
  </Card>
</template>

<style scoped src="@/assets/styles/pages/admin/Email.css"></style>
