import { defineStore } from 'pinia'
import { ref } from 'vue'
import type { AppError } from '../types/domain'
import type {
  UpstreamProxy,
  UpstreamProxyCountry,
  UpstreamProxyCountryRule,
  UpstreamProxyCountryRulePayload
} from '../types/api'
import { upstreamProxyService } from '../services/upstream-proxy'
import {
  createUpstreamProbeRunner,
  type UpstreamProxyHealthMap
} from '../utils/upstreamProxyHealth'

export const useUpstreamProxyStore = defineStore('upstreamProxy', () => {
  const proxies = ref<UpstreamProxy[]>([])
  const countries = ref<UpstreamProxyCountry[]>([])
  const countryRules = ref<UpstreamProxyCountryRule[]>([])
  const probeStatusMap = ref<UpstreamProxyHealthMap>(Object.freeze({}))

  const loading = ref(false)
  const lastOkAt = ref<number | null>(null)
  const error = ref<AppError | null>(null)
  let activeFetch = 0
  let probeTerminal: string | undefined

  const probeRunner = createUpstreamProbeRunner({
    probe: id => upstreamProxyService.probe(id, probeTerminal),
    publish: snapshot => { probeStatusMap.value = snapshot }
  })

  // 同时拉取代理列表、国家列表和国家规则
  async function fetchAll(terminalId?: string) {
    const fetchId = ++activeFetch
    if (probeTerminal !== terminalId) {
      proxies.value = []
      countryRules.value = []
      countries.value = []
    }
    probeRunner.invalidate()
    probeTerminal = terminalId
    loading.value = true
    error.value = null
    const [proxiesResult, countriesResult, rulesResult] = await Promise.all([
      upstreamProxyService.list(terminalId),
      upstreamProxyService.listCountries(terminalId),
      upstreamProxyService.listCountryRules(terminalId)
    ])
    if (fetchId !== activeFetch) return proxiesResult

    if (proxiesResult.ok) {
      proxies.value = proxiesResult.data
    } else {
      error.value = proxiesResult.error
    }
    if (countriesResult.ok) {
      countries.value = countriesResult.data
    } else if (!error.value) {
      error.value = countriesResult.error
    }
    if (rulesResult.ok) {
      countryRules.value = rulesResult.data
    } else if (!error.value) {
      error.value = rulesResult.error
    }
    if (proxiesResult.ok && countriesResult.ok && rulesResult.ok) {
      lastOkAt.value = Date.now()
    }
    try {
      if (proxiesResult.ok) await probeRunner.run(proxiesResult.data)
    } finally {
      if (fetchId === activeFetch) loading.value = false
    }
    return proxiesResult
  }

  async function createProxy(proxy: UpstreamProxy, terminalId?: string) {
    return upstreamProxyService.create(proxy, terminalId)
  }

  async function updateProxy(id: string, proxy: Partial<UpstreamProxy>, terminalId?: string) {
    return upstreamProxyService.update(id, proxy, terminalId)
  }

  async function deleteProxy(id: string, terminalId?: string) {
    return upstreamProxyService.remove(id, terminalId)
  }

  async function upsertCountryRule(countryCode: string, payload: UpstreamProxyCountryRulePayload, terminalId?: string) {
    return upstreamProxyService.upsertCountryRule(countryCode, payload, terminalId)
  }

  async function deleteCountryRule(countryCode: string, proxyId = '', terminalId?: string) {
    return upstreamProxyService.deleteCountryRule(countryCode, proxyId, terminalId)
  }

  // 获取某个代理的国家规则列表
  function getRulesForProxy(proxyId: string): UpstreamProxyCountryRule[] {
    return countryRules.value.filter(rule => rule.upstream_proxy_id === proxyId)
  }

  // 获取某个国家已配置的规则
  function getRuleForCountry(countryCode: string): UpstreamProxyCountryRule | null {
    const normalized = countryCode.trim().toUpperCase()
    return countryRules.value.find(rule => rule.country_code === normalized) ?? null
  }

  return {
    proxies,
    countries,
    countryRules,
    probeStatusMap,
    loading,
    lastOkAt,
    error,
    fetchAll,
    createProxy,
    updateProxy,
    deleteProxy,
    upsertCountryRule,
    deleteCountryRule,
    getRulesForProxy,
    getRuleForCountry
  }
})
