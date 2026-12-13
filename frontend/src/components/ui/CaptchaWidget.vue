<script setup>
/**
 * 人机验证 widget 统一入口，按 provider 渲染不同实现。
 *
 * 支持三种：
 *   turnstile  Cloudflare Turnstile（iframe + JS API）
 *   altcha     ALTCHA 自建 PoW（Web Component，challenge 由本服务下发）
 *   cap        Cap 自建 PoW（Web Component，直连 cap_endpoint）
 *
 * 统一契约：
 *   进来  provider / 各 provider 的公开配置
 *   出去  v-model = 提交给后端的 payload（turnstile token / altcha payload / cap token）
 *         @error  = 加载或校验失败，调用方据此降级到图形码
 *
 * 为什么统一成一个组件：三种 widget 的「拿到什么、什么时候算过」完全一样，
 * 拆成三个组件会让登录页/注册页各写一遍分支。
 */
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useThemeStore } from '@/stores/theme'

const props = defineProps({
  provider: { type: String, default: '' },
  /** 备用服务商：主服务商加载失败时自动切到它 */
  fallback: { type: String, default: '' },
  turnstileSiteKey: { type: String, default: '' },
  capEndpoint: { type: String, default: '' },
  capSiteKey: { type: String, default: '' },
  modelValue: { type: String, default: '' },
})

const emit = defineEmits(['update:modelValue', 'error', 'verified'])

const theme = useThemeStore()

// ALTCHA v3（PBKDF2）：界面文案由官方 i18n 文件提供（zh-cn），
// 不再用旧的 strings 属性——v3 不认它。
// Cap widget 自己会在 endpoint 后面拼 /challenge 和 /redeem，得补齐结尾斜杠
const capEndpointFull = computed(() => {
  const e = props.capEndpoint
  if (!e) return ''
  return e.endsWith('/') ? e : `${e}/`
})

const activeProvider = ref(props.provider)
// 主服务商挂过一次就不再重试，避免每次重渲染都卡几秒
const primaryFailed = ref(false)
// 切换/失败时给一行说明，避免用户看到框突然变成另一个却不知道为什么
const note = ref('')
const container = ref(null)
const widgetEl = ref(null)
let turnstileWidgetId = null
let turnstileScriptPromise = null

/**
 * 给加载 Promise 加超时。
 * 墙内访问 Cloudflare 的典型表现是请求挂住而不是立刻报错，
 * 不设上限会一直停在空白状态，用户以为页面坏了。
 */
function withTimeout(promise, ms, label) {
  return Promise.race([
    promise,
    new Promise((_, reject) => setTimeout(() => reject(new Error(`${label} 超时`)), ms)),
  ])
}

/** Turnstile：脚本全局只加载一次。 */
function loadTurnstileScript() {
  if (window.turnstile) return Promise.resolve(window.turnstile)
  if (turnstileScriptPromise) return turnstileScriptPromise
  turnstileScriptPromise = new Promise((resolve, reject) => {
    const src = 'https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit'
    const existing = document.querySelector(`script[src="${src}"]`)
    if (existing) {
      existing.addEventListener('load', () => resolve(window.turnstile))
      existing.addEventListener('error', () => reject(new Error('turnstile script failed')))
      return
    }
    const s = document.createElement('script')
    s.src = src
    s.async = true
    s.defer = true
    s.onload = () => resolve(window.turnstile)
    s.onerror = () => reject(new Error('turnstile script failed'))
    document.head.appendChild(s)
  })
  return turnstileScriptPromise
}

async function mountTurnstile() {
  if (!props.turnstileSiteKey) {
    fail('turnstile 缺少 site key')
    return
  }
  try {
    await withTimeout(loadTurnstileScript(), 8000, 'turnstile 脚本')
  } catch (e) {
    // 加载不出来或超时（国内网络最常见）：切备用
    fail('turnstile 脚本加载失败')
    return
  }
  if (!container.value) return
  turnstileWidgetId = window.turnstile.render(container.value, {
    sitekey: props.turnstileSiteKey,
    theme: theme.isDark ? 'dark' : 'light',
    size: 'flexible',
    callback: (token) => emit('update:modelValue', token),
    'expired-callback': () => emit('update:modelValue', ''),
    'error-callback': (code) => {
      // CF 报错（site key 不匹配域名、网络异常等）时原来只往外抛事件，
      // 但调用方没接，结果就是框里一直显示错误、永远不切备用。
      emit('update:modelValue', '')
      fail(`turnstile 渲染失败 ${code || ''}`.trim())
    },
  })
}

