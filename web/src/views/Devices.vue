<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { storeToRefs } from 'pinia'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage, ElMessageBox } from 'element-plus'
import ErrorState from '../components/ErrorState.vue'
import RefreshButton from '../components/RefreshButton.vue'
import DeviceListPanel from '../components/DeviceListPanel.vue'
import DeviceDetailHeader from '../components/DeviceDetailHeader.vue'
import DeviceDetailLoading from '../components/DeviceDetailLoading.vue'
import DeviceOverviewTab from '../components/DeviceOverviewTab.vue'
import DeviceEsimTab from '../components/DeviceEsimTab.vue'
import DeviceAtTab from '../components/DeviceAtTab.vue'
import DeviceUssdTab from '../components/DeviceUssdTab.vue'
import DeviceConfigTab from '../components/DeviceConfigTab.vue'
import CardPolicyPanel from '../components/CardPolicyPanel.vue'
import DeviceAddDialog from '../components/DeviceAddDialog.vue'
import CarrierWebsheetDialog from '../components/CarrierWebsheetDialog.vue'
import TrafficAnalysisPanel from '../components/TrafficAnalysisPanel.vue'
import { usePollingScheduler } from '../composables/usePollingScheduler'
import { useEventStream } from '../composables/useEventStream'
import { useE911Websheet } from '../composables/useE911Websheet'
import { useDevicesStore } from '../stores/devices'
import { debugCollector } from '../debug/collector'
import { isManagedDeviceBackendSwitch, isWwanQmiControlPath } from '../utils/deviceBackend'
import { firstRemainingDeviceId, isPCSCServiceUnavailable, routeDeviceStillManaged, suggestedAddDeviceId } from '../utils/deviceSelection'
import { isControlOnline, isDeviceMissing, isRecoveryPhase, type DeviceStatusFilter } from '../utils/deviceLifecycle'
import { deviceIMEI, duplicateIMEISuffixes, railPhone } from '../utils/deviceRail'
import { createDeviceRequestScope } from '../utils/deviceRequestScope'
import { e911AddressPresentation } from '../utils/e911AddressPresentation'
import { getMccMncIndex, lookupMccMncRow, mccMncCountryCode, type MccMncRow } from '../utils/mcc-mnc'
import type { CardPolicy, DeviceConfigDTO, DeviceMgmtListItem, DeviceOverviewItem, DiscoveredDevice, ModemStatus, PNNRecord, RealtimeTrafficSnapshot } from '../types/api'
import type { AppError } from '../types/domain'
import { t, useLocale } from '../i18n'

useLocale()
import { toAppError } from '../services/http'
import { devicesService, type NetworkTerminal } from '../services/devices'
import { cardsService } from '../services/cards'
import { createEmptyTrafficAnalysis, trafficService, type TrafficRange } from '../services/traffic'
import {
  ArrowSync24Regular,
  Add24Regular,
  Location24Regular,
  Sim24Regular
} from '@vicons/fluent'

const router = useRouter()
const route = useRoute()
const devicesStore = useDevicesStore()
const { deviceLimit } = storeToRefs(devicesStore)

let listAbort: AbortController | null = null
let detailAbort: AbortController | null = null
let trafficAbort: AbortController | null = null

const detailPollFailCount = ref(0)
const listPollFailCount = ref(0)
const detailPollWarned = ref(false)
const listPollWarned = ref(false)

const networkTerminals = ref<NetworkTerminal[]>([])
const localCardsEnabled = ref(false)
const terminalInventoryLoaded = ref(false)
const selectedTerminal = ref('')
const railIdentitiesByTerminal = reactive(new Map<string, DeviceMgmtListItem[]>())
let railIdentityRequest: AbortController | undefined
const addTerminal = ref('')
const addTerminalName = computed(() => networkTerminals.value.find((terminal) => terminal.id === addTerminal.value)?.name)
let addDiscoveryVersion = 0
const selectedTerminalOnline = computed(() => selectedTerminal.value
  ? networkTerminals.value.some((terminal) => terminal.id === selectedTerminal.value && terminal.online)
  : localCardsEnabled.value)

async function refreshNetworkTerminals() {
  const result = await devicesService.listTerminals()
  if (!result.ok) {
    if (!terminalInventoryLoaded.value) {
      loadError.value = result.error
      loading.value = false
    }
    return
  }
  const initial = !terminalInventoryLoaded.value
  terminalInventoryLoaded.value = true
  localCardsEnabled.value = result.data.localCardsEnabled
  networkTerminals.value = result.data.terminals
  void refreshOtherRailIdentities()
  if (!localCardsEnabled.value && !networkTerminals.value.some(terminal => terminal.id === selectedTerminal.value)) {
    const deviceID = firstQueryValue(route.query.device).trim()
    const terminal = networkTerminals.value.find(item => deviceID.startsWith(item.id + '~'))
      || networkTerminals.value.find(item => item.online)
      || networkTerminals.value[0]
    if (terminal || selectedTerminal.value) {
      await changeTerminal(terminal?.id || '')
    } else {
      loadError.value = null
      loading.value = false
    }
  } else if (initial) {
    await fetchAll()
  }
}

async function refreshOtherRailIdentities() {
  railIdentityRequest?.abort()
  const request = new AbortController()
  railIdentityRequest = request
  const sources = networkTerminals.value.filter(terminal => terminal.online).map(terminal => terminal.id)
  if (localCardsEnabled.value) sources.push('')
  for (const id of railIdentitiesByTerminal.keys()) {
    if (id ? !networkTerminals.value.some(terminal => terminal.id === id) : !localCardsEnabled.value) {
      railIdentitiesByTerminal.delete(id)
    }
  }
  await Promise.all(sources.filter(id => id !== selectedTerminal.value).map(async id => {
    const result = await devicesService.listManaged(request.signal, id, 'imei')
    if (result.ok && !request.signal.aborted && id !== selectedTerminal.value) {
      railIdentitiesByTerminal.set(id, result.data.devices)
    }
  }))
}

async function changeTerminal(terminalID: string) {
  if (terminalID === selectedTerminal.value) return
  listAbort?.abort()
  detailAbort?.abort()
  selectedTerminal.value = terminalID
  selectedId.value = ''
  devices.value = []
  deviceLimit.value = 0
  clearSelectedDetail()
  editConfig.value = null
  activeTab.value = 'overview'
  hasAutoSelected.value = false
  if (selectedTerminalOnline.value) await fetchAll()
  else {
    loadError.value = null
    loading.value = false
  }
}

const loading = ref(true)
const activeTab = ref('overview')
const loadLastOkAt = ref<number | null>(null)
const loadError = ref<{ message: string; status?: number; method?: string; url?: string } | null>(null)
const devices = ref<DeviceMgmtListItem[]>([])
const repeatedRailSuffixes = computed(() => duplicateIMEISuffixes([
  ...devices.value,
  ...Array.from(railIdentitiesByTerminal).flatMap(([id, rows]) => id === selectedTerminal.value ? [] : rows),
]))
const discovered = ref<DiscoveredDevice[]>([])
const query = ref('')
const statusFilter = ref<DeviceStatusFilter>('present')
const sortKey = ref<'name' | 'signal'>('name')
const sortDir = ref<'asc' | 'desc'>('asc')
const selectedId = ref('')
const selectedDetail = ref<DeviceOverviewItem | null>(null)
const detailLoading = ref(false)
const detailError = ref<AppError | null>(null)
const hasAutoSelected = ref(false)
const deviceTabs = new Set(['overview', 'esim', 'at', 'ussd', 'config', 'card'])

const editConfig = ref<DeviceConfigDTO | null>(null)
const editConfigDeviceId = ref('')
const editBaseline = ref('')
const editDirty = ref(false)
const configLoading = ref(false)
const configError = ref<AppError | null>(null)
const saving = ref(false)
const retryingPIN = ref(false)
const rotating = ref(false)
const reconnectingVoWiFi = ref(false)
const { e911Starting, e911WebsheetOpen, e911Websheet, openE911Websheet, finishE911Websheet } = useE911Websheet(refreshDeviceViews)
const deleting = ref(false)
const rescanning = ref(false)

// 卡策略（跟当前选中设备的 ICCID 绑定）
const cardPolicy = ref<CardPolicy | null>(null)
const cardPolicyLoading = ref(false)
const cardPolicyError = ref<AppError | null>(null)
const configRequestScope = createDeviceRequestScope('')
const cardPolicyRequestScope = createDeviceRequestScope('')

type LoadOutcome =
  | Readonly<{ status: 'ok' }>
  | Readonly<{ status: 'failed'; error: AppError }>
  | Readonly<{ status: 'stale' }>

const trafficSpeedRx = ref('')
const trafficSpeedTx = ref('')
const rollingMinuteRx = ref('')
const rollingMinuteTx = ref('')
const realtimeTrafficActiveUntil = ref(0)
const deviceAnalysis = ref(createEmptyTrafficAnalysis())
const deviceAnalysisLoading = ref(false)
const deviceAnalysisLastOkAt = ref<number | null>(null)
const deviceAnalysisError = ref<AppError | null>(null)
const deviceAnalysisRange = ref<TrafficRange>('day')

