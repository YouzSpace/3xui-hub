<script setup>
/**
 * 流量详情柱图（最终预览稿交互）：
 * - 30 根柱子固定 42px 间距；初始对齐到最右，结尾补 0~41px 空白让可见区落在整柱边界。
 * - 桌面只显示底部自定义滚动条（黑轨蓝滑块），仅滑块/轨道/滚轮/箭头可滚动，柱图区域禁止拖拽。
 * - 手机隐藏自定义滚动条，使用原生横滑；390px 宽度初始完整显示最新 7 根。
 * - hover 只做视觉加亮，不切换日期；click 或键盘 focus-visible 才切换当日详情。
 */
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  completedAverageBytes,
  formatAxisGB,
  formatGB,
  formatGBUnit,
  niceCeilingGB,
  shortDate,
  toGBAmount,
} from '@/utils/traffic'

const PITCH = 42
const GRID_LINES = [25, 50, 75, 100]

const props = defineProps({
  daily: { type: Array, default: () => [] },
})

const scroller = ref(null)
const track = ref(null)
const thumb = ref(null)
const hasOverflow = ref(false)
const chartPad = ref(0)
const canPrev = ref(false)
const canNext = ref(false)
const thumbWidth = ref(64)
const thumbX = ref(2)
const ariaNow = ref(0)
const selectedDate = ref('')

let drag = null
let resizeObserver = null
let alignToken = 0
let alignRaf = 0

const days = computed(() => (Array.isArray(props.daily) ? props.daily : []))
const todayDate = computed(() => (days.value.length ? days.value[days.value.length - 1].date : ''))
const ceilingGB = computed(() => niceCeilingGB(Math.max(0, ...days.value.map((day) => Number(day?.weighted_bytes || 0)))))
const averageBytes = computed(() => completedAverageBytes(days.value))
const averageBottom = computed(() => clampPercent((toGBAmount(averageBytes.value) / ceilingGB.value) * 100))
const ticks = computed(() => [0, 1, 2, 3, 4].map((index) => ({
  bottom: `${index * 25}%`,
  label: formatAxisGB((ceilingGB.value * index) / 4),
})))
const selectedDay = computed(() => (
  days.value.find((day) => day.date === selectedDate.value)
  || days.value[days.value.length - 1]
  || null
))
const selectedIsToday = computed(() => !!selectedDay.value && selectedDay.value.date === todayDate.value)
const avgLineStyle = computed(() => ({ bottom: `${averageBottom.value}%` }))
const thumbStyle = computed(() => ({
  width: `${thumbWidth.value}px`,
  transform: `translateX(${thumbX.value}px)`,
}))

function clampPercent(value) {
  if (!Number.isFinite(value)) return 0
  return Math.min(100, Math.max(0, value))
}

function barHeight(day) {
  const gb = toGBAmount(day?.weighted_bytes)
  return Math.min(100, Math.max(3, (gb / ceilingGB.value) * 100))
}

function barStyle(day) {
  return { '--h': `${barHeight(day)}%` }
}

function barAria(day) {
  const suffix = day.date === todayDate.value ? '，今天截至当前' : ''
  return `${shortDate(day.date)}，计费流量 ${formatGBUnit(day.weighted_bytes)}${suffix}`
}

function selectDay(day) {
  if (day?.date) selectedDate.value = day.date
}

function onBarFocus(event, day) {
  let visible = false
  try {
    visible = !!event.target?.matches?.(':focus-visible')
  } catch {
    visible = false
  }
  if (visible) selectDay(day)
}

function prefersReducedMotion() {
  try {
    return !!window.matchMedia?.('(prefers-reduced-motion: reduce)')?.matches
  } catch {
    return false
  }
}

