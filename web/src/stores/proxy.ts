import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import type { AppError } from '../types/domain'
import type { ProxyDevice, ProxyInstance, ProxyInstanceStatus } from '../types/api'
import { proxyService } from '../services/proxy'

export const useProxyStore = defineStore('proxy', () => {
  const instances = ref<ProxyInstance[]>([])
  const devices = ref<ProxyDevice[]>([])
  const statuses = ref<ProxyInstanceStatus[]>([])

  const loading = ref(false)
  const lastOkAt = ref<number | null>(null)
  const error = ref<AppError | null>(null)

  const statusMap = computed<Record<string, ProxyInstanceStatus>>(() => {
    return Object.fromEntries(statuses.value.map((s) => [s.id, s]))
  })

  let activeFetch = 0

  async function fetchOverview(terminalId?: string) {
    const fetchId = ++activeFetch
    loading.value = true
    error.value = null
    const result = await proxyService.overview(terminalId)
    if (fetchId !== activeFetch) return result
    if (result.ok) {
      instances.value = result.data.instances || []
      devices.value = result.data.devices || []
      statuses.value = result.data.status || []
      lastOkAt.value = Date.now()
    } else {
      error.value = result.error
    }
    loading.value = false
    return result
  }

  async function fetchInstance(id: string, terminalId?: string) {
    return proxyService.getInstance(id, terminalId)
  }

  async function saveConfig(nextInstances: ProxyInstance[], terminalId?: string) {
    return proxyService.saveConfig(nextInstances, terminalId)
  }

  async function startInstance(id: string, terminalId?: string) {
    return proxyService.startInstance(id, terminalId)
  }

  async function stopInstance(id: string, terminalId?: string) {
    return proxyService.stopInstance(id, terminalId)
  }

  async function restartInstance(id: string, terminalId?: string) {
    return proxyService.restartInstance(id, terminalId)
  }

  return {
    instances,
    devices,
    statuses,
    statusMap,
    loading,
    lastOkAt,
    error,
    fetchOverview,
    fetchInstance,
    saveConfig,
    startInstance,
    stopInstance,
    restartInstance
  }
})
