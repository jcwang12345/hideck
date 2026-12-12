import assert from 'node:assert/strict'
import test from 'node:test'
import { devicesService } from '../src/services/devices'
import { api } from '../src/stores/auth'
import type { DeviceConfigDTO } from '../src/types/api'

test('remote inventory, discovery, rescan and add target the selected terminal', async () => {
  const original = api.defaults.adapter
  const calls: Array<{ path: string | undefined; method: string | undefined; params: unknown }> = []
  api.defaults.adapter = async (config) => {
    calls.push({ path: config.url, method: config.method, params: config.params })
    const headers = config.params?.rail === '1' ? { 'x-device-inventory-stale': 'true' } : {}
    return { data: {}, status: 200, statusText: 'OK', headers, config }
  }

  try {
    assert.equal((await devicesService.listManaged(undefined, 'rack-a')).ok, true)
    const cached = await devicesService.listManaged(undefined, 'rack-a', '1')
    assert.equal(cached.ok && cached.data.snapshotStale, true)
    assert.equal((await devicesService.listDiscovered('rack-b')).ok, true)
    assert.equal((await devicesService.rescanAll('rack-b')).ok, true)
    const device: DeviceConfigDTO = {
      id: 'wwan0', name: 'wwan0', interface: 'wwan0', at_port: '/dev/ttyUSB2'
    }
    assert.equal((await devicesService.addManaged(device, 'rack-b')).ok, true)
    assert.equal((await devicesService.listManaged()).ok, true)
  } finally {
    api.defaults.adapter = original
  }
  assert.deepEqual(calls, [
    { path: '/devices', method: 'get', params: { terminal_id: 'rack-a', rail: undefined } },
    { path: '/devices', method: 'get', params: { terminal_id: 'rack-a', rail: '1' } },
    { path: '/devices/discovered', method: 'get', params: { with_imei: 1, terminal_id: 'rack-b' } },
    { path: '/devices/actions/rescan', method: 'post', params: { terminal_id: 'rack-b' } },
    { path: '/devices', method: 'post', params: { terminal_id: 'rack-b' } },
    { path: '/devices', method: 'get', params: { rail: undefined } }
  ])
})