function updateScrollbar(el = scroller.value, knownMax) {
  const trackEl = track.value
  if (!el || !trackEl) return
  const trackWidth = trackEl.clientWidth
  if (!trackWidth) return
  const max = knownMax ?? Math.max(0, el.scrollWidth - el.clientWidth)
  const inset = 2
  const innerWidth = Math.max(0, trackWidth - inset * 2)
  const width = Math.max(64, Math.round((innerWidth * el.clientWidth) / Math.max(1, el.scrollWidth)))
  const travel = Math.max(0, innerWidth - width)
  const progress = max > 0 ? Math.min(1, Math.max(0, el.scrollLeft / max)) : 0
  thumbWidth.value = width
  thumbX.value = inset + travel * progress
  ariaNow.value = Math.round(progress * 100)
}

function updateNav() {
  const el = scroller.value
  if (!el) return
  const max = Math.max(0, el.scrollWidth - el.clientWidth)
  canPrev.value = el.scrollLeft > 1
  canNext.value = el.scrollLeft < max - 1
  updateScrollbar(el, max)
}

function measureOverflow() {
  const el = scroller.value
  hasOverflow.value = !!el && el.scrollWidth > el.clientWidth + 4
  updateNav()
}

async function alignLatest() {
  const token = ++alignToken
  chartPad.value = 0
  await nextTick()
  if (token !== alignToken) return
  const el = scroller.value
  if (!el) return
  const baseMax = el.scrollWidth - el.clientWidth
  const remainder = ((baseMax % PITCH) + PITCH) % PITCH
  chartPad.value = remainder ? PITCH - remainder : 0
  await nextTick()
  if (token !== alignToken) return
  measureOverflow()
  if (!hasOverflow.value) return
  el.scrollLeft = el.scrollWidth
  updateNav()
  cancelAnimationFrame(alignRaf)
  alignRaf = requestAnimationFrame(() => {
    if (token !== alignToken || !scroller.value) return
    scroller.value.scrollLeft = scroller.value.scrollWidth
    updateNav()
  })
}

function onScroll() {
  updateNav()
}

function scrollByBars(direction) {
  const el = scroller.value
  if (!el) return
  const max = Math.max(0, el.scrollWidth - el.clientWidth)
  const target = Math.min(max, Math.max(0, el.scrollLeft + direction * PITCH * 6))
  try {
    if (typeof el.scrollBy === 'function') {
      el.scrollBy({ left: direction * PITCH * 6, behavior: prefersReducedMotion() ? 'auto' : 'smooth' })
      return
    }
  } catch {
    /* jsdom / 极老浏览器没有 scrollBy：走直接赋值 */
  }
  el.scrollLeft = target
  updateNav()
}

function onWheel(event) {
  const el = scroller.value
  if (!el) return
  const delta = Math.abs(event.deltaX) > Math.abs(event.deltaY) ? event.deltaX : event.deltaY
  if (!delta) return
  const max = el.scrollWidth - el.clientWidth
  if (max <= 0) return
  const atStart = el.scrollLeft <= 1
  const atEnd = el.scrollLeft >= max - 1
  if ((delta < 0 && atStart) || (delta > 0 && atEnd)) return
  event.preventDefault()
  el.scrollLeft = Math.min(max, Math.max(0, el.scrollLeft + delta))
  updateNav()
}

function onScrollbarKeydown(event) {
  const el = scroller.value
  if (!el) return
  const max = Math.max(0, el.scrollWidth - el.clientWidth)
  switch (event.key) {
    case 'ArrowLeft':
      el.scrollLeft = Math.max(0, el.scrollLeft - PITCH)
      break
    case 'ArrowRight':
      el.scrollLeft = Math.min(max, el.scrollLeft + PITCH)
      break
    case 'Home':
      el.scrollLeft = 0
      break
    case 'End':
      el.scrollLeft = max
      break
    default:
      return
  }
  event.preventDefault()
  updateNav()
}