// ALTCHA 已拿到的 payload，只在这里记一份：props.modelValue 要等父组件重渲染才更新，
// 同一个 tick 里读它还是旧值，用它做「要不要补验」的判断会重复验证。
let altchaPayload = ''
// 已经挂过 statechange 的元素。元素被 v-if 重建后身份会变，据此决定是否重挂。
let altchaBoundEl = null

/**
 * ALTCHA 状态回调。只认「已验证」和「出错」，其余状态（unverified / verifying / expired）
 * 一律把 token 清空 —— 留着旧 payload 提交上去会被后端判过期/重放。
 */
function onAltchaState(ev) {
  const detail = ev.detail || {}
  if (detail.state === 'verified' && detail.payload) {
    altchaPayload = detail.payload
    emit('update:modelValue', detail.payload)
    emit('verified')
    return
  }
  altchaPayload = ''
  emit('update:modelValue', '')
  if (detail.state === 'error') {
    emit('error', { provider: 'altcha', reason: 'verify-error' })
  }
}

/** ALTCHA v3：官方 Web Component（PBKDF2），challenge 从本服务拉。 */
async function mountAltcha() {
  await nextTick()
  if (!widgetEl.value) return
  // 监听必须抢在脚本加载之前挂上。时序：/vendor/altcha.js 一执行就 customElements.define，
  // 页面里的 <altcha-widget> 当场升级，auto=onload 在 10ms 后开始验，验完只派发一次
  // statechange（状态没再变化就不重发）。
  // 原实现把 addEventListener 放在「脚本 + 中文 i18n」两个 await 之后：i18n 是独立的一次
  // 网络请求，慢一个 RTT（首访、弱网、跨境）就会让验证先跑完 —— 事件在没人监听时发完，
  // token 永远空着，界面表现为「widget 自己显示已验证，按钮却卡在『验证中…』」，
  // 刷新一次（两个 vendor 脚本进缓存，i18n 那趟塌成 0ms）才恢复正常。
  if (altchaBoundEl !== widgetEl.value) {
    widgetEl.value.addEventListener('statechange', onAltchaState)
    altchaBoundEl = widgetEl.value
  }
  // 脚本随面板一起分发（public/vendor/altcha.js → 打进二进制），
  // 不从 CDN 拉：国内访问 jsdelivr 经常连不上，一挂整个验证就没了，
  // 而这套方案的全部意义就是「不依赖第三方」。
  await loadWebComponent(
    '/vendor/altcha.js',
    'altcha-widget',
    () => fail('altcha 脚本加载失败'),
    8000,
  )
  // 中文文案：v3 用独立的 i18n 文件注册到 globalThis.$altcha.i18n，
  // 模板上 language="zh-cn" 才会生效。加载失败不影响验证本身（退回英文）。
  await loadScriptOnce('/vendor/altcha-zh-cn.js').catch(() => {})
  await nextTick()
  if (!widgetEl.value) return
  // 兜底：重新挂载（切主题、provider 变更后又切回）时元素可能已经是 verified，
  // 而 teardown 已经把 token 清空，statechange 只在状态「变化」时派发，不会再补一次。
  // 不主动 verify 就会稳定卡成「已验证 + 验证中…」。
  if (!altchaPayload && widgetEl.value.getState?.() === 'verified') {
    widgetEl.value.verify?.()
  }
}

/** 普通脚本加载一次（用于 i18n 这类不注册自定义元素的文件）。 */
function loadScriptOnce(src) {
  if (document.querySelector(`script[src="${src}"]`)) return Promise.resolve()
  return new Promise((resolve, reject) => {
    const s = document.createElement('script')
    s.src = src
    s.async = true
    s.onload = () => resolve()
    s.onerror = () => reject(new Error(`${src} 加载失败`))
    document.head.appendChild(s)
  })
}

