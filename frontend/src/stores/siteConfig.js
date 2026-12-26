import { defineStore } from 'pinia'
import { ref, computed } from 'vue'
import { userApi } from '@/api/user'

export const useSiteConfigStore = defineStore('siteConfig', () => {
  const config = ref({
    site_title: '',
    site_subtitle: '',
    site_description: '',
    site_keywords: '',
    site_logo: '',
    site_favicon: '',
    register_email_verify: false,
    announcement: '',
    feedback_link: '',
    feedback_links: '',
    // 订阅对外地址：空串 = 未配置，订阅链接回退 location.origin（老行为不变）。
    // 面板挂到前置机/CF 后面时填这里，前端三处拼地址统一读它（composables/subPublicUrl.js）。
    sub_public_url: '',
  })
  const loaded = ref(false)

  const title = computed(() => config.value.site_title || 'ControlHub')
  const subtitle = computed(() => config.value.site_subtitle || '')
  const description = computed(() => config.value.site_description || '')
  const keywords = computed(() => config.value.site_keywords || '')
  const logo = computed(() => config.value.site_logo || '')
  const favicon = computed(() => config.value.site_favicon || '')
  const registerEmailVerify = computed(() => config.value.register_email_verify === true || config.value.register_email_verify === '1' || config.value.register_email_verify === 1)
  // 人机验证：provider 是服务商标识（turnstile / altcha / cap），没配就是空。
  // secret 只在服务端，前端永远拿不到；这里是渲染 widget 用的公开值。
  const captchaProvider = computed(() => String(config.value.captcha_provider || ''))
  const captchaFallback = computed(() => String(config.value.captcha_fallback || ''))
  const turnstileEnabled = computed(() => captchaProvider.value === 'turnstile')
  const turnstileSiteKey = computed(() => (turnstileEnabled.value ? String(config.value.turnstile_site_key || '') : ''))
  const capEndpoint = computed(() => (captchaProvider.value === 'cap' ? String(config.value.cap_endpoint || '') : ''))
  const capSiteKey = computed(() => (captchaProvider.value === 'cap' ? String(config.value.cap_site_key || '') : ''))

  // 入口开关：每个入口单独决定要不要拦。后端没下发（老接口 / 配置缺省）一律按关闭处理，
  // 与后端「空值 = 关闭」同一口径，避免前端渲染出后端根本不会校验的 widget。
  const captchaScope = (key) => computed(() => String(config.value[key] || '') === '1')
  const registerCaptcha = captchaScope('captcha_on_register')
  const sendCodeCaptcha = captchaScope('captcha_on_send_code')
  const emailLoginCaptcha = captchaScope('captcha_on_user_email_login')
  const tokenLoginCaptcha = captchaScope('captcha_on_user_token_login')
  const forgotCaptcha = captchaScope('captcha_on_forgot_password')

  // applySeo 把站点配置写进 <title> / meta description / keywords / og。
  // index.html 里有静态兜底（爬虫不执行 JS 时读到的是那份），这里用后台配置覆盖。
  function applySeo() {
    const c = config.value
    const fullTitle = c.site_title
      ? (c.site_subtitle ? `${c.site_title} - ${c.site_subtitle}` : c.site_title)
      : ''
    if (fullTitle) document.title = fullTitle

    const setMeta = (attr, key, val) => {
      if (!val) return
      let el = document.head.querySelector(`meta[${attr}="${key}"]`)
      if (!el) {
        el = document.createElement('meta')
        el.setAttribute(attr, key)
        document.head.appendChild(el)
      }
      el.setAttribute('content', val)
    }
    setMeta('name', 'description', c.site_description)
    setMeta('name', 'keywords', c.site_keywords)
    setMeta('property', 'og:title', fullTitle || c.site_title)
    setMeta('property', 'og:description', c.site_description)
  }

  async function fetch() {
    if (loaded.value) return
    try {
      const res = await userApi.siteConfig()
      if (res) {
        config.value = { ...config.value, ...res }
        applySeo()
        let link = document.querySelector("link[rel~='icon']")
        if (res.site_favicon) {
          if (!link) {
            link = document.createElement('link')
            link.rel = 'icon'
            document.head.appendChild(link)
          }
          link.href = res.site_favicon + (res.site_favicon.includes('?') ? '&' : '?') + '_t=' + Date.now()
        } else if (link) {
          link.remove()
        }
      }
    } catch (e) {
      // 静默失败
    } finally {
      // 只有真拿到数据才置 loaded：失败时留false，允许下次调用重试。
      // 原写法在这里无条件置 true，一旦首屏请求失败，store 会永久停在
      // 初始空值上（自定义首页读不到内容 → 整页空白），且再也不会重试。
      loaded.value = config.value.site_title !== ''
    }
  }

  async function updateConfig(newConfig) {
    config.value = { ...config.value, ...newConfig }
    if (newConfig.site_title !== undefined || newConfig.site_description !== undefined || newConfig.site_keywords !== undefined) {
      applySeo()
    }
    if (newConfig.site_favicon !== undefined) {
      let link = document.querySelector("link[rel~='icon']")
      if (newConfig.site_favicon) {
        if (!link) {
          link = document.createElement('link')
          link.rel = 'icon'
          document.head.appendChild(link)
        }
        link.href = newConfig.site_favicon + (newConfig.site_favicon.includes('?') ? '&' : '?') + '_t=' + Date.now()
      } else if (link) {
        link.remove()
      }
    }
  }

  // loaded 要导出：公开首页（不走 UserLayout）需要在 onMounted 里判断
  // 「配置是否已就位」，否则会读到 store 的初始空值。
  return {
    config, title, subtitle, description, keywords, logo, favicon, registerEmailVerify,
    captchaProvider, captchaFallback, turnstileEnabled, turnstileSiteKey, capEndpoint, capSiteKey,
    registerCaptcha, sendCodeCaptcha, emailLoginCaptcha, tokenLoginCaptcha, forgotCaptcha,
    loaded, fetch, updateConfig,
  }
})
