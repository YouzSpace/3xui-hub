<script setup>
/**
 * 安全 · 限流规则。
 *
 * 一个开关一组卡片：关掉 = 该组完全放行（后端不查限流表、不计数），参数 0 = 该项不限。
 * 全部键都是字符串（与 site_configs 一致），读写走 /admin-api/rate-limits：
 *   GET  → {key: value}（含全部 rate_* 键）
 *   PUT  → body 同形状，逐键校验后落库，保存后立即生效
 *
 * 校验在前端先拦：开关只认 '0'/'1'，参数只认 0~1000000 的整数；
 * 非法值提示后不发请求。开关关闭时参数框置灰但值保留（重新打开不用重填）。
 */
import { computed, onMounted, reactive, ref } from 'vue'
import Card from '@/components/ui/Card.vue'
import Button from '@/components/ui/Button.vue'
import Input from '@/components/ui/Input.vue'
import Select from '@/components/ui/Select.vue'
import Badge from '@/components/ui/Badge.vue'
import Icon from '@/components/ui/Icon.vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'

const toast = useToast()

const MAX_VALUE = 1000000

/**
 * 「全站防护」的模板选项。空值 = 自定义：不套模板，只用手填的数值。
 * 传 rate_preset 时后端会按档位一并写入每分钟上限与封禁时长。
 */
const PRESET_OPTIONS = [
  { label: '自定义', value: '' },
  { label: '宽松', value: 'loose' },
  { label: '标准', value: 'standard' },
  { label: '严格', value: 'strict' },
]

/**
 * 9 组限流配置。params 的顺序就是卡片里输入框的排列顺序。
 * tip 写清楚「触发后会怎样」，而不是复述字段名。
 * 「全站防护」排第一：它是全站总闸，其余各组是单业务入口的细调。
 */
const GROUPS = [
  {
    key: 'global',
    title: '全站防护',
    enableKey: 'rate_global_enabled',
    // 组内第一项是模板下拉：选中一档后随保存一起提交 rate_preset
    preset: true,
    tip: '所有 /api/* 请求按 IP 限速：超速第 1、2 次各封 5 分钟，第 3 次起按上面的封禁时长；404 探测首次封 5 分钟、翻倍、封顶 1 小时。',
    params: [
      { key: 'rate_ip_per_minute', label: '每 IP 每分钟总请求', unit: '次/分钟', def: '300' },
      { key: 'rate_ban_minutes', label: '超速封禁时长（第 3 次起）', unit: '分钟', def: '30' },
      { key: 'rate_probe_per_minute', label: '每分钟 404 次数上限', unit: '次/分钟', def: '20' },
    ],
  },
  {
    key: 'login',
    title: '用户登录',
    enableKey: 'rate_login_enabled',
    tip: '连续输错密码达到上限后，该账号被锁定，锁定期内正确密码也不放行。',
    params: [
      { key: 'rate_login_max_attempts', label: '失败次数', unit: '次', def: '5' },
      { key: 'rate_login_lock_seconds', label: '锁定秒', unit: '秒', def: '300' },
    ],
  },
  {
    key: 'token',
    title: 'Token 登录',
    enableKey: 'rate_token_login_enabled',
    tip: '同一 IP 每分钟最多用 Token 登录这么多次，超出返回 429。',
    params: [
      { key: 'rate_token_login_per_minute', label: '每 IP 每分钟', unit: '次', def: '30' },
    ],
  },
  {
    key: 'register',
    title: '用户注册',
    enableKey: 'rate_register_enabled',
    tip: '同一 IP 每小时最多注册这么多个账号，超出的注册被拒绝。',
    params: [
      { key: 'rate_register_ip_hourly', label: '每 IP 每小时', unit: '个', def: '10' },
    ],
  },
  {
    key: 'verify',
    title: '验证码与人机验证',
    enableKey: 'rate_verify_enabled',
    tip: '验证码连续试错达到上限后锁定；取挑战单独限速，挡住批量刷人机验证。',
    params: [
      { key: 'rate_verify_max_attempts', label: '试错上限', unit: '次', def: '10' },
      { key: 'rate_verify_lock_seconds', label: '锁定秒', unit: '秒', def: '300' },
      { key: 'rate_captcha_challenge_per_minute', label: '取挑战每 IP 每分钟', unit: '次', def: '30' },
    ],
    // 组内的第二个开关：取挑战限速可以单独关掉（与整组开关是「且」的关系）
    subEnable: { key: 'rate_captcha_challenge_enabled', label: '取挑战单独限速' },
  },
  {
    key: 'payment_notify',
    title: '支付回调',
    enableKey: 'rate_payment_notify_enabled',
    tip: '同一 IP 每分钟最多接收这么多次支付回调，防止伪造回调刷接口。',
    params: [
      { key: 'rate_payment_notify_per_minute', label: '每 IP 每分钟', unit: '次', def: '60' },
    ],
  },
  {
    key: 'payment_ops',
    title: '支付与用户操作',
    enableKey: 'rate_payment_ops_enabled',
    tip: '查询支付状态、重试支付、创建重置、同步流量这些操作，同一 IP 每分钟合计上限。',
    params: [
      { key: 'rate_payment_ops_per_minute', label: '每 IP 每分钟', unit: '次', def: '20' },
    ],
  },
  {
    key: 'sub_reset',
    title: '订阅重置',
    enableKey: 'rate_sub_reset_enabled',
    tip: '同一订阅两次重置之间至少要隔这么多个小时。',
    params: [
      { key: 'rate_sub_reset_interval_hours', label: '间隔小时', unit: '小时', def: '24' },
    ],
  },
  {
    key: 'admin_login',
    title: '管理端登录',
    enableKey: 'rate_admin_login_enabled',
    tip: '单账号连错锁号；整个 IP 与全站失败过多会限速与冷却，挡住撞库。',
    params: [
      { key: 'rate_admin_login_max_attempts', label: '单账号失败上限', unit: '次', def: '5' },
      { key: 'rate_admin_login_lock_seconds', label: '单账号锁定秒', unit: '秒', def: '900' },
      { key: 'rate_admin_login_ip_per_minute', label: '每 IP 每分钟尝试', unit: '次', def: '30' },
      { key: 'rate_admin_login_ip_fail_max', label: '每 IP 失败上限', unit: '次', def: '10' },
      { key: 'rate_admin_login_ip_fail_window_seconds', label: '每 IP 失败窗口', unit: '秒', def: '600' },
      { key: 'rate_admin_login_global_fail_max', label: '全站失败上限', unit: '次', def: '100' },
      { key: 'rate_admin_login_global_fail_window_seconds', label: '全站失败窗口', unit: '秒', def: '300' },
      { key: 'rate_admin_login_global_cooldown_seconds', label: '全站冷却', unit: '秒', def: '120' },
    ],
  },
]

