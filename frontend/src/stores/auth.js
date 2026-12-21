import { defineStore } from 'pinia'
import { ref } from 'vue'
import { userApi } from '@/api/user'

/**
 * 用户端认证 + 当前用户状态。
 * access_token 存 localStorage，请求由 client 拦截器注入 Bearer。
 */
export const useAuthStore = defineStore('auth', () => {
  const token = ref(localStorage.getItem('access_token') || '')
  const user = ref(null)
  const ready = ref(false)

  const setToken = (t) => {
    token.value = t
    if (t) localStorage.setItem('access_token', t)
    else localStorage.removeItem('access_token')
  }

  // turnstileToken 可为空：后台对应入口开关关闭时不校验。
  const login = async (inputToken, turnstileToken) => {
    const data = await userApi.login(inputToken, turnstileToken)
    setToken(data.access_token)
    return data
  }

  const loginEmail = async (email, password, turnstileToken) => {
    const data = await userApi.loginEmail(email, password, turnstileToken)
    setToken(data.access_token)
    return data
  }

  const applyRegistrationResult = (email, data) => {
    const accessToken = data && typeof data === 'object' ? data.access_token : ''
    if (accessToken) {
      setToken(accessToken)
      user.value = { email, token: data.token || '' }
      ready.value = true
    }
    return data
  }

  // 图形码模式注册。turnstileToken 有值时后端会用它替代图形码。
  const register = async (email, password, captcha, turnstileToken) => {
    const data = await userApi.register(email, password, captcha || '', '', turnstileToken || '')
    return applyRegistrationResult(email, data)
  }

  const registerWithEmailVerify = async (email, password, code) => {
    const data = await userApi.register(email, password, '', code)
    return applyRegistrationResult(email, data)
  }

  const fetchMe = async () => {
    if (!token.value) {
      user.value = null
      ready.value = true
      return null
    }
    try {
      user.value = await userApi.me()
    } catch (e) {
      // 只有服务端明确说「没登录」才清 token。
      // 超时、后端重启、网关 502、断网这些全都不是登录失效，
      // 之前一律清 token，结果用户刷新一次就被踢回登录页。
      const status = e && e.code
      if (status === 401 || status === 403) {
        user.value = null
        setToken('')
      }
    } finally {
      ready.value = true
    }
    return user.value
  }

  const logout = () => {
    setToken('')
    user.value = null
  }

  return { token, user, ready, login, loginEmail, register, registerWithEmailVerify, fetchMe, logout, setToken }
})
