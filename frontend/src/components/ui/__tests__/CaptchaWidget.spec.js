import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { createPinia, setActivePinia } from 'pinia'
import CaptchaWidget from '@/components/ui/CaptchaWidget.vue'
import { useThemeStore } from '@/stores/theme'

/**
 * 回归目标：ALTCHA 的 statechange 事件不能丢。
 *
 * 真实时序：/vendor/altcha.js 一执行就 customElements.define，页面里的 <altcha-widget>
 * 当场升级；auto=onload 在 10ms 后开始验证，验完只派发一次 statechange（状态不变不重发）。
 * 所以 addEventListener 必须早于「脚本加载完成」。
 *
 * 原实现的监听挂在「脚本 + 中文 i18n」两个 await 之后，i18n 是独立的一次网络请求，
 * 慢一个 RTT 就会让验证先跑完 → 事件没人接 → token 永远空 → 按钮卡在「验证中…」，
 * 而 widget 自己已经显示「已验证」。刷新一次（脚本进缓存）才恢复。
 */

/** 记录每次 verify() 调用，用来断言「重挂载时补验」 */
let verifyCalls = 0

class FakeAltcha extends HTMLElement {
  constructor() {
    super()
    this.state = 'unverified'
    this.payload = null
  }
  reset() {
    this.state = 'unverified'
    this.payload = null
  }
  verify() {
    verifyCalls += 1
  }
  getState() {
    return this.state
  }
}

/** 模拟脚本执行：define 自定义元素后触发 onload */
function stubScriptLoading() {
  const origAppend = document.head.appendChild.bind(document.head)
  vi.spyOn(document.head, 'appendChild').mockImplementation((node) => {
    if (node.tagName === 'SCRIPT') {
      if (String(node.src).includes('altcha.js') && !window.customElements.get('altcha-widget')) {
        window.customElements.define('altcha-widget', FakeAltcha)
      }
      queueMicrotask(() => node.onload?.())
      return node
    }
    return origAppend(node)
  })
}

/** 等脚本/渲染的微任务与宏任务都排完 */
const flush = () => new Promise((r) => setTimeout(r, 0))

function dispatchState(el, state, payload) {
  el.dispatchEvent(new CustomEvent('statechange', { detail: { state, payload } }))
}

beforeEach(() => {
  setActivePinia(createPinia())
  localStorage.clear()
  verifyCalls = 0
  stubScriptLoading()
})

afterEach(() => {
  vi.restoreAllMocks()
  // 清掉 loadWebComponent 里 8s 的超时定时器，避免用例互相拖尾
  vi.clearAllTimers()
})

describe('CaptchaWidget.vue · ALTCHA 事件时序', () => {
  it('监听先于脚本加载完成：脚本还没跑完就派发 statechange，也必须能收到', async () => {
    const wrapper = mount(CaptchaWidget, {
      props: { provider: 'altcha', modelValue: '' },
    })
    // 只推进 Vue 的渲染，不放行脚本的 onload —— 这正是竞态窗口
    await nextTick()
    await nextTick()

    const el = wrapper.find('altcha-widget').element
    dispatchState(el, 'verified', 'early-payload')
    await nextTick()

    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual(['early-payload'])
    wrapper.unmount()
  })

  it('验证成功回填 v-model 并抛 verified 事件', async () => {
    const wrapper = mount(CaptchaWidget, {
      props: { provider: 'altcha', modelValue: '' },
    })
    await flush()
    const el = wrapper.find('altcha-widget').element

    dispatchState(el, 'verified', 'the-payload')
    await nextTick()

    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual(['the-payload'])
    expect(wrapper.emitted('verified')).toBeTruthy()
    wrapper.unmount()
  })

  it('元素升级（customElements.define）后事件仍然收得到', async () => {
    const wrapper = mount(CaptchaWidget, {
      props: { provider: 'altcha', modelValue: '' },
    })
    await nextTick()
    await nextTick()
    const el = wrapper.find('altcha-widget').element
    // 元素此刻已升级成 FakeAltcha，监听挂在宿主元素上，不该被升级吞掉
    expect(el instanceof FakeAltcha).toBe(true)

    dispatchState(el, 'verified', 'after-upgrade')
    await nextTick()

    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual(['after-upgrade'])
    wrapper.unmount()
  })

  it('非 verified 状态（expired）要清空 token，避免提交过期 payload', async () => {
    const wrapper = mount(CaptchaWidget, {
      props: { provider: 'altcha', modelValue: '' },
    })
    await flush()
    const el = wrapper.find('altcha-widget').element

    dispatchState(el, 'verified', 'fresh')
    await nextTick()
    dispatchState(el, 'expired')
    await nextTick()

    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([''])
    wrapper.unmount()
  })

  it('重新挂载时元素已是 verified 且 token 被清空，要主动 verify 补回 payload', async () => {
    const wrapper = mount(CaptchaWidget, {
      props: { provider: 'altcha', modelValue: '' },
    })
    await flush()
    const el = wrapper.find('altcha-widget').element

    dispatchState(el, 'verified', 'p1')
    await nextTick()
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual(['p1'])

    // 模拟「切主题 → mount() → teardown 清空 token」：元素状态仍是 verified，
    // statechange 不会再派发，不补 verify 就永久卡在「验证中…」。
    el.state = 'verified'
    const theme = useThemeStore()
    theme.toggle()
    await flush()
    await flush()

    expect(verifyCalls).toBeGreaterThan(0)
    wrapper.unmount()
  })
})
