import { defineStore } from 'pinia'
import { ref } from 'vue'

const STORAGE_KEY = 'ch-theme'

/**
 * 主题切换。默认亮色；选暗色时给 <html> 加 .dark 类覆盖 tokens。
 * 持久化到 localStorage，挂载前由 index.html 内联脚本预置类避免闪烁。
 */
export const useThemeStore = defineStore('theme', () => {
  const isDark = ref(localStorage.getItem(STORAGE_KEY) === 'dark')

  const apply = () => {
    const el = document.documentElement
    el.classList.toggle('light', !isDark.value)
    el.classList.toggle('dark', isDark.value)
    // 让浏览器原生控件（滚动条、下拉列表、自动填充底色、日期选择器）跟着主题走，
    // 否则暗色页面里这些还是白底黑字。CSS 里也有一份兜底。
    el.style.colorScheme = isDark.value ? 'dark' : 'light'
  }

  const toggle = () => {
    isDark.value = !isDark.value
    localStorage.setItem(STORAGE_KEY, isDark.value ? 'dark' : 'light')
    apply()
  }

  const init = () => apply()

  return { isDark, toggle, init }
})
