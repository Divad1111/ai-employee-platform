/**
 * 当前登录用户权限（来自 /auth/me）
 */
import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react'
import { apiGet } from '../api/client'
import { getUser, setSession, type SessionUser } from '../stores/session'

type PermContextValue = {
  user: SessionUser | null
  refreshPermissions: () => void
  ready: boolean
  roles: string[]
  /** 权限码集合；含 * 表示超级管理员 */
  perms: Set<string>
  can: (...codes: string[]) => boolean
  /** 任一码命中即可 */
  canAny: (...codes: string[]) => boolean
  /** 该权限码的范围是全部资源（超级管理员视为 ALL） */
  canAll: (code: string) => boolean
}

const PermContext = createContext<PermContextValue>({
  user: null,
  ready: false,
  refreshPermissions: () => {},
  roles: [],
  perms: new Set(),
  can: () => false,
  canAny: () => false,
  canAll: () => false,
})

export function PermissionProvider({ children }: { children: ReactNode }) {
  const [revision, setRevision] = useState(0)
  const refreshPermissions = useCallback(() => setRevision(value => value + 1), [])
  const [user, setUser] = useState<SessionUser | null>(() => getUser())
  const [ready, setReady] = useState(false)
  const [roles, setRoles] = useState<string[]>(() => getUser()?.roles || [])
  const [perms, setPerms] = useState<Set<string>>(() => new Set())
  const [scopes, setScopes] = useState<Record<string, string>>({})

  useEffect(() => {
    let cancelled = false
    apiGet<SessionUser & { permissions?: Array<{ name: string; scope?: string }> }>('/auth/me')
      .then((me) => {
        if (cancelled) return
        const r = me.roles || []
        const currentUser = { id: me.id, username: me.username, roles: r }
        setSession(currentUser)
        setUser(currentUser)
        setRoles(r)
        const next: Record<string, string> = {}
        for (const p of me.permissions || []) {
          const scope = p?.scope?.toUpperCase()
          if (!p?.name || !scope || !['ALL', 'OWN', 'ASSIGNED'].includes(scope)) continue
          if (p.name === '*' && scope !== 'ALL') continue
          if (next[p.name] !== 'ALL') next[p.name] = scope
        }
        setPerms(new Set(Object.keys(next)))
        setScopes(next)
        setReady(true)
      })
      .catch(() => {
        if (cancelled) return
        setRoles([])
        setPerms(new Set())
        setScopes({})
        setReady(true)
      })
    return () => {
      cancelled = true
    }
  }, [revision])

  const value = useMemo<PermContextValue>(() => {
    const can = (...codes: string[]) => {
      if (!ready) return false
      if (perms.has('*')) return true
      return codes.every((c) => perms.has(c))
    }
    const canAny = (...codes: string[]) => {
      if (!ready) return false
      if (perms.has('*')) return true
      return codes.some((c) => perms.has(c))
    }
    const canAll = (code: string) => {
      if (!ready) return false
      if (perms.has('*')) return true
      return scopes[code] === 'ALL'
    }
    return { user, ready, roles, perms, can, canAny, canAll, refreshPermissions }
  }, [user, ready, roles, perms, scopes, refreshPermissions])

  // 刷新后先等待 /auth/me 校验会话，避免提前挂载业务页面。
  if (!ready) return <p role="status">正在验证登录状态…</p>
  return <PermContext.Provider value={value}>{children}</PermContext.Provider>
}

export function usePerm() {
  return useContext(PermContext)
}
