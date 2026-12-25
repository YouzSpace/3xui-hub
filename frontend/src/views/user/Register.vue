<script setup>
/**
 * 用户注册 — 精致优雅风格
 */
import { ref, computed, watch, onMounted, onUnmounted } from 'vue'
import { useRouter } from 'vue-router'
import Input from '@/components/ui/Input.vue'
import Icon from '@/components/ui/Icon.vue'
import ThemeToggle from '@/components/ui/ThemeToggle.vue'
import CaptchaWidget from '@/components/ui/CaptchaWidget.vue'
import { useAuthStore } from '@/stores/auth'
import { useSiteConfigStore } from '@/stores/siteConfig'
import { userApi } from '@/api/user'
import { useToast } from '@/components/ui/Toast.vue'

const auth = useAuthStore()
const siteConfig = useSiteConfigStore()
const router = useRouter()
const toast = useToast()

const email = ref('')
const password = ref('')
const confirmPassword = ref('')
const captcha = ref('')
const captchaSrc = ref('')
const loading = ref(false)

// 邮箱验证相关
const emailCode = ref('')
const emailCodeSending = ref(false)
const emailCodeSent = ref(false)
const emailCodeCountdown = ref(0)
const EMAIL_CODE_COOLDOWN_MS = 60 * 1000
const EMAIL_CODE_DEADLINE_PREFIX = 'register_email_code_deadline:'
// emailError：邮箱域名相关的常驻错误（白名单外 / 一次性邮箱），显示在邮箱输入框下方。
// 与 toast 的区别：toast 几秒就消失，用户回头看只会觉得"点了没反应"。
const emailError = ref('')
let emailCodeTimer = null

const normalizeEmail = (value) => String(value || '').trim().toLowerCase()

const emailCodeDeadlineKey = (value) => `${EMAIL_CODE_DEADLINE_PREFIX}${normalizeEmail(value)}`

const clearEmailCodeTimer = () => {
  if (emailCodeTimer) {
    clearInterval(emailCodeTimer)
    emailCodeTimer = null
  }
}

const readEmailCodeDeadline = (key) => {
  try {
    const raw = sessionStorage.getItem(key)
    const deadline = Number(raw)
    if (!raw || !Number.isFinite(deadline)) return 0
    if (deadline <= Date.now()) {
      sessionStorage.removeItem(key)
      return 0
    }
    return deadline
  } catch {
    return 0
  }
}

const saveEmailCodeDeadline = (key, deadline) => {
  try {
    sessionStorage.setItem(key, String(deadline))
  } catch {
    // 存储不可用时仍保留当前页倒计时，不让发码流程报错。
  }
}

const removeEmailCodeDeadline = (key) => {
  try {
    sessionStorage.removeItem(key)
  } catch {
    // 同上：清理失败不影响页面状态。
  }
}

const startEmailCodeCountdown = (deadline, key) => {
  clearEmailCodeTimer()
  const update = () => {
    emailCodeCountdown.value = Math.max(0, Math.ceil((deadline - Date.now()) / 1000))
    if (emailCodeCountdown.value > 0) return
    removeEmailCodeDeadline(key)
    clearEmailCodeTimer()
  }
  update()
  if (emailCodeCountdown.value > 0) emailCodeTimer = setInterval(update, 1000)
}

const restoreEmailCodeCountdown = () => {
  clearEmailCodeTimer()
  const key = emailCodeDeadlineKey(email.value)
  if (!normalizeEmail(email.value)) {
    emailCodeCountdown.value = 0
    emailCodeSent.value = false
    return
  }
  const deadline = readEmailCodeDeadline(key)
  if (!deadline) {
    emailCodeCountdown.value = 0
    emailCodeSent.value = false
    return
  }
  emailCodeSent.value = true
  startEmailCodeCountdown(deadline, key)
}

// 人机验证（Turnstile / ALTCHA / Cap，由后端配置决定）。provider 为空就不渲染、也不校验。
// payload 一次性 + 有有效期，所以每次提交失败都要 reset 换新的。
const captchaToken = ref('')
const captchaRef = ref(null)
const captchaFallback = computed(() => siteConfig.captchaFallback)

// 后台按入口单独开关：注册/图形码这条只看 register，发码那条只看 send_code。
// 开关关或 provider 未配置都不渲染、也不拦（与后端 captchaGate 同口径）。
const captchaProvider = computed(() =>
  siteConfig.registerCaptcha ? siteConfig.captchaProvider : '',
)
const sendCodeProvider = computed(() =>
  siteConfig.sendCodeCaptcha ? siteConfig.captchaProvider : '',
)