function onTrackPointerDown(event) {
  if (event.button !== 0 || event.target === thumb.value) return
  const el = scroller.value
  const trackEl = track.value
  const thumbEl = thumb.value
  if (!el || !trackEl || !thumbEl) return
  const rect = trackEl.getBoundingClientRect()
  const innerWidth = Math.max(1, rect.width - 4)
  const travel = Math.max(1, innerWidth - thumbEl.offsetWidth)
  const position = Math.min(travel, Math.max(0, event.clientX - rect.left - 2 - thumbEl.offsetWidth / 2))
  const max = Math.max(0, el.scrollWidth - el.clientWidth)
  el.scrollLeft = (position / travel) * max
  updateNav()
}

function onThumbPointerDown(event) {
  if (event.button !== 0) return
  const el = scroller.value
  if (!el) return
  event.preventDefault()
  event.stopPropagation()
  drag = { pointerId: event.pointerId, startX: event.clientX, startLeft: el.scrollLeft }
  document.body.classList.add('is-td-scrollbar-dragging')
  try {
    thumb.value?.setPointerCapture?.(event.pointerId)
  } catch {
    /* 不支持 pointer capture 时仍可在滑块内拖动 */
  }
}

function onThumbPointerMove(event) {
  if (!drag || event.pointerId !== drag.pointerId) return
  const el = scroller.value
  const trackEl = track.value
  const thumbEl = thumb.value
  if (!el || !trackEl || !thumbEl) return
  const travel = trackEl.clientWidth - thumbEl.offsetWidth - 4
  const max = el.scrollWidth - el.clientWidth
  if (travel <= 0 || max <= 0) return
  const distance = event.clientX - drag.startX
  el.scrollLeft = Math.min(max, Math.max(0, drag.startLeft + (distance / travel) * max))
  updateNav()
}

function finishDrag(event) {
  if (!drag) return
  if (event && event.pointerId !== undefined && event.pointerId !== drag.pointerId) return
  const pointerId = drag.pointerId
  drag = null
  document.body.classList.remove('is-td-scrollbar-dragging')
  try {
    thumb.value?.releasePointerCapture?.(pointerId)
  } catch {
    /* ignore */
  }
}

function onWindowResize() {
  void alignLatest()
}

watch(days, (list) => {
  if (!list.some((day) => day.date === selectedDate.value)) {
    selectedDate.value = list.length ? list[list.length - 1].date : ''
  }
  void alignLatest()
}, { immediate: true, flush: 'post' })

onMounted(() => {
  if (typeof ResizeObserver !== 'undefined' && scroller.value) {
    resizeObserver = new ResizeObserver(() => { void alignLatest() })
    resizeObserver.observe(scroller.value)
  }
  window.addEventListener('resize', onWindowResize)
  void alignLatest()
})

onBeforeUnmount(() => {
  alignToken += 1
  cancelAnimationFrame(alignRaf)
  resizeObserver?.disconnect()
  resizeObserver = null
  window.removeEventListener('resize', onWindowResize)
  finishDrag()
})
</script>

