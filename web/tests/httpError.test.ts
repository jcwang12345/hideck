import assert from 'node:assert/strict'
import test from 'node:test'
import { AxiosError, AxiosHeaders } from 'axios'
import { toAppError } from '../src/services/http.ts'

test('preserves service error metadata when a Result error is rethrown', () => {
  const serviceError = {
    message: '设备详情读取失败',
    status: 503,
    method: 'get',
    url: '/devices/wwan0/overview',
    code: 'ERR_BACKEND_UNAVAILABLE'
  }

  assert.deepEqual(toAppError(serviceError), serviceError)
})

test('reports a gateway timeout without displaying its HTML response', () => {
  const config = { headers: new AxiosHeaders(), method: 'get', url: '/admin/ai-voice/batches' }
  const error = new AxiosError('Request failed with status code 504', 'ERR_BAD_RESPONSE', config, undefined, {
    data: '<html><head><title>504 Gateway Time-out</title></head></html>',
    status: 504,
    statusText: 'Gateway Time-out',
    headers: {},
    config
  })

  assert.deepEqual(toAppError(error), {
    message: '连接后台超时（504），请稍后重试',
    status: 504,
    method: 'get',
    url: '/admin/ai-voice/batches',
    code: 'ERR_BAD_RESPONSE'
  })
})