// 人机验证还在算的时候，注册和发码都点不动（否则只会弹「请先完成人机验证」）
const captchaPending = computed(() => !!captchaProvider.value && !captchaToken.value)
const sendPending = computed(() => !!sendCodeProvider.value && !captchaToken.value)

// 用户改了邮箱就清掉旧的域名错误，并恢复该邮箱独立的发码冷却。
watch(email, () => {
  emailError.value = ''
  restoreEmailCodeCountdown()
}, { immediate: true })

const useEmailVerify = computed(() => siteConfig.registerEmailVerify)

// 提交按钮的等待态只看「注册这一口」：邮箱模式下后端放行（发码时已验过），
// 不能因为注册开关开着而卡住一个不需要再算 PoW 的提交。
const submitPending = computed(() => (useEmailVerify.value ? false : captchaPending.value))

const refreshCaptcha = () => { captchaSrc.value = userApi.captchaUrl() }
onMounted(refreshCaptcha)

const isAmbiguousRegisterError = (error) => {
  const raw = error?.raw || error
  if (!raw || raw.response || raw.code === 'ERR_CANCELED' || raw.name === 'CanceledError') return false
  const code = raw.code || error?.code
  const message = `${raw.message || ''} ${error?.message || ''}`
  return code === 'ECONNABORTED' || code === 'ETIMEDOUT' || code === 'ERR_NETWORK' || /timeout|network/i.test(message)
}

const onRegister = async () => {
  if (loading.value) return
  if (!email.value.trim()) { toast.error('请输入邮箱'); return }
  if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email.value.trim())) { toast.error('邮箱格式不正确'); return }
  if (password.value.length < 6) { toast.error('密码至少 6 位'); return }
  if (password.value !== confirmPassword.value) { toast.error('两次密码不一致'); return }
  
  if (useEmailVerify.value) {
    if (!emailCode.value.trim()) { toast.error('请输入邮箱验证码'); return }
  } else if (captchaProvider.value) {
    // 开了人机验证就用它替代图形码
    if (!captchaToken.value) { toast.error('请先完成人机验证'); return }
  } else {
    if (!captcha.value.trim()) { toast.error('请输入验证码'); return }
  }
  
  loading.value = true
  try {
    const fullEmail = email.value.trim()
    let result
    if (useEmailVerify.value) {
      // 邮箱验证注册
      result = await auth.registerWithEmailVerify(fullEmail, password.value, emailCode.value.trim())
    } else {
      // 图形码验证注册
      result = await auth.register(fullEmail, password.value, captcha.value.trim(), captchaToken.value)
    }
    if (!result?.access_token) {
      toast.info('请查收邮件，或前往登录确认账号状态')
      router.replace('/login')
      return
    }
    toast.success('注册成功')
    router.replace('/dashboard')
  } catch (e) {
    if (isAmbiguousRegisterError(e)) {
      toast.warning('请求响应异常，账号可能已创建，请优先前往登录确认', 6000)
      return
    }
    const msg = e.message || '注册失败'
    if (msg === '邮箱验证码错误') {
      toast.warning('验证码错误，请重新获取')
    } else {
      toast.error(msg)
    }
    if (!useEmailVerify.value) {
      refreshCaptcha()
      captcha.value = ''
    }
    // token 是一次性的：失败后必须换新的，否则下一次提交会被判 timeout-or-duplicate
    if (captchaProvider.value || sendCodeProvider.value) captchaRef.value?.reset()
  } finally { loading.value = false }
}

const sendEmailCode = async () => {
  if (loading.value || emailCodeSending.value || emailCodeCountdown.value > 0 || sendPending.value) return
  if (!email.value.trim()) { toast.error('请输入邮箱'); return }
  if (!useEmailVerify.value) { toast.error('未启用邮箱验证'); return }
  // 人机验证在发信之前：没过就不发（后端也会再校验一次，前端这层只是为了不白等）
  if (sendCodeProvider.value && !captchaToken.value) { toast.error('请先完成人机验证'); return }
  // 重发前清掉上一次的错误：用户改了邮箱后旧红字不该继续挂着
  emailError.value = ''
  emailCodeSending.value = true
  const requestedEmail = email.value.trim()
  const deadlineKey = emailCodeDeadlineKey(requestedEmail)
  try {
    await userApi.sendEmailVerifyCode(requestedEmail, captchaToken.value)
    const deadline = Date.now() + EMAIL_CODE_COOLDOWN_MS
    saveEmailCodeDeadline(deadlineKey, deadline)
    if (emailCodeDeadlineKey(email.value) === deadlineKey) {
      emailCodeSent.value = true
      startEmailCodeCountdown(deadline, deadlineKey)
    }
    toast.success('验证码已发送')
  } catch (e) {
    const msg = e?.message || '发送失败'
    // 域名不符 / 一次性邮箱：错误常驻在邮箱输入框下方，不用 toast
    // （后端返回的文案本身就是完整的可执行提示，直接展示即可）
    if (msg.includes('常用邮箱') || msg.includes('一次性') || msg.includes('临时邮箱')) {
      emailError.value = msg
    } else {
      toast.error(msg)
    }
  } finally { emailCodeSending.value = false }
}

