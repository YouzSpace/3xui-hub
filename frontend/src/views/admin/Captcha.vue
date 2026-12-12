<script setup>
/**
 * 人机验证配置。独立成一个 tab 而不是塞在邮件设置里：这些 key 跟 SMTP 无关。
 *
 * 支持三种服务商，都可以选一个当主用、另一个当备用：
 *   turnstile  Cloudflare Turnstile（免费、无感）
 *   altcha     ALTCHA 自建 PoW（纯前端算力，服务端只验签）
 *   cap        Cap 自建 PoW（需要单独跑一个 Cap 服务）
 *
 * 主服务商加载不出来（国内最常见）或者校验失败时，前端会自动切到备用。
 * 两个都不选 = 不启用，登录注册完全不受影响。
 */
import { computed, onMounted, ref } from 'vue'
import Card from '@/components/ui/Card.vue'
import Input from '@/components/ui/Input.vue'
import Select from '@/components/ui/Select.vue'
import Button from '@/components/ui/Button.vue'
import Badge from '@/components/ui/Badge.vue'
import Icon from '@/components/ui/Icon.vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'

const toast = useToast()

const PROVIDERS = [
  { value: '', label: '不启用' },
  { value: 'turnstile', label: 'Cloudflare Turnstile' },
  { value: 'altcha', label: 'ALTCHA（自建）' },
  { value: 'cap', label: 'Cap（自建）' },
]

// PBKDF2 的 cost（迭代次数）。用户端每找一个 counter 都要算 cost 次哈希，
// 服务端只验一次。数值越大越抗刷，用户也等得越久。
//
// 括号里的秒数按 16 bit 前缀（65,536 次期望尝试）重算：2026-12 修复了
// 之前 keyPrefix 恒定 8 bit（256 次）的缺陷，实际耗时约为旧标签的 10~15 倍。
// 基准：4 核桌面浏览器；手机约慢 1.5~2 倍。
const DIFFICULTY = [
  { value: '1000', label: '轻量（约 3 秒，推荐）' },
  { value: '3000', label: '较轻（约 8 秒）' },
  { value: '5000', label: '标准（约 15 秒）' },
  { value: '10000', label: '严格（约 30 秒）' },
  { value: '50000', label: '很严格（约 2.5 分钟，不推荐）' },
]

const form = ref({
  captcha_provider: '',
  captcha_fallback: '',
  turnstile_site_key: '',
  turnstile_secret: '',
  altcha_hmac_key: '',
  altcha_cost: '',
  altcha_ttl_minutes: '',
  cap_endpoint: '',
  cap_site_key: '',
  captcha_on_register: '0',
  captcha_on_send_code: '0',
  captcha_on_user_email_login: '0',
  captcha_on_user_token_login: '0',
  captcha_on_forgot_password: '0',
  captcha_on_admin_login: '0',
})

/**
 * 入口开关：配了服务商不等于处处强制，每个入口单独开。
 * 值统一用 '1'/'0' 字符串（后端 validator 只收这两个值），
 * 不用 v-model 直接绑 checkbox 的布尔值 —— 那样会把 true/false 写进配置。
 */
const SCOPES = [
  { key: 'captcha_on_register', label: '注册', hint: '注册账号时校验（邮箱模式下发码那步已校验过的，注册不再重复）' },
  { key: 'captcha_on_send_code', label: '发送邮箱验证码', hint: '注册 / 找回密码共用的发码接口' },
  { key: 'captcha_on_user_email_login', label: '用户邮箱登录', hint: '用户端用邮箱 + 密码登录' },
  { key: 'captcha_on_user_token_login', label: '用户 Token 登录', hint: '用户端用订阅 Token 登录' },
  { key: 'captcha_on_forgot_password', label: '找回密码发码', hint: '忘记密码时发送验证码' },
  { key: 'captcha_on_admin_login', label: '管理员登录', hint: '后台登录页' },
]
const loading = ref(false)
const saving = ref(false)
// 密钥类字段回显的是解密后的明文；留空提交表示「不改」，避免改个 site key 把密钥清掉
const secretTouched = ref({ turnstile_secret: false, altcha_hmac_key: false })

