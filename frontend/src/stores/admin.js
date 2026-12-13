import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { adminApi } from '@/api/admin'

/**
 * Admin 状态：登录态由后端 session 维持，这里只记前端标志位。
 */
export const useAdminStore = defineStore('admin', () => {
  const loggedIn = ref(false)
  const admin = ref(null)
  // 首次登录必须改密：后端只放行设置/改密/退出，路由守卫据此把人带到改密页。
  const mustChangePassword = computed(() => !!admin.value?.must_change_password)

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

  // 改密成功后清标记：路由守卫不再把管理员拉回设置页。
  const clearMustChangePassword = () => {
    if (admin.value) admin.value = { ...admin.value, must_change_password: false }
  }

  /**
   * 探测登录态。
   *
   * 用 GET /admin-api/settings（返回当前管理员的 id/username/2FA 状态）而不是
   * 「拉一页用户列表」：
   *   - 语义正确：这是身份接口，不是业务数据接口
   *   - 成本极小：3 个字段 vs 50 条用户（含邮箱/流量/套餐）
   *   - 原写法每次进 admin 路由都白拉一页用户，且业务接口改权限时会误判登出
   *
   * 未登录时仍会有一条 401 —— 探测必然如此，但返回体只有几十字节。
   */
  const probe = async () => {
    try {
      const data = await adminApi.getSettings()
      admin.value = {
        id: data?.id,
        username: data?.username,
        google2fa_enabled: data?.google2fa_enabled,
        must_change_password: data?.must_change_password,
      }
      loggedIn.value = true
      return true
    } catch (e) {
      // 只有 401/403 才算真的没登录。超时、后端重启、网关 5xx 不能判定登出，
      // 否则管理员刷新一次就被踢回登录页（和用户端同一个坑）。
      const status = e && e.code
      if (status === 401 || status === 403) {
        loggedIn.value = false
        admin.value = null
        return false
      }
      return loggedIn.value
    }
  }

  return { loggedIn, admin, mustChangePassword, login, logout, probe, clearMustChangePassword }
})
