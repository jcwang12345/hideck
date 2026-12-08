import { api } from '../stores/auth'
import { callService } from './http'
import type { ProxyInstance, ProxyOverviewResponse } from '../types/api'

export const proxyService = {
  overview(terminalId?: string) {
    return callService(async () => {
      const res = await api.get('/proxy-instances/overview', { params: { terminal_id: terminalId } })
      return res.data as ProxyOverviewResponse
    })
  },
  getInstance(id: string, terminalId?: string) {
    return callService(async () => {
      const res = await api.get(`/proxy-instances/${id}`, { params: { terminal_id: terminalId } })
      return res.data as ProxyInstance
    })
  },
  saveConfig(instances: ProxyInstance[], terminalId?: string) {
    return callService(async () => {
      await api.put('/proxy-instances/config', { instances }, { params: { terminal_id: terminalId } })
      return true
    })
  },
  startInstance(id: string, terminalId?: string) {
    return callService(async () => {
      await api.post(`/proxy-instances/${id}/actions/start`, undefined, { params: { terminal_id: terminalId } })
      return true
    })
  },
  stopInstance(id: string, terminalId?: string) {
    return callService(async () => {
      await api.post(`/proxy-instances/${id}/actions/stop`, undefined, { params: { terminal_id: terminalId } })
      return true
    })
  },
  restartInstance(id: string, terminalId?: string) {
    return callService(async () => {
      await api.post(`/proxy-instances/${id}/actions/restart`, undefined, { params: { terminal_id: terminalId } })
      return true
    })
  }
}
