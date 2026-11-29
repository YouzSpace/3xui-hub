<script setup>
/**
 * 人机验证配置。独立成一个 tab 而不是塞在邮件设置里：
 * 后面还要接 hCaptcha / reCAPTCHA / 自建滑块，那些 key 跟 SMTP 无关。
 *
 * 目前只实现 Cloudflare Turnstile。provider 留空 = 不启用，登录/注册完全不受影响。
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
]

const form = ref({
  captcha_provider: '',
  turnstile_site_key: '',
  turnstile_secret: '',
})
const loading = ref(false)
const saving = ref(false)
// secret 回显的是解密后的明文；留空提交表示「不改」，避免改个 site key 把 secret 清掉
const secretTouched = ref(false)

const enabled = computed(() => form.value.captcha_provider === 'turnstile')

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
  if (enabled.value) {
    if (!form.value.turnstile_site_key.trim()) {
      toast.error('启用 Turnstile 需要填 Site Key')
      return
    }
    if (!form.value.turnstile_secret.trim()) {
      toast.error('启用 Turnstile 需要填 Secret Key')
      return
    }
  }
  saving.value = true
  try {
    await adminApi.saveCaptcha({
      captcha_provider: form.value.captcha_provider,
      turnstile_site_key: form.value.turnstile_site_key.trim(),
      // 没动过就传空串，后端会保留原值
      turnstile_secret: secretTouched.value ? form.value.turnstile_secret.trim() : '',
    })
    toast.success('已保存')
    secretTouched.value = false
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
        <span class="cap-hint">{{ enabled ? '已启用' : '未启用' }}</span>
      </div>
      <p class="cap-tip">
        <Badge variant="info">说明</Badge>
        不启用时登录和注册完全不受影响，适合还没准备好 key 的部署。
      </p>

      <template v-if="enabled">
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
            @input="secretTouched = true"
          />
          <p class="cap-hint">保密，只在服务端校验 token 时使用，加密存库。</p>
        </div>
        <p class="cap-tip">
          <Badge variant="warning">测试</Badge>
          想先跑通链路可以用 CF 官方测试密钥（永远通过）：Site Key
          <code>1x00000000000000000000AA</code>，Secret Key
          <code>1x0000000000000000000000000000000AA</code>。上线前记得换成正式 key。
        </p>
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
.cap-field {
  margin-top: var(--space-4);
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