const enabled = computed(() => form.value.captcha_provider !== '')
const fallbackOptions = computed(() =>
  PROVIDERS.filter((p) => p.value !== form.value.captcha_provider),
)
const showTurnstile = computed(
  () => form.value.captcha_provider === 'turnstile' || form.value.captcha_fallback === 'turnstile',
)
const showAltcha = computed(
  () => form.value.captcha_provider === 'altcha' || form.value.captcha_fallback === 'altcha',
)
const showCap = computed(
  () => form.value.captcha_provider === 'cap' || form.value.captcha_fallback === 'cap',
)

async function load() {
  loading.value = true
  try {
    const data = await adminApi.getCaptcha()
    if (data) Object.assign(form.value, data)
  } catch (e) {
    toast.error(e.message || '读取配置失败')
  } finally {
    loading.value = false
  }
}

async function save() {
  const p = form.value.captcha_provider
  const fb = form.value.captcha_fallback
  if (p !== '' && p === fb) {
    toast.error('备用服务商不能和主服务商相同')
    return
  }
  if ((p === 'turnstile' || fb === 'turnstile') && !form.value.turnstile_site_key.trim()) {
    toast.error('启用 Turnstile 需要填 Site Key')
    return
  }
  if ((p === 'cap' || fb === 'cap') && !form.value.cap_endpoint.trim()) {
    toast.error('启用 Cap 需要填服务地址')
    return
  }

  saving.value = true
  try {
    const scopes = {}
    for (const s of SCOPES) scopes[s.key] = form.value[s.key] === '1' ? '1' : '0'
    await adminApi.saveCaptcha({
      // 入口开关：始终提交完整 6 个键，避免「只改开关却没带某个键」时漏写
      ...scopes,
      captcha_provider: p,
      captcha_fallback: fb,
      turnstile_site_key: form.value.turnstile_site_key.trim(),
      // 没动过就传空串，后端会保留原值
      turnstile_secret: secretTouched.value.turnstile_secret ? form.value.turnstile_secret.trim() : '',
      altcha_hmac_key: secretTouched.value.altcha_hmac_key ? form.value.altcha_hmac_key.trim() : '',
      altcha_cost: form.value.altcha_cost || '1000',
      altcha_ttl_minutes: form.value.altcha_ttl_minutes || '10',
      cap_endpoint: form.value.cap_endpoint.trim(),
      cap_site_key: form.value.cap_site_key.trim(),
    })
    toast.success('已保存')
    secretTouched.value = { turnstile_secret: false, altcha_hmac_key: false }
    await load()
  } catch (e) {
    toast.error(e.message || '保存失败')
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>

<template>
  <div class="cap">
    <div class="cap-head">
      <div>
        <h1 class="ch-page-title">人机验证</h1>
        <p class="ch-desc">
          挡机器人注册和撞库。启用后：发邮箱验证码前必须先过验证、图形码模式下直接替代图形码、管理员登录也要过。
        </p>
      </div>
      <Button variant="primary" size="sm" :loading="saving" @click="save">
        <Icon name="check" :size="16" /> 保存
      </Button>
    </div>

    <Card>
      <div class="cap-row">
        <span class="cap-label">服务商</span>
        <Select
          v-model="form.captcha_provider"
          :options="PROVIDERS"
          size="sm"
          wrapper-class="cap-select"
          :disabled="loading"
        />
        <span class="cap-hint-inline">{{ enabled ? '已启用' : '未启用' }}</span>
      </div>
      <div class="cap-row cap-row-fallback">
        <span class="cap-label">备用服务商</span>
        <Select
          v-model="form.captcha_fallback"
          :options="fallbackOptions"
          size="sm"
          wrapper-class="cap-select"
          :disabled="loading || !enabled"
        />
        <span class="cap-hint-inline">
          主服务商加载不出来或校验失败时自动切到它（选「不启用」= 不切换）
        </span>
      </div>
      <p class="cap-tip">
        <Badge variant="info">说明</Badge>
        不启用时登录和注册完全不受影响，适合还没准备好 key 的部署。
      </p>

      <!-- 入口开关：只拦你勾选的地方，避免「只想挡注册」却让管理员登录也算一遍 -->
      <div class="cap-group" data-test="captcha-scopes">
        <h2 class="cap-group-title">在哪些入口启用</h2>
        <p class="cap-hint">
          勾选的入口在用户提交前要求完成验证；没勾的入口即使上面选了服务商也直接放行。
          还没选服务商时，这里的开关不会生效。
        </p>
        <div class="cap-scope-list">
          <label
            v-for="s in SCOPES"
            :key="s.key"
            class="cap-scope"
            :class="{ 'cap-scope--disabled': !enabled }"
          >
            <input
              type="checkbox"
              class="cap-scope-input"
              :data-test="`scope-${s.key}`"
              :checked="form[s.key] === '1'"
              :disabled="loading || saving || !enabled"
              @change="form[s.key] = $event.target.checked ? '1' : '0'"
            />
            <span class="cap-scope-body">
              <span class="cap-scope-label">{{ s.label }}</span>
              <span class="cap-scope-hint">{{ s.hint }}</span>
            </span>
          </label>
        </div>
      </div>

      <template v-if="showTurnstile">
        <div class="cap-group">
          <h2 class="cap-group-title">
            Cloudflare Turnstile
            <Badge v-if="form.captcha_provider === 'turnstile'" variant="success">主用</Badge>
            <Badge v-else variant="default">备用</Badge>
          </h2>
          <div class="cap-field">
            <label class="cap-label">Site Key<span class="cap-req">*</span></label>
            <Input v-model="form.turnstile_site_key" placeholder="0x4AAAAAAA..." />
            <p class="cap-hint">公开 key，会下发到前端渲染 widget。</p>
          </div>
          <div class="cap-field">
            <label class="cap-label">Secret Key<span class="cap-req">*</span></label>
            <Input
              v-model="form.turnstile_secret"
              type="password"
              placeholder="输入后不会明文显示，留空则保持原值"
              @input="secretTouched.turnstile_secret = true"
            />
            <p class="cap-hint">保密，只在服务端校验 token 时使用，加密存库。</p>
          </div>
          <p class="cap-tip">
            <Badge variant="warning">测试</Badge>
            想先跑通链路可以用 CF 官方测试密钥（永远通过）：Site Key
            <code>1x00000000000000000000AA</code>，Secret Key
            <code>1x0000000000000000000000000000000AA</code>。
          </p>
        </div>
      </template>

      <template v-if="showAltcha">
        <div class="cap-group">
          <h2 class="cap-group-title">
            ALTCHA
            <Badge v-if="form.captcha_provider === 'altcha'" variant="success">主用</Badge>
            <Badge v-else variant="default">备用</Badge>
          </h2>
          <div class="cap-field">
            <label class="cap-label">HMAC Key<span class="cap-req">*</span></label>
            <Input
              v-model="form.altcha_hmac_key"
              type="password"
              placeholder="随便一串长随机字符串，留空则保持原值"
              @input="secretTouched.altcha_hmac_key = true"
            />
            <p class="cap-hint">
              自己定的密钥，服务端用它给 challenge 签名。不需要联网，不依赖任何第三方。
            </p>
          </div>
          <div class="cap-field">
            <label class="cap-label">难度</label>
            <Select
              v-model="form.altcha_cost"
              :options="DIFFICULTY"
              size="sm"
              wrapper-class="cap-select"
            />
            <p class="cap-hint">
              每次尝试的迭代次数（cost）。难度主要由 16 bit 前缀承担（65,536 次尝试），
              这里只影响单次开销——1000 已够用，调高只会让用户等更久。
            </p>
          </div>
          <div class="cap-field">
            <label class="cap-label">有效期（分钟）</label>
            <Input v-model="form.altcha_ttl_minutes" placeholder="10" />
            <p class="cap-hint">
              一次验证的结果多久内有效，范围 1~60。太短用户填表慢一点就失效，太长等于放宽重放窗口。
            </p>
          </div>
          <p class="cap-tip">
            <Badge variant="info">自建</Badge>
            纯前端算力验证，零成本、不吃服务商额度。challenge 由本站
            <code>/api/captcha/altcha-challenge</code> 下发，脚本随面板一起分发，不连任何第三方。
          </p>
        </div>
      </template>

      <template v-if="showCap">
        <div class="cap-group">
          <h2 class="cap-group-title">
            Cap
            <Badge v-if="form.captcha_provider === 'cap'" variant="success">主用</Badge>
            <Badge v-else variant="default">备用</Badge>
          </h2>
          <div class="cap-field">
            <label class="cap-label">服务地址<span class="cap-req">*</span></label>
            <Input v-model="form.cap_endpoint" placeholder="https://cap.example.com/cap" />
            <p class="cap-hint">
              必须是浏览器能访问到的地址。自己部署的 Cap 还要加一个
              <code>POST /siteverify</code> 路由（见文档）。
            </p>
          </div>
          <div class="cap-field">
            <label class="cap-label">Site Key</label>
            <Input v-model="form.cap_site_key" placeholder="可留空" />
            <p class="cap-hint">Cap 的公开标识，留空则用默认值。</p>
          </div>
          <p class="cap-tip">
            <Badge variant="warning">需要额外服务</Badge>
            Cap 是自建方案，要单独跑一个 Cap 服务（Node/Bun）。不跑服务就选 ALTCHA。
          </p>
        </div>
      </template>
    </Card>
  </div>
</template>

<style scoped>
.cap {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
}
.cap-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--space-1rem, 16px);
}
.cap-row {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  flex-wrap: wrap;
}
.cap-row-fallback {
  margin-top: var(--space-3);
}
.cap-label {
  font-size: var(--text-sm);
  color: var(--text-secondary);
  min-width: 84px;
}
.cap-req {
  color: var(--danger);
  margin-left: 2px;
}
/* 只控制容器宽度，边框/圆角/箭头都交给 Select 组件（和全站一致） */
.cap-select {
  min-width: 220px;
}
.cap-hint {
  font-size: var(--text-xs);
  color: var(--text-muted);
  margin: 4px 0 0;
}
.cap-hint-inline {
  font-size: var(--text-xs);
  color: var(--text-muted);
}
.cap-field {
  margin-top: var(--space-4);
}
.cap-group {
  margin-top: var(--space-4);
  padding-top: var(--space-4);
  border-top: 1px solid var(--border-subtle);
}
.cap-group-title {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: 0 0 var(--space-2);
  font-size: var(--text-sm);
  font-weight: 600;
  color: var(--text-primary);
}
.cap-tip {
  display: flex;
  align-items: flex-start;
  gap: var(--space-2);
  margin: var(--space-3) 0 0;
  font-size: var(--text-xs);
  color: var(--text-secondary);
  line-height: 1.6;
}
.cap-tip code {
  padding: 1px 4px;
  border-radius: 4px;
  background: var(--bg-elevated);
  font-family: var(--font-mono, monospace);
  font-size: 11px;
}
.cap-scope-list {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(260px, 1fr));
  gap: var(--space-2);
  margin-top: var(--space-3);
}
.cap-scope {
  display: flex;
  align-items: flex-start;
  gap: var(--space-2);
  padding: var(--space-3);
  border: 1px solid var(--border-subtle);
  border-radius: 8px;
  cursor: pointer;
}
.cap-scope--disabled {
  opacity: 0.55;
  cursor: not-allowed;
}
.cap-scope-input {
  margin-top: 2px;
  accent-color: var(--primary);
}
.cap-scope-body {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.cap-scope-label {
  font-size: var(--text-sm);
  color: var(--text-primary);
}
.cap-scope-hint {
  font-size: var(--text-xs);
  color: var(--text-muted);
}
@media (max-width: 767px) {
  .cap-head {
    flex-direction: column;
  }
  .cap-select {
    min-width: 0;
    width: 100%;
  }
}
</style>