/** Cap：官方 Web Component，直连用户部署的 Cap 服务。 */
async function mountCap() {
  if (!props.capEndpoint) {
    fail('cap 缺少服务地址')
    return
  }
  // 脚本与 wasm / pako 都由面板自身分发（public/vendor/ → 打进二进制）。
  // Cap 默认会去 jsdelivr 取 cap_wasm_bg.wasm / hashwx.wasm / pako_inflate.min.js，
  // 国内访问经常连不上；在加载前把三个地址指到同源，才能整套离线自洽。
  // 这三个变量 cap.min.js 是在用到时才读的，提前设置即可生效。
  window.CAP_CUSTOM_WASM_URL = '/vendor/cap_wasm_bg.wasm'
  window.CAP_CUSTOM_HASHWX_URL = '/vendor/hashwx.wasm'
  window.CAP_PAKO_URL = '/vendor/pako_inflate.min.js'
  await loadWebComponent(
    '/vendor/cap.min.js',
    'cap-widget',
    () => fail('cap 脚本加载失败'),
    8000,
  )
  await nextTick()
  if (!widgetEl.value) return
  widgetEl.value.addEventListener('solve', (ev) => {
    const token = (ev.detail || {}).token
    if (token) {
      emit('update:modelValue', token)
      emit('verified')
    }
  })
  widgetEl.value.addEventListener('error', () => {
    emit('update:modelValue', '')
    emit('error', { provider: 'cap', reason: 'widget-error' })
  })
}

/** 通用：按自定义元素名加载脚本，等它 define 完再继续。 */
function loadWebComponent(src, elementName, onFail, timeoutMs = 8000) {
  if (window.customElements?.get(elementName)) return Promise.resolve()
  return new Promise((resolve) => {
    // 只结算一次的守卫：成功/失败/超时谁先到算谁。
    // 必须真的把定时器清掉——之前漏了这一步，组件其实早就注册成功了，
    // 8 秒后那个超时定时器照样开火，界面上就是「先显示验证成功，过一会又变成加载失败」。
    let settled = false
    let giveUp = null
    const finish = (ok) => {
      if (settled) return
      settled = true
      if (giveUp) clearTimeout(giveUp)
      if (ok) resolve()
      else onFail()
    }

    giveUp = setTimeout(() => finish(false), timeoutMs)

    const waitRegistered = () => {
      // 脚本 onload 不代表组件已注册，等 customElements.define 完成再算成功
      if (window.customElements?.get(elementName)) {
        finish(true)
        return
      }
      let tries = 0
      const timer = setInterval(() => {
        if (window.customElements?.get(elementName)) {
          clearInterval(timer)
          finish(true)
        } else if (++tries > 40) {
          clearInterval(timer)
          finish(false)
        }
      }, 50)
    }

    const existing = document.querySelector(`script[src="${src}"]`)
    if (existing) {
      waitRegistered()
      return
    }

    const s = document.createElement('script')
    s.src = src
    s.type = 'module'
    s.onload = waitRegistered
    s.onerror = () => finish(false)
    document.head.appendChild(s)
  })
}

function fail(reason) {
  // 主服务商失败 → 有备用就切过去，并说明一句，避免用户以为界面自己乱跳
  if (activeProvider.value === props.provider && approachFallback()) {
    note.value = '已自动切换验证方式'
    return
  }
  // 备用也没有/也失败：整个框收起来，给一句可操作的提示
  activeProvider.value = ''
  note.value = '验证加载失败，请刷新页面重试'
  emit('error', { provider: props.provider, reason })
}

/**
 * 切到备用服务商。返回 false 表示没有可用的备用。
 *
 * 注意：改完 activeProvider 必须重新 mount 一次——模板的 v-if 只会渲染出元素，
 * 脚本加载和事件绑定都在 mountXxx() 里，不调等于挂了个空壳。
 */
function approachFallback() {
  if (!props.fallback || primaryFailed.value) return false
  primaryFailed.value = true
  activeProvider.value = props.fallback
  emit('update:modelValue', '')
  // 等 Vue 把备用元素渲染出来再挂载
  void nextTick(() => mountCurrent())
  return true
}

