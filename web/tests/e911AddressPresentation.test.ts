import assert from 'node:assert/strict'
import test from 'node:test'
import { e911AddressPresentation } from '../src/utils/e911AddressPresentation'

test('shows setup copy before a carrier confirms the E911 address', () => {
  const copy = e911AddressPresentation(false)
  assert.equal(copy.action, '补充 911 地址')
  assert.match(copy.title, /需完成/)
})

test('shows update copy after a carrier confirms the E911 address', () => {
  const copy = e911AddressPresentation(true)
  assert.equal(copy.action, '更新 911 地址')
  assert.match(copy.title, /已设置/)
})
