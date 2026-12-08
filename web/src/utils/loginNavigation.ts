import type { Router } from 'vue-router'
import type { AuthUser } from '../types/admin-resources'
import { canAccess, homePathForUser } from './accessControl'

export function postLoginDestination(router: Router, user: AuthUser | null, requested: string): string {
  const home = homePathForUser(user)
  if (!requested.startsWith('/') || requested.startsWith('//') || requested.includes('\\')) return home
  const target = router.resolve(requested)
  if (!target.meta.requiresAuth || !canAccess(user, target.meta)) return home
  return target.fullPath
}