<template>
  <section class="td-chart-section" aria-labelledby="td-daily-title">
    <div class="td-section-head">
      <div>
        <h3 id="td-daily-title">每日用量</h3>
        <div class="td-section-sub td-chart-sub"><span>点柱子看详情</span><span>单位 GB</span></div>
      </div>
      <div class="td-chart-tools">
        <button
          type="button"
          class="td-chart-nav"
          aria-label="查看更早日期"
          :disabled="!canPrev"
          @click="scrollByBars(-1)"
        >
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round"><path d="M14.5 5.5L8 12l6.5 6.5" /></svg>
        </button>
        <button
          type="button"
          class="td-chart-nav"
          aria-label="查看更新日期"
          :disabled="!canNext"
          @click="scrollByBars(1)"
        >
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round"><path d="M9.5 5.5L16 12l-6.5 6.5" /></svg>
        </button>
        <span class="td-unit-chip">单位：GB</span>
      </div>
    </div>

    <div class="td-chart">
    <div class="td-chart-wrap">
      <div class="td-y-axis" aria-hidden="true">
        <span v-for="tick in ticks" :key="tick.bottom" :style="{ bottom: tick.bottom }">{{ tick.label }}</span>
      </div>
      <div
        ref="scroller"
        class="td-chart-scroll"
        tabindex="0"
        :aria-label="`最近 ${days.length} 天每日流量，可左右滑动`"
        @scroll.passive="onScroll"
        @wheel="onWheel"
      >
        <div class="td-chart-inner" :style="{ '--chart-pad': `${chartPad}px` }">
          <div class="td-plot">
            <i v-for="line in GRID_LINES" :key="line" class="td-grid-line" :style="{ bottom: `${line}%` }"></i>
            <i class="td-grid-line td-grid-line--base"></i>
            <i class="td-avg-line" :style="avgLineStyle"></i>
            <div class="td-bars">
              <button
                v-for="(day, index) in days"
                :key="day.date"
                type="button"
                class="td-bar"
                :class="{ 'is-active': selectedDate === day.date, 'is-today': index === days.length - 1 }"
                :style="barStyle(day)"
                :aria-label="barAria(day)"
                :aria-pressed="selectedDate === day.date"
                @click="selectDay(day)"
                @focus="onBarFocus($event, day)"
              >
                <span class="td-bar-value">{{ formatGB(day.weighted_bytes) }}</span>
                <span class="td-bar-fill"></span>
              </button>
            </div>
          </div>
          <div class="td-dates" aria-hidden="true">
            <span
              v-for="(day, index) in days"
              :key="day.date"
              class="td-date"
              :class="{ 'is-active': selectedDate === day.date, 'is-today': index === days.length - 1 }"
            >{{ shortDate(day.date) }}</span>
          </div>
        </div>
      </div>
    </div>

    <div
      class="td-chart-scrollbar"
      role="scrollbar"
      aria-label="横向浏览每日用量"
      aria-orientation="horizontal"
      aria-valuemin="0"
      aria-valuemax="100"
      :aria-valuenow="ariaNow"
      tabindex="0"
      @keydown="onScrollbarKeydown"
    >
      <div ref="track" class="td-chart-scrollbar-track" @pointerdown="onTrackPointerDown">
        <div
          ref="thumb"
          class="td-chart-scrollbar-thumb"
          :style="thumbStyle"
          @pointerdown="onThumbPointerDown"
          @pointermove="onThumbPointerMove"
          @pointerup="finishDrag"
          @pointercancel="finishDrag"
          @lostpointercapture="finishDrag"
        ></div>
      </div>
    </div>

    <p v-if="hasOverflow" class="td-scroll-hint">
      <span class="td-hint-desktop">拖动蓝色滑块，或滚动鼠标滚轮浏览全部 {{ days.length }} 天</span>
      <span class="td-hint-mobile">← 左右滑动查看全部 {{ days.length }} 天 →</span>
    </p>

    <div v-if="selectedDay" class="td-day-detail" aria-live="polite">
      <div class="td-day-detail-main">
        <span class="td-day-detail-date">{{ shortDate(selectedDay.date) }}</span>
        <span v-if="selectedIsToday" class="td-today-tag">今天 · 截至当前</span>
      </div>
      <span class="td-day-detail-total">计费 <b>{{ formatGBUnit(selectedDay.weighted_bytes) }}</b></span>
      <div class="td-day-detail-split">
        <span>上行 <b>{{ formatGBUnit(selectedDay.up_bytes) }}</b></span>
        <span>下行 <b>{{ formatGBUnit(selectedDay.down_bytes) }}</b></span>
      </div>
    </div>

      <p class="td-chart-footnote">
        完整日均只计算已经结束的日期；今天的用量只作为“截至当前”显示。<br />
        上行 / 下行是原始方向流量，未乘节点倍率；计费流量已乘节点倍率。
      </p>
    </div>
  </section>
</template>

<style scoped src="@/assets/styles/components/user/TrafficHistoryChart.css"></style>
