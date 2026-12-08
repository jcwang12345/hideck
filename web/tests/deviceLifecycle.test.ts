import assert from 'node:assert/strict'
import test from 'node:test'
import { isDeviceMissing } from '../src/utils/deviceLifecycle.ts'

test('a configured offline device with confirmed absence is marked missing', () => {
  assert.equal(isDeviceMissing({ running: false, physical_present: false, lifecycle_phase: 'offline' }), true)
})

test('devices still connected, recovering or with unknown presence stay visible', () => {
  assert.equal(isDeviceMissing({ running: false, physical_present: true, lifecycle_phase: 'offline' }), false)
  assert.equal(isDeviceMissing({ running: true, physical_present: false }), false)
  assert.equal(isDeviceMissing({ running: false, physical_present: false, lifecycle_phase: 'usb_wait' }), false)
  assert.equal(isDeviceMissing({ running: false, lifecycle_phase: 'offline' }), false)
})
