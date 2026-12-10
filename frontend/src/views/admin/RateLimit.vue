<script setup>
/**
 * 安全 · 限流规则（Issue #187 限流参数减负：42 → 5）。
 *
 * 全部键都是字符串（与 site_configs 一致），读写走 /admin-api/rate-limits：
 *   GET  → {key: value}（只含 5 个暴露键，首次部署自动回填默认值）
 *   PUT  → body 同形状，逐键校验后落库，保存后立即生效
 *
 * 架构：全站防护只有一个数值（rate_ip_per_minute，每 IP 每分钟总请求数），
 * 不管请求打到哪条路径 —— 判据是「这个 IP 发得太频繁」。扫描防护按「每分钟猜错
 * 几次」封禁扫描器。登录 / 注册防护保留既有语义。其余旧键不再暴露（后端各处
 * 仍按旧键读取兜底，历史值继续生效）。
 *
 * 量纲统一是「每分钟」，界面上不出现任何「每秒」的说法。
 */
import { computed, onMounted, reactive, ref } from 'vue'
import Card from '@/components/ui/Card.vue'
import Button from '@/components/ui/Button.vue'
import Input from '@/components/ui/Input.vue'
import Badge from '@/components/ui/Badge.vue'
import Icon from '@/components/ui/Icon.vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'

const toast = useToast()

const MAX_VALUE = 1000000

/**
 * 3 张卡片、5 个输入框。tip 写清楚「触发后会怎样」，而不是复述字段名。
 */
const GROUPS = [
  {
    key: 'global',
    title: '全站防护',
    tip: '每个 IP 每分钟最多请求这么多次（60 秒固定窗口，不管访问哪条路径）。超了就全 429；订阅、节点心跳、支付回调、静态资源不占这个额度。',
    params: [
      { key: 'rate_ip_per_minute', label: '每 IP 每分钟最多请求', unit: '次', def: '60' },
      { key: 'rate_ban_minutes', label: '超速封禁时长（前两次）', unit: '分钟', def: '5' },
      { key: 'rate_ban_hours', label: '超速封禁时长（第三次起）', unit: '小时', def: '24' },
    ],
  },
  {
    key: 'probe',
    title: '扫描防护',
    tip: '同一个 IP 每分钟猜错地址（访问不存在的页面）超过次数就封禁。重犯时长翻倍，最长 24 小时。',
    params: [
      { key: 'rate_probe_per_minute', label: '每分钟猜错几次就封', unit: '次', def: '8' },
      { key: 'rate_probe_ban_minutes', label: '首次封禁时长', unit: '分钟', def: '10' },
    ],
  },
  {
    key: 'login',
    title: '登录防护',
    tip: '连续输错密码达到上限后，该账号被锁定，锁定期内正确密码也不放行。',
    params: [
      { key: 'rate_login_max_attempts', label: '连续失败几次锁定', unit: '次', def: '5' },
      { key: 'rate_login_lock_seconds', label: '锁定时长', unit: '秒', def: '300' },
    ],
  },
  {
    key: 'register',
    title: '注册防护',
    tip: '同一 IP 每小时最多注册这么多个账号，超出的注册被拒绝。',
    params: [
      { key: 'rate_register_ip_hourly', label: '同 IP 每小时最多注册', unit: '个', def: '10' },
    ],
  },
]

// 全部要读写的键
const ALL_KEYS = GROUPS.flatMap((g) => g.params.map((p) => p.key))

const values = reactive({})
const loading = ref(false)
const saving = ref(false)

const resetDefaults = () => {
  for (const g of GROUPS) {
    for (const p of g.params) values[p.key] = p.def
  }
}

// 先铺默认值：后端慢/读失败时首屏就有完整表单，不会闪一下空表单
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
}

/** 校验全部值；返回第一条错误文案，全部合法返回 null */
const validate = () => {
  for (const g of GROUPS) {
    for (const p of g.params) {
      const raw = String(values[p.key] ?? '')
      if (raw === '' || !/^\d+$/.test(raw)) {
        return `「${g.title}」的${p.label}请填正整数`
      }
      const n = Number(raw)
      if (n < 1 || n > MAX_VALUE) {
        return `「${g.title}」的${p.label}需在 1 ~ ${MAX_VALUE} 之间`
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

// 卡片容器上的 data-keys：便于测试与排查确认「3 组、4 个键都在」
const totalKeys = computed(() => ALL_KEYS.length)

onMounted(load)
</script>

<template>
  <div class="rl">
    <div class="rl-head">
      <div>
        <h1 class="ch-page-title">限流规则</h1>
        <p class="rl-sub">
          一个数值管全局：全站只看「这个 IP 发得是否太频繁」，参数填错了也不会把站点打开。保存后立即生效，无需重启。
        </p>
      </div>
      <Button variant="primary" size="sm" :loading="saving" :disabled="loading" @click="save">
        <Icon name="check" :size="16" /> 保存
      </Button>
    </div>

    <p v-if="loading" class="rl-empty">加载中…</p>

    <div class="rl-groups" :data-groups="GROUPS.length" :data-keys="totalKeys">
      <Card v-for="g in GROUPS" :key="g.key" class="rl-card" :data-group="g.key">
        <template #header>
          <div class="rl-card-head">
            <h2 class="rl-card-title">{{ g.title }}</h2>
          </div>
        </template>

        <div class="rl-grid">
          <div v-for="p in g.params" :key="p.key" class="rl-item">
            <label class="rl-label">{{ p.label }}（{{ p.unit }}）</label>
            <Input
              :model-value="values[p.key]"
              type="text"
              inputmode="numeric"
              :data-test="`input-${p.key}`"
              @update:model-value="(v) => onNumberInput(p.key, v)"
            />
          </div>
        </div>

        <p class="rl-tip">{{ g.tip }}</p>
      </Card>
    </div>

    <p class="rl-tip rl-foot">
      <Badge variant="info">说明</Badge>
      数值范围 1 ~ {{ MAX_VALUE }}。全站防护的计数在数据库里，重启不丢；订阅、节点心跳、支付回调、静态资源自动豁免。
    </p>  </div>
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
/* min(320px, 100%)：容器窄于 320 时按 100% 走，不横向溢出 */
.rl-groups { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(320px, 100%), 1fr)); gap: var(--space-4); }
.rl-card { margin: 0; }
.rl-card-head { display: flex; align-items: center; gap: var(--space-3); }
.rl-card-title { margin: 0; font-size: var(--text-base); font-weight: var(--font-semibold); color: var(--text-primary); }
.rl-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(140px, 100%), 1fr)); gap: var(--space-3); }
.rl-item { min-width: 0; }
.rl-label { display: block; font-size: var(--text-sm); font-weight: var(--font-medium); color: var(--text-secondary); margin-bottom: var(--space-1); }
.rl-tip { font-size: var(--text-xs); color: var(--text-muted); margin-top: var(--space-3); line-height: 1.6; }
.rl-foot { display: flex; align-items: center; gap: var(--space-2); flex-wrap: wrap; }
@media (max-width: 767px) {
  .rl-head { flex-direction: column; align-items: stretch; }
  .rl-groups { grid-template-columns: minmax(0, 1fr); }
  /* 手机上每组参数逐行排：auto-fit 的 140px 下限在 390 宽下会挤成三列、把输入框顶出屏幕 */
  .rl-grid { grid-template-columns: minmax(0, 1fr); }
  .rl-tip { overflow-wrap: anywhere; }
}
</style>