const addableDiscovered = computed(() => discovered.value.filter((item) => !item.configured))

const addDialogOpen = ref(false)
const addSelected = ref<DiscoveredDevice | null>(null)
const addSaving = ref(false)
const addConfig = ref<DeviceConfigDTO>({
  id: '',
  name: '',
  interface: '',
  modem_imei: '',
  usb_path: '',
  esim_transport: 'at',
  at_port: '',
  control_device: '',
  device_backend: 'at'
})
const managedDeviceIds = computed(() => devices.value.map(device => device.local_device_id || device.id))
const addDeviceIdError = computed(() => managedDeviceIds.value.includes(addConfig.value.id.trim())
  ? '此设备 ID 已被占用，请使用其他 ID。'
  : '')

const discovering = ref(false)

type RollingTrafficSample = {
  at: number
  rxBytes: number
  txBytes: number
}

const realtimeTrafficWindowMs = 60_000
let rollingTrafficWindow: RollingTrafficSample[] = []

const missingDeviceCount = computed(() => devices.value.filter(isDeviceMissing).length)
watch(missingDeviceCount, (count) => {
  if (count === 0 && statusFilter.value === 'missing') statusFilter.value = 'present'
})

function toggleMissingDevices() {
  if (statusFilter.value === 'missing') {
    statusFilter.value = 'present'
    return
  }
  query.value = ''
  statusFilter.value = 'missing'
}

const filteredDevices = computed<DeviceMgmtListItem[]>(() => {
  const q = String(query.value || '').trim().toLowerCase()
  let list = devices.value.slice()

  if (statusFilter.value === 'present') {
    list = list.filter(d => !isDeviceMissing(d))
  } else if (statusFilter.value === 'missing') {
    list = list.filter(isDeviceMissing)
  } else if (statusFilter.value === 'online') {
    list = list.filter(d => isControlOnline(d))
  } else if (statusFilter.value === 'offline') {
    list = list.filter(d => !d.running && !isDeviceMissing(d) && !isRecoveryPhase(d.lifecycle_phase))
  }

  if (q) {
    const phoneQuery = /^\+?[\d\s().-]+$/.test(q) ? q.replace(/\D/g, '') : ''
    list = list.filter(d => {
      const hay = [deviceIMEI(d), railPhone(d), d.modem?.iccid, d.name, d.local_device_id || d.id]
      return hay.some(value => value?.toLowerCase().includes(q)) ||
        Boolean(phoneQuery && railPhone(d).replace(/\D/g, '').includes(phoneQuery))
    })
  }

  list.sort((a, b) => {
    let av = 0
    let bv = 0
    if (sortKey.value === 'name') {
      const an = deviceIMEI(a)
      const bn = deviceIMEI(b)
      if (an < bn) return sortDir.value === 'asc' ? -1 : 1
      if (an > bn) return sortDir.value === 'asc' ? 1 : -1
      return 0
    }
    if (sortKey.value === 'signal') {
      av = Number(a?.modem?.signal_dbm ?? -999)
      bv = Number(b?.modem?.signal_dbm ?? -999)
      return sortDir.value === 'asc' ? av - bv : bv - av
    }
    return 0
  })

  return list
})

const selectedListItem = computed<DeviceMgmtListItem | null>(() => {
  return devices.value.find(d => d.id === selectedId.value) || null
})

const selectedDevice = computed<DeviceOverviewItem | null>(() => {
  return selectedDetail.value
})
const selectedOverview = computed(() => {
  const detail = selectedDevice.value
  return detail && selectedTerminal.value ? { ...detail, e911_setup_available: false } : detail
})
const selectedE911Copy = computed(() => e911AddressPresentation(selectedDevice.value?.e911_address_configured))

const RADIO_LIVE_GRACE_MS = 3000

type LiveRadioFields = Pick<
  ModemStatus,
  'operator' | 'signal_dbm' | 'signal_rsrp' | 'signal_rsrq' | 'signal_sinr' | 'nr5g_signal_sinr' | 'radio_band' | 'radio_channel' | 'reg_status' | 'reg_status_text' | 'network_mode' | 'network_duplex' | 'operating_mode'
>

type LiveRadioCacheEntry = {
  capturedAt: number
  radio: LiveRadioFields
}

const liveRadioCache = reactive(new Map<string, LiveRadioCacheEntry>())
const pendingRawSelectedDetail = ref<DeviceOverviewItem | null>(null)
const mccMncIndex = ref<Map<string, MccMncRow> | null>(null)
let liveRadioFallbackTimer: number | null = null

function normalizeSPN(v: unknown): string {
  return String(v ?? '').trim()
}

function firstQueryValue(value: unknown): string {
  if (Array.isArray(value)) return String(value[0] ?? '')
  return String(value ?? '')
}

function applyRouteSelection(): boolean {
  const tab = firstQueryValue(route.query.tab).trim()
  if (deviceTabs.has(tab) && !(selectedTerminal.value && tab === 'card')) {
    activeTab.value = tab
  }

  const deviceID = firstQueryValue(route.query.device).trim()
  const knownIds = devices.value.map((item) => item.id)
  if (!routeDeviceStillManaged(deviceID, selectedId.value, knownIds)) {
    return false
  }

  if (statusFilter.value === 'present' && isDeviceMissing(devices.value.find(d => d.id === deviceID))) {
    statusFilter.value = 'missing'
  }
  selectedId.value = deviceID
  hasAutoSelected.value = true
  return true
}

function nativeMccMnc(modem: ModemStatus | undefined): string {
  const mcc = String(modem?.native_mcc ?? '').trim()
  const mnc = String(modem?.native_mnc ?? '').trim()
  return mcc && mnc ? `${mcc}${mnc}` : ''
}

function pnnDisplayName(record: PNNRecord | undefined): string {
  return normalizeSPN(record?.full_name) || normalizeSPN(record?.short_name)
}

function firstPNNName(records: PNNRecord[] | undefined): string {
  if (!Array.isArray(records)) return ''
  for (const r of records) {
    const name = pnnDisplayName(r)
    if (name) return name
  }
  return ''
}

function oplMatchesNativePLMN(oplPLMN: string | undefined, nativePLMN: string): boolean {
  const pattern = String(oplPLMN ?? '').trim().toLowerCase()
  if (!pattern || !nativePLMN) return false
  if (pattern === nativePLMN) return true
  if (!pattern.includes('x')) return pattern.length < nativePLMN.length && nativePLMN.startsWith(pattern)
  if (pattern.length !== nativePLMN.length) return false
  for (let i = 0; i < pattern.length; i++) {
    if (pattern[i] !== 'x' && pattern[i] !== nativePLMN[i]) return false
  }
  return true
}

function pnnNameFromOPL(modem: ModemStatus | undefined): string {
  const nativePLMN = nativeMccMnc(modem)
  if (!nativePLMN || !Array.isArray(modem?.opl) || !Array.isArray(modem?.pnn)) return ''
  for (const opl of modem.opl) {
    if (!oplMatchesNativePLMN(opl?.plmn, nativePLMN)) continue
    const pnnRecord = Number(opl?.pnn_record ?? 0)
    if (!pnnRecord) continue
    const name = pnnDisplayName(modem.pnn.find((record) => record.record === pnnRecord))
    if (name) return name
  }
  return ''
}

function formatNamedOperator(name: string, code: string): string {
  if (!code) return name
  return `${name} (${code})`
}

function formatMccMncOperator(code: string): string {
  const index = mccMncIndex.value
  if (!index || !code) return code
  const row = lookupMccMncRow(index, code)
  if (!row) return code
  const name = normalizeSPN(row.network) || normalizeSPN(row.country)
  return name ? formatNamedOperator(name, code) : code
}

function extractLiveRadioFields(detail: DeviceOverviewItem): LiveRadioFields {
  return {
    operator: detail.modem?.operator,
    signal_dbm: detail.modem?.signal_dbm,
    signal_rsrp: detail.modem?.signal_rsrp,
    signal_rsrq: detail.modem?.signal_rsrq,
    signal_sinr: detail.modem?.signal_sinr,
    nr5g_signal_sinr: detail.modem?.nr5g_signal_sinr,
    radio_band: detail.modem?.radio_band,
    radio_channel: detail.modem?.radio_channel,
    reg_status: detail.modem?.reg_status,
    reg_status_text: detail.modem?.reg_status_text,
    network_mode: detail.modem?.network_mode,
    network_duplex: detail.modem?.network_duplex,
    operating_mode: detail.modem?.operating_mode
  }
}

function mergeLiveRadioFields(detail: DeviceOverviewItem, radio: LiveRadioFields): DeviceOverviewItem {
  return {
    ...detail,
    modem: {
      ...detail.modem,
      ...radio
    }
  }
}

function clearLiveRadioFallbackTimer() {
  if (liveRadioFallbackTimer !== null) {
    window.clearTimeout(liveRadioFallbackTimer)
    liveRadioFallbackTimer = null
  }
  pendingRawSelectedDetail.value = null
}