// 三档模板键：取值 loose / standard / strict，空 = 自定义（不套模板）
const PRESET_KEY = 'rate_preset'

// 全部要读写的键（开关 + 参数 + 子开关 + 模板）
const ALL_KEYS = GROUPS.flatMap((g) => [
  g.enableKey,
  ...(g.subEnable ? [g.subEnable.key] : []),
  ...(g.preset ? [PRESET_KEY] : []),
  ...g.params.map((p) => p.key),
])

// 模板组里的参数键：手改这些数值就算「自定义」，模板回落到空
const PRESET_PARAM_KEYS = new Set(
  GROUPS.filter((g) => g.preset).flatMap((g) => g.params.map((p) => p.key)),
)

const values = reactive({})
const loading = ref(false)
const saving = ref(false)

const isEnabled = (group) => values[group.enableKey] === '1'

const resetDefaults = () => {
  for (const g of GROUPS) {
    values[g.enableKey] = '1'
    if (g.subEnable) values[g.subEnable.key] = '1'
    if (g.preset) values[PRESET_KEY] = ''
    for (const p of g.params) values[p.key] = p.def
  }
}

// 先铺默认值：后端慢/读失败时首屏就有完整 9 组，不会闪一下空表单
resetDefaults()

const load = async () => {
  loading.value = true
  resetDefaults()
  try {
    const data = await adminApi.getRateLimits()
    if (data && typeof data === 'object') {
      for (const k of ALL_KEYS) {
        if (data[k] !== undefined && data[k] !== null && data[k] !== '') {
          values[k] = String(data[k])
        }
      }
    }
  } catch (e) {
    // 后端尚未合入（404）或读取失败：按默认值展示，保存时再报错
    toast.error(e?.message || '读取限流配置失败')
  } finally {
    loading.value = false
  }
}

// 只允许非负整数：在输入阶段就把非法字符剔掉（粘贴带空格/负号的情况也挡）
const onNumberInput = (key, raw) => {
  const cleaned = String(raw ?? '').replace(/[^\d]/g, '').slice(0, 7)
  values[key] = cleaned
  // 手动改模板组的数值 = 不再套用档位：模板回落到「自定义」，否则保存时
  // 后端会按档位把刚填的数覆盖掉。
  if (PRESET_PARAM_KEYS.has(key)) values[PRESET_KEY] = ''
}

