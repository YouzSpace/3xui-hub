import { describe, it, expect, beforeEach, vi } from 'vitest'
import { setActivePinia, createPinia } from 'pinia'

// 顶层 mock：各认证入口返回固定 access_token
const loginMock = vi.fn().mockResolvedValue({ access_token: 'tok-xyz' })
const registerMock = vi.fn()
const meMock = vi.fn()
vi.mock('@/api/user', () => ({
  userApi: {
    login: loginMock,
    loginEmail: vi.fn(),
    register: registerMock,
    me: meMock,
    nodes: vi.fn(),
    switchProtocol: vi.fn(),
  },
}))

const { useAuthStore } = await import('@/stores/auth')

describe('useAuthStore', () => {
  beforeEach(() => {
    localStorage.clear()
    setActivePinia(createPinia())
    loginMock.mockClear()
    loginMock.mockResolvedValue({ access_token: 'tok-xyz' })
    registerMock.mockReset()
    meMock.mockReset()
  })

  it('setToken persists to localStorage', () => {
    const auth = useAuthStore()
    auth.setToken('abc')
    expect(auth.token).toBe('abc')
    expect(localStorage.getItem('access_token')).toBe('abc')
  })

  it('logout clears token and user', () => {
    const auth = useAuthStore()
    auth.setToken('abc')
    auth.user = { id: 1 }
    auth.logout()
    expect(auth.token).toBe('')
    expect(auth.user).toBeNull()
    expect(localStorage.getItem('access_token')).toBeNull()
  })

  it('fetchMe returns null without token and marks ready', async () => {
    const auth = useAuthStore()
    const res = await auth.fetchMe()
    expect(res).toBeNull()
    expect(auth.user).toBeNull()
    expect(auth.ready).toBe(true)
  })

  it('login sets token from response', async () => {
    const auth = useAuthStore()
    const data = await auth.login('sub_input')
    expect(data.access_token).toBe('tok-xyz')
    expect(auth.token).toBe('tok-xyz')
    // 第二个参数是人机验证 payload（入口开关关闭时为 undefined）
    expect(loginMock.mock.calls[0][0]).toBe('sub_input')
  })

  it('login forwards the captcha payload', async () => {
    const auth = useAuthStore()
    await auth.login('sub_input', 'captcha-payload')
    expect(loginMock).toHaveBeenCalledWith('sub_input', 'captcha-payload')
  })

  it('register 写入最小登录态，路由守卫无需先拉 /api/me', async () => {
    registerMock.mockResolvedValue({
      access_token: 'access-new',
      token: 'sub-new',
      provisioning: true,
    })
    const auth = useAuthStore()

    const result = await auth.register('User@Example.com', 'secret1', 'abc', 'captcha-token')

    expect(registerMock).toHaveBeenCalledWith(
      'User@Example.com',
      'secret1',
      'abc',
      '',
      'captcha-token',
    )
    expect(result.access_token).toBe('access-new')
    expect(auth.token).toBe('access-new')
    expect(auth.user).toEqual({ email: 'User@Example.com', token: 'sub-new' })
    expect(auth.ready).toBe(true)
    expect(localStorage.getItem('access_token')).toBe('access-new')
    expect(meMock).not.toHaveBeenCalled()
  })

  it('registerWithEmailVerify 写入最小登录态', async () => {
    registerMock.mockResolvedValue({
      access_token: 'access-email',
      token: 'sub-email',
    })
    const auth = useAuthStore()

    await auth.registerWithEmailVerify('mail@example.com', 'secret1', '123456')

    expect(registerMock).toHaveBeenCalledWith('mail@example.com', 'secret1', '', '123456')
    expect(auth.token).toBe('access-email')
    expect(auth.user).toEqual({ email: 'mail@example.com', token: 'sub-email' })
    expect(auth.ready).toBe(true)
  })

  it('注册通用响应 data=null 时保持未登录状态且不抛 TypeError', async () => {
    registerMock.mockResolvedValue(null)
    const auth = useAuthStore()

    const result = await auth.registerWithEmailVerify('mail@example.com', 'secret1', '123456')

    expect(result).toBeNull()
    expect(auth.token).toBe('')
    expect(auth.user).toBeNull()
    expect(auth.ready).toBe(false)
    expect(localStorage.getItem('access_token')).toBeNull()
  })
})