onUnmounted(() => {
  clearEmailCodeTimer()
})
</script>

<template>
  <div class="reg-page">
    <div class="reg-bg">
      <div class="reg-bg-circle reg-bg-circle--1"></div>
      <div class="reg-bg-circle reg-bg-circle--2"></div>
    </div>
    <div class="reg-top">
      <router-link to="/" class="reg-back"><Icon name="chevron-left" :size="16" /><span>返回首页</span></router-link>
      <ThemeToggle />
    </div>
    <div class="reg-card">
      <div class="reg-head">
        <span class="reg-logo">
          <img v-if="siteConfig.logo" :src="siteConfig.logo" alt="" class="reg-logo-img" />
          <Icon v-else name="shield" :size="24" />
        </span>
        <h1 class="reg-title">创建账号</h1>
        <p class="reg-sub">注册即刻开始使用</p>
      </div>
      <form class="reg-form" @submit.prevent="onRegister">
        <label class="reg-field">
          <span>邮箱</span>
          <Input v-model="email" type="email" placeholder="name@example.com" :disabled="loading" />
          <!-- 邮箱域名不在白名单等错误：常驻红字，不用 toast（toast 几秒就消失，用户看不到为什么发不出去） -->
          <span v-if="emailError" class="reg-field-error">{{ emailError }}</span>
        </label>
        <label class="reg-field"><span>密码</span><Input v-model="password" type="password" autocomplete="new-password" placeholder="至少 6 位" :disabled="loading" /></label>
        <label class="reg-field"><span>确认密码</span><Input v-model="confirmPassword" type="password" autocomplete="new-password" placeholder="再次输入密码" :disabled="loading" /></label>
        <!-- 图形码模式：配了人机验证就整块换成人机验证，不叠两层 -->
        <label v-if="!useEmailVerify" class="reg-field">
          <span>{{ captchaProvider ? '人机验证' : '验证码' }}</span>
          <CaptchaWidget
            v-if="captchaProvider"
            ref="captchaRef"
            v-model="captchaToken"
            :provider="captchaProvider"
            :fallback="captchaFallback"
            :turnstile-site-key="siteConfig.turnstileSiteKey"
            :cap-endpoint="siteConfig.capEndpoint"
            :cap-site-key="siteConfig.capSiteKey"
          />
          <div v-else class="reg-captcha-row">
            <Input v-model="captcha" placeholder="输入验证码" :disabled="loading" class="reg-captcha-input" />
            <img :src="captchaSrc" class="reg-captcha-img" alt="验证码" @click="refreshCaptcha" />
          </div>
        </label>
        <label v-else class="reg-field">
          <div class="reg-field-head">
            <span>邮箱验证码</span>
            <span class="reg-field-tip">收不到邮箱？检查垃圾箱</span>
          </div>
          <!-- 发信前必须先过人机验证 -->
          <CaptchaWidget
            v-if="sendCodeProvider"
            ref="captchaRef"
            v-model="captchaToken"
            :provider="sendCodeProvider"
            :fallback="captchaFallback"
            :turnstile-site-key="siteConfig.turnstileSiteKey"
            :cap-endpoint="siteConfig.capEndpoint"
            :cap-site-key="siteConfig.capSiteKey"
          />
          <div class="reg-captcha-row">
            <Input v-model="emailCode" placeholder="输入邮箱验证码" :disabled="loading" class="reg-captcha-input" />
            <button type="button" class="reg-send-code-btn" :disabled="loading || emailCodeSending || emailCodeCountdown > 0 || sendPending" @click="sendEmailCode">
              {{ emailCodeCountdown > 0 ? '重新获取' : (emailCodeSent ? '重新发送' : '发送验证码') }}
            </button>
          </div>
        </label>
        <button type="submit" class="reg-btn" :disabled="loading || submitPending">
          <span v-if="loading" class="reg-btn-spinner"></span><span v-else>{{ submitPending ? '验证中…' : '注册' }}</span>
        </button>
        <div class="reg-links"><router-link class="reg-link" to="/login">已有账号？去登录</router-link></div>
      </form>
    </div>
  </div>
</template>

<style scoped src="@/assets/styles/pages/user/Register.css"></style>
