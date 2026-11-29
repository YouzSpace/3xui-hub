import { nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'

/**
 * 侧栏「滑动选中块」。
 *
 * 选中态不是每个菜单项各自画一块背景，而是一个绝对定位的色块
 * 在菜单列表里滑动到当前项的位置。切换菜单时色块从旧位置滑过去（0.24s），
 * 首次进入和窗口尺寸变化时直接定位、不播动画。
 *
 * 用法：
 *   const { listRef, pill, indicatorState } = useNavPill()
 *   <nav :data-indicator="indicatorState">
 *     <div ref="listRef" class="al-nav-list">
 *       <span v-if="pill" class="al-nav-pill" :style="{ height: pill.h + 'px', transform: `translateY(${pill.y}px)` }" />
 *       ...菜单项...
 *
 * 约定：菜单项必须是 router-link（Vue Router 会给当前项加 aria-current="page"）。
 */
export function useNavPill() {
  const route = useRoute()
  const listRef = ref(null)
  const pill = ref(null)
  const moving = ref(false)
  const ready = ref(false)

  let observer = null

  function place() {
    const list = listRef.value
    if (!list) return
    const active = list.querySelector('[aria-current="page"]')
    if (!active) {
      pill.value = null
      return
    }
    const listRect = list.getBoundingClientRect()
    const activeRect = active.getBoundingClientRect()
    pill.value = {
      y: Math.round(activeRect.top - listRect.top),
      h: Math.round(activeRect.height),
    }
    ready.value = true
  }

  // 直接量，不套 requestAnimationFrame：
  // rAF 在后台标签页会被节流甚至完全不执行，色块就永远停在旧位置。
  // 这里的计算只是两次 getBoundingClientRect，很便宜。
  function schedulePlace() {
    place()
  }

  // 路由变化：先标记「正在移动」让色块播动画，DOM 更新后再量新位置。
  // 不重新量的话色块永远停在首次定位的地方（实测就是这样）。
  watch(
    () => route.path,
    async () => {
      if (ready.value) moving.value = true
      await nextTick()
      schedulePlace()
    },
    { flush: 'pre' },
  )


  onMounted(() => {
    // 首帧定位：useLayoutEffect 的等价物 —— 同步算一次，避免闪一下未定位状态
    place()
    observer = new ResizeObserver(schedulePlace)
    if (listRef.value) observer.observe(listRef.value)
    window.addEventListener('resize', schedulePlace)
  })

  onBeforeUnmount(() => {
    observer?.disconnect()
    observer = null
    window.removeEventListener('resize', schedulePlace)
  })

  // 展开/收起侧栏、菜单项数量变化后重新定位
  watch(
    () => listRef.value,
    (el) => {
      if (!el || !observer) return
      observer.disconnect()
      observer.observe(el)
      schedulePlace()
    },
  )

  // 'ready' = 已定位但不播动画（首次/重排），'moving' = 路由切换，播动画
  const indicatorState = () => {
    if (!pill.value) return undefined
    return moving.value ? 'moving' : 'ready'
  }

  return { listRef, pill, indicatorState, place: schedulePlace, ready }
}