function scheduleLiveRadioFallback(detail: DeviceOverviewItem, remainingMs: number) {
  clearLiveRadioFallbackTimer()
  pendingRawSelectedDetail.value = detail
  if (remainingMs <= 0) {
    selectedDetail.value = detail
    pendingRawSelectedDetail.value = null
    updateTrafficSpeedFromSelected()
    return
  }
  const expectedID = detail.id
  liveRadioFallbackTimer = window.setTimeout(() => {
    liveRadioFallbackTimer = null
    const pending = pendingRawSelectedDetail.value
    pendingRawSelectedDetail.value = null
    if (!pending || selectedId.value !== expectedID || pending.id !== expectedID) return
    selectedDetail.value = pending
    updateTrafficSpeedFromSelected()
  }, remainingMs)
}

function resolveDetailForDisplay(detail: DeviceOverviewItem | null): DeviceOverviewItem | null {
  if (!detail) {
    clearLiveRadioFallbackTimer()
    return null
  }

  if (detail.radio_live_ok === true) {
    liveRadioCache.set(detail.id, {
      capturedAt: Date.now(),
      radio: extractLiveRadioFields(detail)
    })
    clearLiveRadioFallbackTimer()
    return detail
  }

  if (detail.radio_live_ok !== false) {
    clearLiveRadioFallbackTimer()
    return detail
  }

  const cached = liveRadioCache.get(detail.id)
  if (!cached) {
    clearLiveRadioFallbackTimer()
    return detail
  }

  const age = Date.now() - cached.capturedAt
  if (age >= RADIO_LIVE_GRACE_MS) {
    clearLiveRadioFallbackTimer()
    return detail
  }

  scheduleLiveRadioFallback(detail, RADIO_LIVE_GRACE_MS - age)
  return mergeLiveRadioFields(detail, cached.radio)
}

const selectedSimOperatorDisplay = computed(() => {
  const d = selectedDevice.value
  if (!d) return '--'
  const spn = normalizeSPN(d?.modem?.native_spn)
  const pnn = pnnNameFromOPL(d?.modem) || firstPNNName(d?.modem?.pnn)
  const mccmnc = nativeMccMnc(d?.modem)
  if (spn) return formatNamedOperator(spn, mccmnc)
  if (pnn) return formatNamedOperator(pnn, mccmnc)
  return mccmnc ? formatMccMncOperator(mccmnc) : '--'
})

const selectedSimOperatorCountryCode = computed(() => {
  const code = nativeMccMnc(selectedDevice.value?.modem)
  return mccMncCountryCode(mccMncIndex.value, code)
})

function formatBytesPerSecond(bps: unknown) {
  const v = Number(bps) || 0
  const units = ['B/s', 'KB/s', 'MB/s', 'GB/s']
  let val = v
  let i = 0
  while (val >= 1024 && i < units.length - 1) {
    val /= 1024
    i++
  }
  return `${val.toFixed(i === 0 ? 0 : 1)}${units[i]}`
}

