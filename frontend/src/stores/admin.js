import { defineStore } from 'pinia'
import { ref } from 'vue'
import { adminApi } from '@/api/admin'

/**
 * Admin 状态：登录态由后端 session 维持，这里只记前端标志位。
 */
export const useAdminStore = defineStore('admin', () => {
  const loggedIn = ref(false)
  const admin = ref(null)

  const login = async (username, password, otp, turnstileToken) => {
    const data = await adminApi.login(username, password, otp, turnstileToken)
    admin.value = data.admin
    loggedIn.value = true
    return data
  }

  const logout = async () => {
    try {
      await adminApi.logout()
    } catch (e) {
      // 忽略
    }
    loggedIn.value = false
    admin.value = null
  }

  const probe = async () => {
    try {
      await adminApi.listUsers()
      loggedIn.value = true
      return true
    } catch (e) {
      // 只有 401/403 才算真的没登录。超时、后端重启、网关 5xx 不能判定登出，
      // 否则管理员刷新一次就被踢回登录页（和用户端同一个坑）。
      const status = e && e.code
      if (status === 401 || status === 403) {
        loggedIn.value = false
        return false
      }
      return loggedIn.value
    }
  }

  return { loggedIn, admin, login, logout, probe }
})
