/**
 * 登录会话：HttpOnly Cookie 持久化，前端只保存会话存在标记，刷新保持登录。
 */

const SESSION_KEY = 'aie_browser_session'
const expiryListeners = new Set<() => void>()

export type SessionUser = {
  id: string
  username: string
  roles: string[]
}

let user: SessionUser | null = null

export function isAuthenticated(): boolean {
  return localStorage.getItem(SESSION_KEY) === '1'
}

export function onSessionExpired(listener: () => void) {
  expiryListeners.add(listener)
  return () => { expiryListeners.delete(listener) }
}

export function getUser(): SessionUser | null {
  return user
}

export function setSession(next: SessionUser): void {
  localStorage.setItem(SESSION_KEY, '1')
  user = next
}

export function clearSession(): void {
  localStorage.removeItem(SESSION_KEY)
  user = null
}

// 主动退出和修改密码由调用方跳转，保留各自的登录页提示。
export function expireSession(): void {
  clearSession()
  expiryListeners.forEach(listener => listener())
}