/** 校验全部值；返回第一条错误文案，全部合法返回 null */
const validate = () => {
  for (const g of GROUPS) {
    if (values[g.enableKey] !== '0' && values[g.enableKey] !== '1') {
      return `「${g.title}」的开关值不合法`
    }
    if (g.subEnable && values[g.subEnable.key] !== '0' && values[g.subEnable.key] !== '1') {
      return `「${g.title}」的${g.subEnable.label}开关值不合法`
    }
    // 模板下拉只认三档或空值（自定义）
    if (g.preset && !PRESET_OPTIONS.some((o) => o.value === values[PRESET_KEY])) {
      return `「${g.title}」的模板值不合法`
    }
    for (const p of g.params) {
      const raw = String(values[p.key] ?? '')
      if (raw === '' || !/^\d+$/.test(raw)) {
        return `「${g.title}」的${p.label}请填非负整数`
      }
      const n = Number(raw)
      if (n < 0 || n > MAX_VALUE) {
        return `「${g.title}」的${p.label}需在 0 ~ ${MAX_VALUE} 之间`
      }
    }
  }
  return null
}

const save = async () => {
  const err = validate()
  if (err) {
    toast.error(err)
    return
  }
  const payload = {}
  for (const k of ALL_KEYS) payload[k] = String(values[k])
  saving.value = true
  try {
    const data = await adminApi.saveRateLimits(payload)
    // 后端回保存后的全量：以它为准回填（后端可能做了归一）
    if (data && typeof data === 'object') {
      for (const k of ALL_KEYS) {
        if (data[k] !== undefined && data[k] !== null && data[k] !== '') {
          values[k] = String(data[k])
        }
      }
    }
    toast.success('已保存，立即生效')
  } catch (e) {
    toast.error(e?.message || '保存失败')
  } finally {
    saving.value = false
  }
}

// 卡片容器上的 data-keys：便于测试与排查确认「9 组、全部键都在」
const totalKeys = computed(() => ALL_KEYS.length)

onMounted(load)
</script>

<template>
  <div class="rl">
    <div class="rl-head">
      <div>
        <h1 class="ch-page-title">限流规则</h1>
        <p class="rl-sub">
          开关关掉 = 这一组完全放行；参数填 <code>0</code> 表示该项不限制。保存后立即生效，无需重启。
        </p>
      </div>
      <Button variant="primary" size="sm" :loading="saving" :disabled="loading" @click="save">
        <Icon name="check" :size="16" /> 保存
      </Button>
    </div>

    <p v-if="loading" class="rl-empty">加载中…</p>

    <p class="rl-note">防护强度用模板一键设置，需要细调再改下面的单项。</p>

    <div class="rl-groups" :data-groups="GROUPS.length" :data-keys="totalKeys">
      <Card v-for="g in GROUPS" :key="g.key" class="rl-card" :data-group="g.key">
        <template #header>
          <div class="rl-card-head">
            <h2 class="rl-card-title">{{ g.title }}</h2>
            <label class="email-switch">
              <input
                v-model="values[g.enableKey]"
                type="checkbox"
                class="email-switch-input"
                true-value="1"
                false-value="0"
                :data-test="`toggle-${g.key}`"
              />
              <span class="email-switch-slider"></span>
            </label>
            <span class="rl-status" :class="{ 'rl-status--off': !isEnabled(g) }">
              {{ isEnabled(g) ? '已启用' : '已关闭（放行）' }}
            </span>
          </div>
        </template>

        <div v-if="g.preset" class="rl-preset" :class="{ 'rl-item--disabled': !isEnabled(g) }">
          <label class="rl-label">防护模板</label>
          <Select
            v-model="values[PRESET_KEY]"
            :options="PRESET_OPTIONS"
            :disabled="!isEnabled(g)"
            :data-test="`preset-${g.key}`"
          />
        </div>

        <div class="rl-grid">
          <div
            v-for="p in g.params"
            :key="p.key"
            class="rl-item"
            :class="{ 'rl-item--disabled': !isEnabled(g) }"
          >
            <label class="rl-label">{{ p.label }}（{{ p.unit }}）</label>
            <Input
              :model-value="values[p.key]"
              type="text"
              inputmode="numeric"
              :disabled="!isEnabled(g)"
              :data-test="`input-${p.key}`"
              @update:model-value="(v) => onNumberInput(p.key, v)"
            />
          </div>
        </div>

        <div v-if="g.subEnable" class="rl-subrow" :class="{ 'rl-item--disabled': !isEnabled(g) }">
          <label class="email-switch">
            <input
              v-model="values[g.subEnable.key]"
              type="checkbox"
              class="email-switch-input"
              true-value="1"
              false-value="0"
              :disabled="!isEnabled(g)"
              :data-test="`toggle-${g.key}-sub`"
            />
            <span class="email-switch-slider"></span>
          </label>
          <span class="rl-label">{{ g.subEnable.label }}</span>
        </div>

        <p class="rl-tip">{{ g.tip }}</p>
      </Card>
    </div>

    <p class="rl-tip rl-foot">
      <Badge variant="info">说明</Badge>
      数值范围 0 ~ {{ MAX_VALUE }}；填 0 = 该项不限制。开关关闭时下面的参数保留但不再生效。
    </p>
  </div>
