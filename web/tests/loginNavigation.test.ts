import assert from 'node:assert/strict'
import test from 'node:test'
import { createMemoryHistory, createRouter } from 'vue-router'
import { postLoginDestination } from '../src/utils/loginNavigation'
import type { AuthUser } from '../src/types/admin-resources'

const component = { render: () => null }
const router = createRouter({
  history: createMemoryHistory(),
  routes: [
    { path: '/', component, meta: { requiresAuth: true, roles: ['admin'] } },
    { path: '/login', component },
    { path: '/phone', component, meta: { requiresAuth: true } },
    { path: '/sms', component, meta: { requiresAuth: true } },
    { path: '/devices', component, meta: { requiresAuth: true, roles: ['admin'] } }
  ]
})
const admin: AuthUser = { id: '1', username: 'test-admin', role: 'admin', permissions: [] }
const member: AuthUser = { id: '2', username: 'test-member', role: 'member', permissions: [] }

test('first login falls back to the role home for stale login redirects', () => {
  assert.equal(postLoginDestination(router, admin, '/login?entry=retry'), '/')
  assert.equal(postLoginDestination(router, member, '/login?entry=retry'), '/phone')
  assert.equal(postLoginDestination(router, member, '//another.example/phone'), '/phone')
  assert.equal(postLoginDestination(router, member, '/devices'), '/phone')
})

test('first login preserves valid authenticated deep links', () => {
  assert.equal(postLoginDestination(router, admin, '/devices?device=wwan0&tab=esim'), '/devices?device=wwan0&tab=esim')
  assert.equal(postLoginDestination(router, member, '/sms?thread=42'), '/sms?thread=42')
})