function teardown() {
  if (window.turnstile && turnstileWidgetId !== null) {
    window.turnstile.remove(turnstileWidgetId)
    turnstileWidgetId = null
  }
  altchaPayload = ''
  emit('update:modelValue', '')
}

async function mount() {
  teardown()
  note.value = ''
  primaryFailed.value = false
  activeProvider.value = props.provider
  await nextTick()
  await mountCurrent()
}

/** 挂载当前 activeProvider 对应的 widget（不重置失败标记）。 */
async function mountCurrent() {
  const cur = activeProvider.value
  if (!cur) return
  if (cur === 'turnstile') await mountTurnstile()
  else if (cur === 'altcha') await mountAltcha()
  else if (cur === 'cap') await mountCap()
  else fail('未知的验证服务商')
}

/** 提交失败后调用：token 已消耗，必须换新的。 */
function reset() {
  altchaPayload = ''
  emit('update:modelValue', '')
  if (activeProvider.value === 'turnstile' && window.turnstile && turnstileWidgetId !== null) {
    window.turnstile.reset(turnstileWidgetId)
  } else if (widgetEl.value) {
    if (typeof widgetEl.value.reset === 'function') widgetEl.value.reset()
    // 自建 widget 的 reset() 只回到「我不是机器人」的待验证态，不会自己重算，
    // 不补这一步用户就得手动点一下，看着像卡住了。实测 verify() 后 1.5 秒出新 payload。
    if (typeof widgetEl.value.verify === 'function') widgetEl.value.verify()
  }
}

onMounted(mount)
watch(() => props.provider, mount)
watch(
  () => theme.isDark,
  () => mount(),
)
onBeforeUnmount(teardown)

defineExpose({ reset, activeProvider })
</script>

<template>
  <div class="ch-captcha">
    <div v-show="activeProvider === 'turnstile'" ref="container" class="ch-captcha-turnstile" />
    <!--
      属性必须直接写在元素上，不能等挂载后再 setAttribute：
      auto=onload 只被读一次，错过时机就永远要手点。
    -->
    <altcha-widget
      v-if="activeProvider === 'altcha'"
      ref="widgetEl"
      class="ch-captcha-el"
      challenge="/api/captcha/altcha-challenge"
      auto="onload"
      language="zh-cn"
      :theme="theme.isDark ? 'dark' : 'light'"
    />
    <cap-widget
      v-if="activeProvider === 'cap'"
      ref="widgetEl"
      class="ch-captcha-el"
      :data-cap-api-endpoint="capEndpointFull"
      :data-cap-site-key="props.capSiteKey || null"
    />
    <p v-if="note" class="ch-captcha-note">{{ note }}</p>
  </div>
</template>

<style scoped>
/* 三个服务商的框统一成「和输入框同宽、共用同一条左边线」：
   它本质是表单里的一个字段，不是独立的装饰块。 */
.ch-captcha {
  width: 100%;
  max-width: 100%;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.ch-captcha-note {
  margin: 0;
  font-size: var(--text-xs);
  color: var(--text-muted);
  line-height: 1.5;
}

/*
  Turnstile：CF 的 flexible 模式是「撑满父容器」，父容器宽度不确定它就塌回 300px。
  这里是 flex item，不给显式宽度会被内容反向决定，所以必须写死 100%。
*/
.ch-captcha-turnstile {
  width: 100%;
  max-width: 100%;
  min-height: 65px;
}

.ch-captcha-el {
  display: block;
  width: 100%;
  /* ALTCHA 3.x 是 Web Component（shadow DOM），:deep() 穿不进去。
     它内部用 --altcha-max-width 控制宽度上限（默认 320px），而 CSS 变量
     能穿透 shadow DOM —— 放开成 100% 后才会和上面的输入框同宽。 */
  --altcha-max-width: 100%;
}

/*
  两个自建 widget 的根节点都带自己的宽度上限（ALTCHA 是 max-width: 260px），
  只拉外层没用，边框会停在那个宽度。直接子元素一并放开。
  Cap 暂时没法实测（没部署服务），用 > div 兜底，接的时候按同样思路核一遍。
*/
.ch-captcha-el :deep(.altcha),
.ch-captcha-el :deep(> div) {
  width: 100%;
  max-width: none;
}
</style>
