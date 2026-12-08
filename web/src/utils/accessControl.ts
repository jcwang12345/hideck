import type { AuthUser } from '../types/admin-resources'

export type AccessRule = {
  roles?: string[]
  permissions?: string[]
  enterpriseAdminOnly?: boolean
}

export function isAdminUser(user: AuthUser | null | undefined): boolean {
  return user?.role === 'admin'
}

export function isEnterpriseAdmin(user: AuthUser | null | undefined): boolean {
  return user?.role === 'member' && !!user.enterprise_id && user.enterprise_role === 'admin' && !user.disabled
}

export function canAccess(user: AuthUser | null | undefined, rule: AccessRule): boolean {
  if (!user || user.disabled) return false
  if (rule.enterpriseAdminOnly && !isEnterpriseAdmin(user)) return false
  if (isAdminUser(user)) return true
  if (rule.roles?.length && !rule.roles.includes(user.role)) return false
  if (rule.permissions?.length) {
    const granted = new Set(user.permissions || [])
    return rule.permissions.every(permission => granted.has(permission))
  }
  return true
}

export function homePathForUser(user: AuthUser | null | undefined): string {
  if (isAdminUser(user)) return '/'
  return isEnterpriseAdmin(user) ? '/enterprise-dashboard' : '/phone'
}
