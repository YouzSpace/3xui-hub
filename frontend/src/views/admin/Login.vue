<script setup>
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import Card from '@/components/ui/Card.vue'
import Input from '@/components/ui/Input.vue'
import Button from '@/components/ui/Button.vue'
import Icon from '@/components/ui/Icon.vue'
import CaptchaWidget from '@/components/ui/CaptchaWidget.vue'
import { useAdminStore } from '@/stores/admin'
import { adminApi } from '@/api/admin'
import { adminUrl } from '@/utils/adminPath'
import { useSiteConfigStore } from '@/stores/siteConfig'
import { useToast } from '@/components/ui/Toast.vue'

const admin = useAdminStore()
const siteConfig = useSiteConfigStore()
const router = useRouter()
const toast = useToast()

const username = ref('')
const password = ref('')
const otp = ref('')
const needOtp = ref(false)
const loading = ref(false)

// 人机验证：登录页未鉴权，配置走 /admin-api/login-config（只回开关 + site_key）
// 人机验证：provider 由 login-config 下发，没配就不渲染
const captchaToken = ref('')
const captchaRef = ref(null)
const captchaProvider = ref('')
const captchaFallback = ref('')
const turnstileSiteKey = ref('')
const capEndpoint = ref('')
const capSiteKey = ref('')

// 人机验证还在算（ALTCHA 默认 1~4 秒），这期间点登录只会弹「请先完成人机验证」，
// 看起来像故障。直接禁用按钮并改文案，算完自动恢复。
const captchaPending = computed(() => !!captchaProvider.value && !captchaToken.value)

onMounted(async () => {
  try {
    const cfg = await adminApi.loginConfig()
    if (cfg) {
      captchaProvider.value = cfg.provider || ''
      captchaFallback.value = cfg.fallback || ''
      turnstileSiteKey.value = cfg.turnstile_site_key || ''
      capEndpoint.value = cfg.cap_endpoint || ''
      capSiteKey.value = cfg.cap_site_key || ''
      // 站点开了谷歌 2FA：首屏直接展示验证码框，一次填完一次提交。
      // 不再「先提交一次被拒→框才出现→再提交」的两步走（那会校验两次，很麻烦）。
      if (cfg.otp_required) needOtp.value = true
    }
  } catch (e) {
    // 读不到就当没开，不影响登录
  }
})

const onSubmit = async () => {
  if (captchaProvider.value && !captchaToken.value) {
    toast.error('请先完成人机验证')
    return
  }
  loading.value = true
  try {
    const data = await admin.login(username.value.trim(), password.value, otp.value.trim(), captchaToken.value)
    if (data?.admin?.must_change_password) {
      // 默认口令/首次登录：后端只放行设置与改密，先带管理员去改密。
      toast.info('首次登录请先修改管理员密码')
      router.push({ name: 'admin-system', query: { section: 'admin' } })
    } else {
      toast.success('登录成功')
      router.push(adminUrl(''))
    }
  } catch (e) {
    if (e.message && e.message.includes('验证码')) {
      needOtp.value = true
    }
    toast.error(e.message || '登录失败')
    // payload 是一次性的（后端验过就作废）：失败后必须换新的。
    // 这里原来写的是 turnstileRef 且只在有 turnstileSiteKey 时触发，
    // 换成多服务商后就漏了 ALTCHA，表现是「输错密码一次，之后每次都说请先完成人机验证」。
    if (captchaProvider.value) captchaRef.value?.reset()
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <div class="al-login">
    <div class="login-bg">
      <div class="login-bg-circle login-bg-circle--1"></div>
      <div class="login-bg-circle login-bg-circle--2"></div>
    </div>

    <Card>
      <div class="al-login-head">
        <span class="al-login-logo">
          <img v-if="siteConfig.logo" :src="siteConfig.logo" alt="logo" class="al-login-logo-img" />
          <Icon v-else name="shield" :size="24" />
        </span>
        <h1 class="al-login-title">{{ siteConfig.title }} Admin</h1>
      </div>
      <form class="al-login-form" @submit.prevent="onSubmit">
        <label class="al-label">用户名</label>
        <Input v-model="username" placeholder="admin" :disabled="loading" />
        <label class="al-label">密码</label>
        <Input v-model="password" type="password" autocomplete="current-password" placeholder="••••••" :disabled="loading" />
        <template v-if="needOtp">
          <label class="al-label">谷歌验证码</label>
          <Input v-model="otp" mono placeholder="6位动态验证码" maxlength="6" :disabled="loading" />
        </template>
        <!-- 人机验证：后台配了才渲染，没配完全不出现 -->
        <template v-if="captchaProvider">
          <label class="al-label">人机验证</label>
          <CaptchaWidget
            ref="captchaRef"
            v-model="captchaToken"
            :provider="captchaProvider"
            :fallback="captchaFallback"
            :turnstile-site-key="turnstileSiteKey"
            :cap-endpoint="capEndpoint"
            :cap-site-key="capSiteKey"
          />
        </template>
        <Button
          type="submit"
          variant="primary"
          :loading="loading"
          :disabled="captchaPending"
          class="al-login-btn"
        >
          {{ captchaPending ? '验证中…' : '登录' }}
        </Button>
      </form>
    </Card>
  </div>
</template>

<style scoped src="@/assets/styles/pages/admin/Login.css"></style>