</template>

<style scoped>
.rl { display: flex; flex-direction: column; gap: var(--space-4); }
.rl-head { display: flex; align-items: flex-start; justify-content: space-between; gap: var(--space-4); }
.rl-sub { font-size: var(--text-sm); color: var(--text-secondary); margin: var(--space-1) 0 0; }
.rl-sub code, .rl-tip code {
  padding: 0 4px;
  border-radius: var(--radius-sm);
  background: var(--bg-hover);
  font-size: var(--text-xs);
}
.rl-empty { font-size: var(--text-sm); color: var(--text-muted); text-align: center; padding: var(--space-6) 0; }
.rl-note { font-size: var(--text-sm); color: var(--text-secondary); margin: 0; }
.rl-preset { margin-bottom: var(--space-3); transition: opacity 0.15s; }
/* min(320px, 100%)：容器窄于 320 时按 100% 走，不横向溢出 */
.rl-groups { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(320px, 100%), 1fr)); gap: var(--space-4); }
.rl-card { margin: 0; }
.rl-card-head { display: flex; align-items: center; gap: var(--space-3); }
.rl-card-title { margin: 0; font-size: var(--text-base); font-weight: var(--font-semibold); color: var(--text-primary); }
.rl-status { font-size: var(--text-xs); color: var(--success, #16a34a); }
.rl-status--off { color: var(--text-muted); }
.rl-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(140px, 100%), 1fr)); gap: var(--space-3); }
.rl-item { min-width: 0; transition: opacity 0.15s; }
.rl-item--disabled { opacity: 0.5; }
.rl-label { display: block; font-size: var(--text-sm); font-weight: var(--font-medium); color: var(--text-secondary); margin-bottom: var(--space-1); }
.rl-subrow { display: flex; align-items: center; gap: var(--space-3); margin-top: var(--space-3); }
.rl-tip { font-size: var(--text-xs); color: var(--text-muted); margin-top: var(--space-3); line-height: 1.6; }
.rl-foot { display: flex; align-items: center; gap: var(--space-2); flex-wrap: wrap; }
/* 开关样式与 Email.vue 一致（同一套 token），保证两个页面观感统一 */
.email-switch { position: relative; display: inline-block; width: 48px; height: 27px; flex-shrink: 0; }
.email-switch-input { opacity: 0; width: 0; height: 0; position: absolute; }
.email-switch-slider { position: absolute; cursor: pointer; inset: 0; background: var(--switch-off, #d1d5db); border-radius: 14px; transition: 0.3s; box-shadow: inset 0 1px 3px rgba(0,0,0,0.1); }
.email-switch-slider::before { content: ''; position: absolute; height: 21px; width: 21px; left: 3px; bottom: 3px; background: var(--switch-knob, #fff); border-radius: 50%; transition: 0.3s; box-shadow: 0 2px 4px rgba(0,0,0,0.2); }
.email-switch-input:checked + .email-switch-slider { background: var(--switch-on, #2563eb); }
.email-switch-input:checked + .email-switch-slider::before { transform: translateX(21px); }
@media (max-width: 767px) {
  .rl-head { flex-direction: column; align-items: stretch; }
  .rl-groups { grid-template-columns: minmax(0, 1fr); }
  /* 手机上每组参数逐行排：auto-fit 的 140px 下限在 390 宽下会挤成三列、把第三个输入框顶出屏幕 */
  .rl-grid { grid-template-columns: minmax(0, 1fr); }
  .rl-tip { overflow-wrap: anywhere; }
}
</style>