function formatBytes(bytes: unknown) {
  const v = Number(bytes) || 0
  const units = ['B', 'KB', 'MB', 'GB']
  let val = v
  let i = 0
  while (val >= 1024 && i < units.length - 1) {
    val /= 1024
    i++
  }
  return `${val.toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}

function resetRollingTrafficWindow() {
  rollingTrafficWindow = []
  rollingMinuteRx.value = ''
  rollingMinuteTx.value = ''
}

function setRollingTrafficWindowStatus(value: string) {
  rollingTrafficWindow = []
  rollingMinuteRx.value = value
  rollingMinuteTx.value = value
}

function updateRollingTrafficWindow(rxDeltaBytes: unknown, txDeltaBytes: unknown, at = Date.now()) {
  const cutoff = at - realtimeTrafficWindowMs
  rollingTrafficWindow = rollingTrafficWindow.filter(sample => sample.at >= cutoff)
  rollingTrafficWindow.push({
    at,
    rxBytes: Math.max(0, Number(rxDeltaBytes) || 0),
    txBytes: Math.max(0, Number(txDeltaBytes) || 0)
  })

  let rxBytes = 0
  let txBytes = 0
  for (const sample of rollingTrafficWindow) {
    rxBytes += sample.rxBytes
    txBytes += sample.txBytes
  }
  rollingMinuteRx.value = formatBytes(rxBytes)
  rollingMinuteTx.value = formatBytes(txBytes)
}

function updateTrafficSpeedFromSelected() {
  const d = selectedDetail.value
  if (!d || !d.network_connected || !d.traffic_raw || d.traffic_meta?.status !== 'ok') {
    trafficSpeedRx.value = ''
    trafficSpeedTx.value = ''
    resetRollingTrafficWindow()
    return
  }
  if (Date.now() < realtimeTrafficActiveUntil.value) {
    return
  }
  const rx = Number(d.traffic_raw?.bytes_received ?? 0)
  const tx = Number(d.traffic_raw?.bytes_sent ?? 0)
  trafficSpeedRx.value = formatBytesPerSecond(Math.max(0, rx) / 60)
  trafficSpeedTx.value = formatBytesPerSecond(Math.max(0, tx) / 60)
  resetRollingTrafficWindow()
}

function handleRealtimeTrafficEvent(data: RealtimeTrafficSnapshot) {
  if (!data || data.device_id !== selectedId.value) return

  realtimeTrafficActiveUntil.value = Date.now() + 2500
  if (data.status === 'ok') {
    trafficSpeedRx.value = formatBytesPerSecond(Math.max(0, Number(data.rx_bps) || 0))
    trafficSpeedTx.value = formatBytesPerSecond(Math.max(0, Number(data.tx_bps) || 0))
    updateRollingTrafficWindow(data.rx_delta_bytes, data.tx_delta_bytes)
    return
  }
  if (data.status === 'waiting_sample') {
    trafficSpeedRx.value = '等待采样'
    trafficSpeedTx.value = '等待采样'
    setRollingTrafficWindowStatus('等待采样')
    return
  }
  if (data.status === 'reset') {
    trafficSpeedRx.value = formatBytesPerSecond(0)
    trafficSpeedTx.value = formatBytesPerSecond(0)
    setRollingTrafficWindowStatus(formatBytes(0))
    return
  }
  trafficSpeedRx.value = '采样中断'
  trafficSpeedTx.value = '采样中断'
  setRollingTrafficWindowStatus('采样中断')
}

function resetDeviceTrafficAnalysis() {
  if (trafficAbort) {
    trafficAbort.abort()
    trafficAbort = null
  }
  deviceAnalysis.value = createEmptyTrafficAnalysis()
  deviceAnalysisLoading.value = false
  deviceAnalysisError.value = null
  deviceAnalysisLastOkAt.value = null
}

async function fetchDeviceTrafficAnalysis(id = selectedDetail.value?.id || selectedId.value) {
  if (selectedTerminal.value) return
  const detail = selectedDetail.value
  const deviceID = String(id || '').trim()
  if (!deviceID) {
    resetDeviceTrafficAnalysis()
    return
  }
  if (detail?.id === deviceID && !detail.network_connected) {
    resetDeviceTrafficAnalysis()
    return
  }

  if (trafficAbort) trafficAbort.abort()
  const controller = new AbortController()
  trafficAbort = controller
  deviceAnalysisLoading.value = true
  deviceAnalysisError.value = null

  const result = await trafficService.getAnalysis(deviceAnalysisRange.value, deviceID, controller.signal)
  if (trafficAbort !== controller) return

  if (!result.ok) {
    if (result.error.code !== 'ERR_CANCELED') {
      deviceAnalysis.value = createEmptyTrafficAnalysis()
      deviceAnalysisError.value = result.error
    }
    trafficAbort = null
    deviceAnalysisLoading.value = false
    return
  }

  deviceAnalysis.value = result.data
  deviceAnalysisLastOkAt.value = Date.now()
  trafficAbort = null
  deviceAnalysisLoading.value = false
}

function clearSelectedDetail() {
  clearLiveRadioFallbackTimer()
  selectedDetail.value = null
  updateTrafficSpeedFromSelected()
}

function emptyResponseError(resource: string, url: string): AppError {
  return {
    message: `${resource}响应为空`,
    method: 'GET',
    url
  }
}

async function fetchSelectedDetail(id: string): Promise<LoadOutcome> {
  const deviceID = String(id || '').trim()
  if (!deviceID) {
    clearSelectedDetail()
    detailError.value = null
    detailLoading.value = false
    return { status: 'ok' }
  }

  if (selectedDetail.value?.id !== deviceID) clearSelectedDetail()
  detailError.value = null
  detailLoading.value = true
  if (detailAbort) detailAbort.abort()
  const controller = new AbortController()
  detailAbort = controller
  const result = await devicesStore.fetchDetail(deviceID, controller.signal)
  if (detailAbort !== controller || selectedId.value !== deviceID) {
    return { status: 'stale' }
  }
  detailAbort = null
  detailLoading.value = false

  if (!result.ok) {
    if (result.error.code === 'ERR_CANCELED') return { status: 'stale' }
    if (result.error.status === 404) {
      clearSelectedDetail()
      detailError.value = null
      if (selectedId.value === deviceID) selectedId.value = ''
      return { status: 'ok' }
    }
    clearSelectedDetail()
    detailError.value = result.error
    return { status: 'failed', error: result.error }
  }

  const detail = result.data as DeviceOverviewItem | null
  if (!detail) {
    clearSelectedDetail()
    detailError.value = null
    if (selectedId.value === deviceID) selectedId.value = ''
    return { status: 'ok' }
  }

  selectedDetail.value = resolveDetailForDisplay(detail)
  updateTrafficSpeedFromSelected()
  return { status: 'ok' }
}

async function syncEditConfigFromSelected(force = false) {
  const id = String(selectedId.value || '').trim()
  if (!force && editDirty.value && editConfigDeviceId.value === id) return
  const requestToken = configRequestScope.begin(id)
  editConfig.value = null
  editConfigDeviceId.value = id
  editBaseline.value = ''
  editDirty.value = false
  configError.value = null
  configLoading.value = Boolean(id)
  if (!id) {
    return
  }

  try {
    const result = await devicesStore.fetchConfig(id)
    if (!configRequestScope.isCurrent(requestToken, selectedId.value)) return
    if (!result.ok) {
      configError.value = result.error
      return
    }
    if (!result.data) {
      configError.value = emptyResponseError('设备配置', `/devices/${id}/config`)
      return
    }
    editConfig.value = JSON.parse(JSON.stringify(result.data)) as DeviceConfigDTO

    if (!editConfig.value.device_backend) {
      editConfig.value.device_backend = 'at'
    }
    editBaseline.value = JSON.stringify(editConfig.value)
    editDirty.value = false
  } catch (error: unknown) {
    if (configRequestScope.isCurrent(requestToken, selectedId.value)) {
      configError.value = toAppError(error)
    }
  } finally {
    if (configRequestScope.isCurrent(requestToken, selectedId.value)) {
      configLoading.value = false
    }
  }
}

watch(
  editConfig,
  (v) => {
    if (!v) {
      editDirty.value = false
      editBaseline.value = ''
      return
    }
    const cur = JSON.stringify(v)
    if (!editBaseline.value) {
      editBaseline.value = cur
      editDirty.value = false
      return
    }
    editDirty.value = cur !== editBaseline.value
  },
  { deep: true }
)

async function fetchCardPolicy(iccid: string | undefined) {
  const cardID = String(iccid || '').trim()
  const requestToken = cardPolicyRequestScope.begin(cardID)
  cardPolicy.value = null
  cardPolicyError.value = null
  cardPolicyLoading.value = Boolean(cardID)
  if (!cardID) return

  try {
    const result = await cardsService.getPolicy(cardID, selectedTerminal.value || undefined)
    const currentCardID = String(selectedDetail.value?.modem?.iccid || '').trim()
    if (!cardPolicyRequestScope.isCurrent(requestToken, currentCardID)) return
    if (!result.ok) {
      cardPolicyError.value = result.error
      return
    }
    cardPolicy.value = result.data
  } catch (error: unknown) {
    const currentCardID = String(selectedDetail.value?.modem?.iccid || '').trim()
    if (cardPolicyRequestScope.isCurrent(requestToken, currentCardID)) {
      cardPolicyError.value = toAppError(error)
    }
  } finally {
    const currentCardID = String(selectedDetail.value?.modem?.iccid || '').trim()
    if (cardPolicyRequestScope.isCurrent(requestToken, currentCardID)) {
      cardPolicyLoading.value = false
    }
  }
}

// 卡策略热切换后：刷新卡策略 + 概览详情（让概览即时反映网络/VoWiFi/飞行模式面板切换）
async function onCardPolicyChanged() {
  await Promise.all([
    fetchCardPolicy(selectedDetail.value?.modem?.iccid),
    refreshSelectedDetailOnly()
  ])
}

watch(
  () => selectedDetail.value?.modem?.iccid,
  (iccid) => { void fetchCardPolicy(iccid) },
  { immediate: true }
)

async function fetchAll() {
  if (!selectedTerminalOnline.value) return
  loading.value = true
  loadError.value = null
  listAbort?.abort()
  const request = new AbortController()
  listAbort = request
  try {
    const prevSelected = selectedId.value
    const listResult = await devicesStore.fetchList(request.signal, selectedTerminal.value, true)
    if (request.signal.aborted || request !== listAbort) return
    if (!listResult.ok) throw new Error(listResult.error.message)
    devices.value = listResult.data.devices as DeviceMgmtListItem[]
    railIdentitiesByTerminal.set(selectedTerminal.value, devices.value)
    if (!listResult.data.snapshotStale) loadLastOkAt.value = Date.now()
    applyRouteSelection()

    const selectableIds = devices.value
      .filter(item => item.id === selectedId.value || !isDeviceMissing(item))
      .map(item => item.id)
    const nextSelected = firstRemainingDeviceId(selectableIds, selectedId.value)
    if (nextSelected !== selectedId.value) {
      selectedId.value = nextSelected
    }
    if (selectedId.value) {
      hasAutoSelected.value = true
    }
    
    // 如果之前没有选中的id或者这次选中改变了，则加载详情
    const selectionChanged = prevSelected !== selectedId.value || (selectedDetail.value?.id || '') !== selectedId.value
    if (selectionChanged) {
      await fetchSelectedDetail(selectedId.value)
    }
    if (request === listAbort && (selectionChanged || !editConfig.value)) await syncEditConfigFromSelected()
  } catch (e: unknown) {
    const err = toAppError(e)
    if (request !== listAbort || err.code === 'ERR_CANCELED') return
    loadError.value = {
      message: err.message || '加载设备信息失败',
      status: err.status,
      method: err.method,
      url: err.url
    }
  } finally {
    if (request === listAbort) loading.value = false
  }
}

async function refreshListOnly() {
  try {
    const prevSelected = selectedId.value
    if (listAbort) listAbort.abort()
    listAbort = new AbortController()
    const request = listAbort
    const listResult = await devicesStore.fetchList(request.signal, selectedTerminal.value, true)
    if (request.signal.aborted || request !== listAbort) return
    if (!listResult.ok) throw new Error(listResult.error.message)
    devices.value = listResult.data.devices as DeviceMgmtListItem[]
    railIdentitiesByTerminal.set(selectedTerminal.value, devices.value)
    loadError.value = null
    if (!listResult.data.snapshotStale) loadLastOkAt.value = Date.now()
    // 自动刷新时如果当前选中的设备突然不在列表中，不要强行将其重置。
    // 这可以避免正在配置某设备时，因为网络或拔插一秒钟的掉线导致系统强制关闭当前配置并把页面顶上去拉回到第一项。
    if (!hasAutoSelected.value && !selectedId.value) {
      selectedId.value = devices.value.find(item => !isDeviceMissing(item))?.id || ''
      hasAutoSelected.value = !!selectedId.value
    }
    const selectedStillExists = selectedId.value
      ? devices.value.some(d => d.id === selectedId.value)
      : false
    if (selectedId.value && !selectedStillExists && devices.value.length === 0) {
      selectedId.value = ''
    }
    const selectionChanged = prevSelected !== selectedId.value || (selectedDetail.value?.id || '') !== selectedId.value
    if (selectionChanged) {
      await fetchSelectedDetail(selectedId.value)
      await syncEditConfigFromSelected()
    }
    listPollFailCount.value = 0
    listPollWarned.value = false
  } catch (e: unknown) {
    const err = toAppError(e)
    if (err.code === 'ERR_CANCELED') return
    listPollFailCount.value += 1
    debugCollector.recordApiError(e)
    if (listPollFailCount.value >= 3 && !listPollWarned.value) {
      listPollWarned.value = true
      ElMessage.warning('设备列表刷新异常，已自动降低刷新频率')
    }
    throw e
  }
}

async function refreshSelectedDetailOnly() {
  if (!selectedId.value) return
  try {
    const outcome = await fetchSelectedDetail(selectedId.value)
    if (outcome.status === 'stale') return
    if (outcome.status === 'failed') throw outcome.error
    detailPollFailCount.value = 0
    detailPollWarned.value = false
  } catch (e: unknown) {
    const err = toAppError(e)
    if (err.code === 'ERR_CANCELED') return
    detailPollFailCount.value += 1
    debugCollector.recordApiError(e)
    if (detailPollFailCount.value >= 3 && !detailPollWarned.value) {
      detailPollWarned.value = true
      ElMessage.warning('设备详情刷新异常，已自动降低刷新频率')
    }
    throw e
  }
}

function retrySelectedDetail() {
  void refreshSelectedDetailOnly().catch(() => {})
}

function retryCardPolicy() {
  void fetchCardPolicy(selectedDetail.value?.modem?.iccid)
}

function retryConfig() {
  void syncEditConfigFromSelected(true)
}

async function refreshDeviceViews() {
  await Promise.all([refreshSelectedDetailOnly(), refreshListOnly()])
}

function scheduleRefreshDeviceViews(delayMs: number) {
  window.setTimeout(() => {
    void refreshDeviceViews().catch(() => {})
  }, delayMs)
}

async function selectDevice(id: string) {
  const next = String(id || '').trim()
  if (!next) return
  if (selectedId.value === next && selectedDetail.value) return
  selectedId.value = next
  hasAutoSelected.value = true
  void router.replace({
    name: 'Devices',
    query: {
      ...route.query,
      device: next,
      tab: activeTab.value
    }
  })
  await Promise.all([fetchSelectedDetail(next), syncEditConfigFromSelected()])
}

watch(
  () => [route.query.device, route.query.tab],
  () => {
    const selectionChanged = applyRouteSelection()
    if (!selectionChanged) return
    void Promise.all([
      fetchSelectedDetail(selectedId.value),
      syncEditConfigFromSelected()
    ])
  }
)

async function rotateIP() {
  const id = String(selectedId.value || '').trim()
  if (!id) return
  if (!selectedListItem.value?.network_connected) {
    ElMessage.warning('设备网络未连接，请先启动网络')
    return
  }
  const confirmed = await ElMessageBox.confirm(
    `确定对设备 ${id} 执行 IP 轮换？`,
    '确认操作',
    { confirmButtonText: '立即轮换', cancelButtonText: '取消', type: 'warning' }
  ).then(() => true).catch(() => false)
  if (!confirmed) return

  rotating.value = true
  try {
    const result = await devicesService.rotateIP(id)
    if (!result.ok) throw new Error(result.error.message || '轮换失败')
    ElMessage.success('轮换请求已发送')
    await refreshDeviceViews()
    scheduleRefreshDeviceViews(1500)
  } catch (e: unknown) {
    const err = toAppError(e)
    ElMessage.error(err.message || '轮换失败')
  } finally {
    rotating.value = false
  }
}

async function reconnectVoWiFi() {
  const id = String(selectedId.value || '').trim()
  if (!id) return
  const confirmed = await ElMessageBox.confirm(
    `确定对设备 ${id} 发起 VoWiFi 环境的重新连接拨号？这将在后台重新注册 IMS 链路。`,
    '重连 VoWiFi',
    { confirmButtonText: '确定重连', cancelButtonText: '取消', type: 'info' }
  ).then(() => true).catch(() => false)
  if (!confirmed) return

  reconnectingVoWiFi.value = true
  try {
    const result = await devicesService.reconnectVoWiFi(id)
    if (!result.ok) throw new Error(result.error.message || '重连请求失败')
    ElMessage.success('已触发重连指令，VoWiFi 服务正在重启...')
    void refreshDeviceViews().catch(() => {})
    scheduleRefreshDeviceViews(4000)
  } catch (e: unknown) {
    const err = toAppError(e)
    ElMessage.error(err.message || '重连命令下发失败')
  } finally {
    reconnectingVoWiFi.value = false
  }
}

function openSelectedE911Websheet() {
  const device = selectedDevice.value
  if (device?.e911_setup_available && device.id === selectedId.value) {
    void openE911Websheet(device.id)
  }
}

const rebooting = ref(false)
async function rebootModem() {
  const id = String(selectedId.value || '').trim()
  if (!id) return
  const confirmed = await ElMessageBox.confirm(
    `确定对设备 ${id} 发送重启模组指令？设备将在此期间脱网和失联数秒。`,
    '确认重启',
    { confirmButtonText: '立即重启', cancelButtonText: '取消', type: 'warning' }
  ).then(() => true).catch(() => false)
  if (!confirmed) return

  rebooting.value = true
  try {
    const result = await devicesService.rebootModem(id)
    if (!result.ok) throw new Error(result.error.message || '指令下发失败')
    ElMessage.success('重启指令已送达，设备正在重新启动')
    void refreshDeviceViews().catch(() => {})
    // 稍微延迟查询，因为网络可能正在断开
    scheduleRefreshDeviceViews(5000)
  } catch (e: unknown) {
    const err = toAppError(e)
    ElMessage.error(err.message || '指令下发失败')
  } finally {
    rebooting.value = false
  }
}

// 手动触发设备重新扫描
async function rescanDevices() {
  rescanning.value = true
  try {
    const result = await devicesService.rescanAll(selectedTerminal.value)
    if (!result.ok) throw new Error(result.error.message || '重新扫描失败')
    ElMessage.success('设备重新扫描完成')
    await fetchAll()
  } catch (e: unknown) {
    const err = toAppError(e)
    ElMessage.error(err.message || '重新扫描失败')
  } finally {
    rescanning.value = false
  }
}

function openSms() {
  if (!selectedId.value) return
  router.push(`/sms?device=${selectedId.value}`)
}

async function saveConfig() {
  const id = String(selectedId.value || '').trim()
  if (!id || !editConfig.value) return

  const baseline = editBaseline.value
    ? JSON.parse(editBaseline.value) as DeviceConfigDTO
    : null
  const previousBackend = String(baseline?.device_backend || '').toLowerCase()
  const nextBackend = String(editConfig.value.device_backend || '').toLowerCase()
	const switchingBackend = isManagedDeviceBackendSwitch(previousBackend, nextBackend)
  if (switchingBackend) {
    const confirmed = await ElMessageBox.confirm(
      `确定将设备 ${id} 从 ${previousBackend.toUpperCase()} 切换为 ${nextBackend.toUpperCase()}？模组会重启并短暂离线。`,
      '切换设备运行模式',
      { confirmButtonText: '确认切换', cancelButtonText: '取消', type: 'warning' }
    ).then(() => true).catch(() => false)
    if (!confirmed) return
  }

  saving.value = true
  try {
    const result = await devicesService.updateConfig(id, editConfig.value)
    if (!result.ok) throw new Error(result.error.message || '保存失败')
	if (result.data.backendSwitch?.workerStarted) {
	  ElMessage.success(`设备已切换为 ${result.data.backendSwitch.targetBackend.toUpperCase()} 并重新上线`)
	} else if (result.data.warning) {
      ElMessage.warning(result.data.warning)
    } else if (result.data.requiresRestart) {
      ElMessage.warning('配置已保存，但部分变更需要重启服务后生效')
    } else {
      ElMessage.success('配置已保存')
    }
    editDirty.value = false
    editBaseline.value = JSON.stringify(editConfig.value)
    await Promise.all([refreshListOnly(), refreshSelectedDetailOnly()])
    await syncEditConfigFromSelected(true)
  } catch (e: unknown) {
    const err = toAppError(e)
    ElMessage.error(err.message || '保存失败')
  } finally {
    saving.value = false
  }
}

async function retrySIMPin() {
  const id = String(selectedId.value || '').trim()
  if (!id) return
  if (editDirty.value) {
    ElMessage.warning('请先保存 SIM PIN 环境变量配置，再重新尝试')
    return
  }
  const confirmed = await ElMessageBox.confirm(
    '此操作会解除当前 SIM 的 PIN 安全锁并重新初始化读卡器。如果 PIN 仍不正确，可能消耗一次剩余尝试次数。',
    '重新尝试 SIM PIN',
    { confirmButtonText: '确认重新尝试', cancelButtonText: '取消', type: 'warning' }
  ).then(() => true).catch(() => false)
  if (!confirmed) return

  retryingPIN.value = true
  try {
    const result = await devicesService.retrySIMPin(id)
    if (!result.ok) throw new Error(result.error.message || '重新尝试失败')
    ElMessage.success('已重新初始化读卡器并尝试验证当前 SIM PIN')
    await Promise.all([refreshListOnly(), refreshSelectedDetailOnly()])
  } catch (e: unknown) {
    const err = toAppError(e)
    ElMessage.error(err.message || '重新尝试 SIM PIN 失败')
  } finally {
    retryingPIN.value = false
  }
}

async function deleteDevice() {
  const id = String(selectedId.value || '').trim()
  if (!id) return
  const confirmed = await ElMessageBox.confirm(
    `确定删除设备 ${id} 的配置？删除后该设备将停止接管（代理/网络/AT）。`,
    '确认删除',
    { confirmButtonText: '删除', cancelButtonText: '取消', type: 'warning' }
  ).then(() => true).catch(() => false)
  if (!confirmed) return

  deleting.value = true
  try {
    const result = await devicesService.deleteManaged(id)
    if (!result.ok) throw new Error(result.error.message || '删除失败')
    ElMessage.success('设备已删除')
    if (detailAbort) detailAbort.abort()
    detailError.value = null
    clearLiveRadioFallbackTimer()
    selectedDetail.value = null
    updateTrafficSpeedFromSelected()
    resetDeviceTrafficAnalysis()
    editConfig.value = null
    editBaseline.value = ''
    editDirty.value = false
    selectedId.value = ''
    hasAutoSelected.value = false
    const query = { ...route.query }
    delete query.device
    await router.replace({ name: 'Devices', query })
    await fetchAll()
  } catch (e: unknown) {
    const err = toAppError(e)
    ElMessage.error(err.message || '删除失败')
  } finally {
    deleting.value = false
  }
}

function openAddDialog() {
  addTerminal.value = selectedTerminal.value
  discovered.value = []
  addDialogOpen.value = true
  addSelected.value = null
  addConfig.value = {
    id: '',
    name: '',
    interface: '',
    modem_imei: '',
    usb_path: '',
    esim_transport: 'at',
    at_port: '',
    control_device: '',
    device_backend: 'at'
  }
  refreshDiscoveredForAdd()
}

async function refreshDiscoveredForAdd() {
  const version = ++addDiscoveryVersion
  const terminalID = addTerminal.value
  const isCurrent = () => version === addDiscoveryVersion && addDialogOpen.value && terminalID === addTerminal.value
  discovering.value = true
  try {
    const result = await devicesStore.fetchDiscovered(terminalID)
    if (!isCurrent()) return
    if (result.ok) {
      discovered.value = result.data.devices
      const pcscError = result.data.pcscError
      if (pcscError && !isPCSCServiceUnavailable(pcscError)) {
        ElMessage.warning(`PC/SC 读卡器探测失败: ${pcscError}`)
      }
    } else {
      ElMessage.error(result.error.message)
    }
  } catch (error) {
    if (isCurrent()) ElMessage.error(error instanceof Error ? error.message : String(error))
  } finally {
    if (version === addDiscoveryVersion) discovering.value = false
  }
}

function applyDiscoveredToAddConfig(d: DiscoveredDevice | null) {
  if (!d) return
  if (!String(addConfig.value.id || '').trim()) {
    addConfig.value.id = suggestedAddDeviceId(d, managedDeviceIds.value)
  }
  addConfig.value.interface = d.net_interface || ''
  addConfig.value.at_port = d.at_port || ''
  addConfig.value.control_device = d.control_path || ''
  addConfig.value.modem_imei = d.imei || ''
  addConfig.value.usb_path = d.usb_path || ''

  const mode = String(d.mode || '').toLowerCase()
  if (mode === 'pcsc' || d.hardware_kind === 'pcsc') {
    addConfig.value.device_backend = 'pcsc'
    addConfig.value.esim_transport = 'pcsc'
    addConfig.value.pcsc_reader_name = d.reader_name || d.control_path || ''
    addConfig.value.pcsc_usb_path = d.usb_path || ''
    addConfig.value.modem_imei = ''
  } else if (mode === 'mbim') {
    addConfig.value.device_backend = 'mbim'
  } else if (isWwanQmiControlPath(d.control_path) || (mode === 'qmi' && d.control_path)) {
    addConfig.value.device_backend = 'qmi'
  } else {
    addConfig.value.device_backend = 'at'
  }
}

function selectDiscoveredForAdd(d: DiscoveredDevice) {
  if (d.degraded) {
    ElMessage.warning(d.hardware_kind === 'pcsc' ? '读卡器内没有可用卡片' : '暂未验证到该设备的 IMEI，无法添加')
    return
  }
  const previousSuggestion = suggestedAddDeviceId(addSelected.value, managedDeviceIds.value)
  if (addConfig.value.id.trim() === previousSuggestion) {
    addConfig.value.id = suggestedAddDeviceId(d, managedDeviceIds.value)
  }
  addSelected.value = d
  applyDiscoveredToAddConfig(d)
}

async function addDevice() {
  addSaving.value = true
  try {
    if (!addSelected.value) {
      ElMessage.warning('请选择一个未配置设备')
      return
    }
    applyDiscoveredToAddConfig(addSelected.value)
    if (addDeviceIdError.value) return
    const result = await devicesService.addManaged(addConfig.value, addTerminal.value)
    if (!result.ok) throw new Error(result.error.message || '添加失败')
    const warning = result.data.warning
    const started = result.data.started
    if (warning) {
      ElMessage.warning(warning)
    } else if (started === true) {
      ElMessage.success('设备已添加并开始接管')
    } else {
      ElMessage.success('设备配置已添加')
    }
    addDialogOpen.value = false
    await fetchAll()
  } catch (e: unknown) {
    const err = toAppError(e)
    ElMessage.error(err.message || '添加失败')
  } finally {
    addSaving.value = false
  }
}

function refreshCurrentDeviceTrafficAnalysis() {
  const detail = selectedDetail.value
  if (!detail?.id) {
    resetDeviceTrafficAnalysis()
    return
  }
  void fetchDeviceTrafficAnalysis(detail.id)
}

function handleDeviceTrafficRangeChange(range: TrafficRange) {
  if (deviceAnalysisRange.value === range) return
  deviceAnalysisRange.value = range
  refreshCurrentDeviceTrafficAnalysis()
}

watch(
  selectedId,
  (nextID, prevID) => {
    if (nextID !== prevID) {
      clearLiveRadioFallbackTimer()
      resetDeviceTrafficAnalysis()
    }
  }
)

watch(
  () => selectedDetail.value?.id || '',
  (nextID) => {
    if (nextID) {
      void fetchDeviceTrafficAnalysis(nextID)
    }
  }
)

watch(
  () => selectedDetail.value?.network_connected,
  (connected, prevConnected) => {
    const detail = selectedDetail.value
    if (!detail?.id) return
    if (!connected) {
      resetDeviceTrafficAnalysis()
      return
    }
    if (prevConnected === false && connected === true) {
      void fetchDeviceTrafficAnalysis(detail.id)
    }
  }
)

watch(activeTab, (tab, prevTab) => {
  if (tab === 'overview' && prevTab !== 'overview') {
    refreshCurrentDeviceTrafficAnalysis()
  }
})

onMounted(() => {
  void refreshNetworkTerminals()
  getMccMncIndex().then(index => {
    mccMncIndex.value = index
  }).catch(() => {})
})

onBeforeUnmount(() => {
  railIdentityRequest?.abort()
  if (listAbort) listAbort.abort()
  if (detailAbort) detailAbort.abort()
  if (trafficAbort) trafficAbort.abort()
  clearLiveRadioFallbackTimer()
})

// 由于 SSE 只订阅当前选中的单设备详情，恢复列表的低频拉取（无 IPC 开销）以同步左右设备增减和状态跳变。
usePollingScheduler(refreshNetworkTerminals, 15000, { immediate: false, maxIntervalMs: 60000 })
watch(selectedTerminalOnline, (online) => {
  if (online && selectedTerminal.value && !loading.value) void fetchAll()
  if (!online && selectedTerminal.value) {
    listAbort?.abort()
    detailAbort?.abort()
    listAbort = null
    loading.value = false
    devices.value = []
    deviceLimit.value = 0
    selectedId.value = ''
    clearSelectedDetail()
  }
})
const listEnabled = computed(() => !loading.value && selectedTerminalOnline.value)
usePollingScheduler(refreshListOnly, 15000, {
  enabled: listEnabled,
  maxIntervalMs: 120000,
  backgroundIntervalMs: 45000
})

type OverviewSSEPayload = { devices?: DeviceOverviewItem[] }

function handleOverviewEvent(data: OverviewSSEPayload) {
  if (!data?.devices || !data.devices.length) return

  const found = data.devices[0]
  const idx = devices.value.findIndex(d => d.id === found.id)
  if (idx !== -1) {
    if (devices.value[idx].modem?.iccid !== found.modem?.iccid || isDeviceMissing(found)) {
      devices.value[idx].rail_phone = undefined
    }
    Object.assign(devices.value[idx], found)
    devices.value = [...devices.value]
  }

  if (selectedId.value === found.id) {
    selectedDetail.value = resolveDetailForDisplay(found as any)
    detailError.value = null
    detailLoading.value = false
    updateTrafficSpeedFromSelected()
  }

  loading.value = false
}

let overviewStream: ReturnType<typeof useEventStream<OverviewSSEPayload>> | null = null

function setupSSE() {
  if (overviewStream) {
    overviewStream.disconnect()
    overviewStream = null
  }
  realtimeTrafficActiveUntil.value = 0
  trafficSpeedRx.value = ''
  trafficSpeedTx.value = ''
  resetRollingTrafficWindow()

  const id = selectedId.value
  if (!id || selectedTerminal.value) {
    return
  }

  overviewStream = useEventStream<OverviewSSEPayload>({
    path: `/devices/${id}/overview/stream`,
    eventName: 'overview',
    reconnectDelayMs: 3000,
    parse: (payload: string) => JSON.parse(payload) as OverviewSSEPayload,
    onEvent: handleOverviewEvent,
    onRawEvent: (eventName: string, payload: string) => {
      if (eventName !== 'traffic') return
      try {
        handleRealtimeTrafficEvent(JSON.parse(payload) as RealtimeTrafficSnapshot)
      } catch {
        // Ignore a malformed realtime frame without tearing down the overview stream.
      }
    }
  })

  void overviewStream.connect()
}

watch(selectedId, () => {
  setupSSE()
})

onMounted(() => {
  setupSSE()
})

onBeforeUnmount(() => {
  overviewStream?.disconnect()
})

const remoteDetailPolling = computed(() => Boolean(selectedTerminal.value && selectedId.value && selectedTerminalOnline.value))
usePollingScheduler(refreshSelectedDetailOnly, 10000, {
  enabled: remoteDetailPolling,
  immediate: false,
  maxIntervalMs: 45000
})

usePollingScheduler(async () => {
  if (activeTab.value !== 'overview') return
  if (!selectedDetail.value?.id || !selectedDetail.value.network_connected) return
  await fetchDeviceTrafficAnalysis(selectedDetail.value.id)
}, 60000, {
  immediate: false,
  maxIntervalMs: 300000,
  backgroundIntervalMs: 120000
})
</script>

<template>
  <div class="app-page devices-page">
    <div class="device-action-row">
      <div class="device-page-heading">
        <span>DEVICE MANAGEMENT</span>
        <h1>{{ t('devices.title') }}</h1>
        <p>集中查看线路状态，并管理 SIM、eSIM 与连接配置</p>
      </div>
      <div class="device-global-actions">
        <el-select
          v-if="networkTerminals.length"
          :model-value="selectedTerminal || (localCardsEnabled ? 'local' : '')"
          aria-label="选择插卡终端"
          class="device-terminal-select"
          @change="changeTerminal($event === 'local' ? '' : $event)"
        >
          <el-option v-if="localCardsEnabled" label="主机插卡" value="local" />
          <el-option
            v-for="terminal in networkTerminals"
            :key="terminal.id"
            :label="terminal.online ? terminal.name : `${terminal.name} · 离线`"
            :value="terminal.id"
          />
        </el-select>
        <el-button
          class="device-missing-filter"
          :type="statusFilter === 'missing' ? 'primary' : missingDeviceCount > 0 ? 'warning' : 'default'"
          :aria-pressed="statusFilter === 'missing'"
          :disabled="loading || !selectedTerminalOnline"
          plain
          @click="toggleMissingDevices"
        >
          <el-icon><Sim24Regular /></el-icon>
          {{ loading || !selectedTerminalOnline ? t('devices.missingDevices') : t('devices.missingCount', { count: missingDeviceCount }) }}
        </el-button>
        <RefreshButton :loading="loading" @click="selectedTerminalOnline ? fetchAll() : refreshNetworkTerminals()" />
        <el-button @click="rescanDevices" :loading="rescanning" :disabled="!selectedTerminalOnline" class="ui-glass-border !border-0">
          <el-icon><ArrowSync24Regular /></el-icon>
          {{ t('devices.rescan') }}
        </el-button>
        <el-button type="primary" :disabled="!selectedTerminalOnline" @click="openAddDialog" class="!border-0">
          <el-icon><Add24Regular /></el-icon>
          {{ t('devices.add') }}
        </el-button>
      </div>
    </div>

    <ErrorState
      v-if="loadError"
      class="mb-6"
      :title="t('devices.loadFailed')"
      :message="loadError.message"
      :status-code="loadError.status"
      :request-method="loadError.method"
      :request-url="loadError.url"
      :last-success-at="loadLastOkAt"
      :retry-text="t('common.retry')"
      @retry="fetchAll"
    />

    <button
      v-if="selectedOverview?.e911_setup_available"
      type="button"
      class="mobile-e911-shortcut"
      :disabled="e911Starting"
      :aria-label="selectedE911Copy.ariaLabel"
      @click="openSelectedE911Websheet"
    >
      <span class="mobile-e911-shortcut-icon" aria-hidden="true"><Location24Regular /></span>
      <span class="mobile-e911-shortcut-copy">
        <strong>{{ selectedE911Copy.title }}</strong>
        <small>{{ selectedE911Copy.detail }}</small>
      </span>
      <span class="mobile-e911-shortcut-action">{{ e911Starting ? '打开中…' : selectedE911Copy.compactAction }}</span>
    </button>

    <div class="devices-layout">
      <DeviceListPanel
        :loading="loading"
        :query="query"
        :status-filter="statusFilter"
        :sort-key="sortKey"
        :sort-dir="sortDir"
        :selected-id="selectedId"
        :filtered-devices="filteredDevices"
        :repeated-imei-suffixes="repeatedRailSuffixes"
        :device-count="devices.length"
        :device-limit="deviceLimit"
        @update:query="query = $event"
        @update:status-filter="statusFilter = $event"
        @update:sort-key="sortKey = $event"
        @update:sort-dir="sortDir = $event"
        @select-device="selectDevice"
      />

      <main v-if="selectedDevice" class="device-workspace">
        <section class="device-workspace-shell ui-card">
          <DeviceDetailHeader
            :device="selectedDevice"
            :rail-imei="deviceIMEI(selectedListItem)"
            :terminal-id="selectedTerminal || undefined"
            :rotating="rotating"
            :rebooting="rebooting"
            :reconnecting="reconnectingVoWiFi"
            :sim-operator-display="selectedSimOperatorDisplay"
            :sim-operator-country-code="selectedSimOperatorCountryCode"
            @open-sms="openSms"
            @rotate-ip="rotateIP"
            @reboot-modem="rebootModem"
            @reconnect-vowifi="reconnectVoWiFi"
          />
          <div class="device-workspace-surface">
            <p v-if="isDeviceMissing(selectedListItem || selectedDevice)" class="device-missing-note" role="status">
              {{ t('devices.missingDetail') }}
            </p>
            <el-tabs v-model="activeTab" class="device-detail-tabs">
              <el-tab-pane :label="t('devices.overview')" name="overview">
              <div class="space-y-6">
                <DeviceOverviewTab
                  :device="selectedOverview"
                  :sim-operator-display="selectedSimOperatorDisplay"
                  :sim-operator-country-code="selectedSimOperatorCountryCode"
                  :traffic-speed-rx="trafficSpeedRx"
                  :traffic-speed-tx="trafficSpeedTx"
                  :traffic-minute-rx="rollingMinuteRx"
                  :traffic-minute-tx="rollingMinuteTx"
                  :e911-starting="e911Starting"
                  @setup-e911="openSelectedE911Websheet"
                />
                <TrafficAnalysisPanel
                  v-if="!selectedTerminal"
                  :analysis="deviceAnalysis"
                  :loading="deviceAnalysisLoading"
                  :error="deviceAnalysisError"
                  :last-ok-at="deviceAnalysisLastOkAt"
                  :range="deviceAnalysisRange"
                  mode="device"
                  title="当前设备流量分析"
                  subtitle="数据每分钟采样一次，按日/周/月聚合"
                  :disabled="!selectedDevice?.network_connected"
                  :device-label="selectedDevice?.name || selectedDevice?.id"
                  @update:range="handleDeviceTrafficRangeChange"
                  @refresh="refreshCurrentDeviceTrafficAnalysis"
                />
              </div>
            </el-tab-pane>
            <el-tab-pane :label="t('devices.esim')" name="esim" lazy>
              <DeviceEsimTab
                :key="selectedDevice.id"
                :terminal-id="selectedTerminal || undefined"
                :device-id="selectedDevice.id"
                :device-imei="selectedDevice.modem?.imei || ''"
                :is-active="activeTab === 'esim'"
                :device-online="selectedDevice.running === true"
                :device-recovering="isRecoveryPhase(selectedDevice.lifecycle_phase)"
              />
            </el-tab-pane>
            <el-tab-pane :label="t('devices.at')" name="at" lazy>
              <DeviceAtTab
                :device-id="selectedDevice.id"
                :backend-mode="selectedDevice.backend_mode"
                :at-port="selectedDevice.at_port"
                :running="selectedDevice.running"
              />
            </el-tab-pane>
            <el-tab-pane :label="t('devices.ussd')" name="ussd" lazy>
              <DeviceUssdTab :device-id="selectedDevice.id" />
            </el-tab-pane>
            <el-tab-pane :label="t('devices.policy')" name="card" lazy>
              <div v-if="cardPolicyLoading" class="tab-loading-state ui-panel-muted">
                <el-skeleton :rows="4" animated />
              </div>
              <ErrorState
                v-else-if="cardPolicyError"
                title="卡策略读取失败"
                :message="cardPolicyError.message"
                :status-code="cardPolicyError.status"
                :request-method="cardPolicyError.method"
                :request-url="cardPolicyError.url"
                retry-text="重新读取"
                @retry="retryCardPolicy"
              />
              <CardPolicyPanel
                v-else
                :device-id="selectedDevice.id"
                :iccid="selectedDetail?.modem?.iccid"
                :policy="cardPolicy"
                :terminal-id="selectedTerminal || undefined"
                :device-online="selectedDevice.running === true"
                :rf-lock="selectedDetail?.rf_lock"
                @policy-changed="onCardPolicyChanged"
              />
            </el-tab-pane>
            <el-tab-pane :label="t('devices.config')" name="config" lazy>
              <div v-if="configLoading" class="tab-loading-state ui-panel-muted">
                <el-skeleton :rows="5" animated />
              </div>
              <ErrorState
                v-else-if="configError"
                title="设备配置读取失败"
                :message="configError.message"
                :status-code="configError.status"
                :request-method="configError.method"
                :request-url="configError.url"
                retry-text="重新读取"
                @retry="retryConfig"
              />
              <DeviceConfigTab
                v-else
                :edit-config="editConfig"
                :device-status="selectedDetail"
                :terminal-id="selectedTerminal || undefined"
                :saving="saving"
                :deleting="deleting"
                :retrying-pin="retryingPIN"
                @save="saveConfig"
                @delete="deleteDevice"
                @retry-pin="retrySIMPin"
              />
              </el-tab-pane>
            </el-tabs>
          </div>
        </section>
      </main>

      <main v-else class="device-workspace">
        <DeviceDetailLoading v-if="loading || detailLoading" />
        <ErrorState
          v-else-if="detailError"
          title="设备详情读取失败"
          :message="detailError.message"
          :status-code="detailError.status"
          :request-method="detailError.method"
          :request-url="detailError.url"
          retry-text="重新读取"
          @retry="retrySelectedDetail"
        />
        <section v-else class="device-workspace-empty ui-card">
          <div class="device-workspace-empty-icon" aria-hidden="true">
            <el-icon><Sim24Regular /></el-icon>
          </div>
          <span>DEVICE WORKSPACE</span>
          <h2>{{ loadError ? '设备数据不可用' : !selectedTerminalOnline ? (selectedTerminal ? '插卡终端离线' : '等待插卡终端接入') : '等待设备接入' }}</h2>
          <p>{{ loadError ? '可点击刷新重试。' : !selectedTerminalOnline ? '终端连上后会自动加载设备。' : '添加或选择设备后，可在这里管理连接、eSIM 与终端' }}</p>
        </section>
      </main>
    </div>
  </div>

  <DeviceAddDialog
    v-model="addDialogOpen"
    :terminal-name="addTerminalName"
    :discovering="discovering"
    :unconfigured-discovered="addableDiscovered"
    :add-selected="addSelected"
    :add-config="addConfig"
    :id-error="addDeviceIdError"
    :add-saving="addSaving"
    @select-device="selectDiscoveredForAdd"
    @save="addDevice"
  />
  <CarrierWebsheetDialog
    v-model="e911WebsheetOpen"
    :websheet="e911Websheet"
    @done="finishE911Websheet"
  />
</template>

<style scoped>
.device-terminal-select { width: min(11rem, 100%); }
.devices-page {
  container-type: inline-size;
}

.mobile-e911-shortcut {
  display: none;
}

.tab-loading-state {
  min-height: 220px;
  padding: 28px;
  border-radius: var(--ui-radius-xl);
}

.device-action-row,
.device-global-actions {
  display: flex;
  align-items: center;
}

.device-action-row {
  min-height: 58px;
  margin-bottom: 14px;
  justify-content: space-between;
  gap: 12px;
}

.device-global-actions {
  flex-wrap: wrap;
  gap: 8px;
}

.device-page-heading span,
.device-workspace-empty > span {
  color: var(--ui-primary);
  font: 700 var(--ui-font-caption) "v-mono", ui-monospace, monospace;
  letter-spacing: .16em;
}

.device-page-heading h1 {
  margin: 3px 0 0;
  color: var(--ui-text);
  font-size: 22px;
  font-weight: 650;
  letter-spacing: -.02em;
}

.device-page-heading p {
  margin: 5px 0 0;
  color: var(--ui-text-muted);
  font-size: var(--ui-font-body-sm);
}

.device-global-actions {
  margin-left: auto;
  justify-content: flex-end;
}

.devices-layout {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  align-items: start;
  gap: 1rem;
}

@container (min-width: 980px) {
  .devices-layout {
    grid-template-columns: 248px minmax(0, 1fr);
  }
}

@container (max-width: 760px) {
  .device-action-row {
    align-items: flex-start;
    flex-direction: column;
  }

  .device-global-actions {
    width: 100%;
  }
}

.device-workspace {
  min-width: 0;
}

.device-workspace > .device-workspace-shell,
.device-workspace > .device-workspace-empty {
  animation: device-workspace-enter 240ms var(--ui-ease-out) both;
}

.device-workspace-shell {
  min-width: 0;
  overflow: hidden;
}

.device-workspace-surface {
  min-width: 0;
  padding: 0 20px 20px;
  overflow: hidden;
}

.device-detail-tabs :deep(.el-tabs__content) {
  overflow: visible;
}

.device-detail-tabs :deep(.el-tabs__header) {
  margin: 0 -20px 20px;
  padding: 0 20px;
  background: color-mix(in srgb, var(--ui-surface-strong) 72%, var(--ui-surface));
}

.device-missing-note {
  margin: 0;
  padding: 12px 20px;
  border-bottom: 1px solid var(--ui-border);
  color: var(--ui-warning);
  font-size: var(--ui-font-body-sm);
}

.device-detail-tabs :deep(.el-tabs__nav-wrap::after) {
  height: 1px;
  background: var(--ui-border);
}

.device-detail-tabs :deep(.el-tabs__item) {
  height: 52px;
  color: var(--ui-text-muted);
  font-size: 13px;
}

.device-detail-tabs :deep(.el-tabs__item.is-active) {
  color: var(--ui-primary);
  font-weight: 650;
}

.device-workspace-empty {
  min-height: 440px;
  padding: 48px 24px;
  display: flex;
  align-items: center;
  justify-content: center;
  flex-direction: column;
  text-align: center;
  background:
    linear-gradient(145deg, color-mix(in srgb, var(--ui-primary) 5%, transparent), transparent 42%),
    var(--ui-surface);
}

.device-workspace-empty-icon {
  width: 50px;
  height: 50px;
  margin-bottom: 18px;
  display: grid;
  place-items: center;
  border: 1px solid var(--ui-border);
  border-radius: var(--ui-radius-md);
  background: var(--ui-surface-strong);
  color: var(--ui-primary);
  font-size: 24px;
}

.device-workspace-empty h2 {
  margin: 8px 0 0;
  color: var(--ui-text);
  font-size: 20px;
  font-weight: 650;
}

.device-workspace-empty p {
  max-width: 360px;
  margin: 6px 0 0;
  color: var(--ui-text-muted);
  font-size: 12px;
}

.device-detail-tabs :deep(.el-tab-pane) {
  padding-bottom: 0.25rem;
}

@keyframes device-workspace-enter {
  from { opacity: 0; transform: translateY(8px); }
  to { opacity: 1; transform: translateY(0); }
}

@media (prefers-reduced-motion: reduce) {
  .device-workspace > .device-workspace-shell,
  .device-workspace > .device-workspace-empty {
    animation-name: device-workspace-fade;
  }

  @keyframes device-workspace-fade {
    from { opacity: 0; }
    to { opacity: 1; }
  }
}

@media (max-width: 760px) {
  .mobile-e911-shortcut {
    width: 100%;
    min-height: 66px;
    margin: 0 0 14px;
    padding: 10px 12px;
    display: grid;
    grid-template-columns: 36px minmax(0, 1fr) auto;
    align-items: center;
    gap: 10px;
    border: 1px solid color-mix(in srgb, var(--ui-warning) 42%, var(--ui-border));
    border-radius: var(--ui-radius-lg);
    background: var(--ui-warning-surface);
    color: var(--ui-text);
    text-align: left;
  }

  .mobile-e911-shortcut:disabled {
    cursor: wait;
    opacity: .72;
  }

  .mobile-e911-shortcut-icon {
    width: 36px;
    height: 36px;
    display: grid;
    place-items: center;
    border-radius: var(--ui-radius-md);
    background: color-mix(in srgb, var(--ui-warning) 18%, var(--ui-surface));
    color: var(--ui-warning);
  }

  .mobile-e911-shortcut-icon svg {
    width: 22px;
    height: 22px;
  }

  .mobile-e911-shortcut-copy {
    min-width: 0;
    display: grid;
    gap: 2px;
  }

  .mobile-e911-shortcut-copy strong {
    font-size: 13px;
    line-height: 1.35;
  }

  .mobile-e911-shortcut-copy small {
    color: var(--ui-text-muted);
    font-size: var(--ui-font-caption);
    line-height: 1.35;
  }

  .mobile-e911-shortcut-action {
    min-height: 36px;
    padding: 0 10px;
    display: inline-flex;
    align-items: center;
    border-radius: var(--ui-radius-sm);
    background: color-mix(in srgb, var(--ui-warning) 22%, var(--ui-surface));
    font-size: var(--ui-font-caption);
    font-weight: 700;
    white-space: nowrap;
  }

  .device-workspace-surface {
    padding: 0 12px 16px;
  }

  .device-workspace-empty {
    min-height: 300px;
  }

  .device-detail-tabs :deep(.el-tabs__header) {
    margin-right: -12px;
    margin-left: -12px;
    padding: 0 12px;
  }

  .device-detail-tabs :deep(.el-tabs__nav-wrap) {
    overflow-x: auto;
    scrollbar-width: none;
  }
}

@media (max-width: 420px) {
  .mobile-e911-shortcut {
    grid-template-columns: 34px minmax(0, 1fr);
  }

  .mobile-e911-shortcut-action {
    min-height: 38px;
    grid-column: 1 / -1;
    justify-content: center;
  }
}
</style>
