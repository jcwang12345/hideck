<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Loading } from '@element-plus/icons-vue'
import { useSMSStore } from '../stores/sms'
import { useAuthStore } from '../stores/auth'
import { usePollingScheduler } from '../composables/usePollingScheduler'
import { toAppError } from '../services/http'
import { resolveSmsThreadKey, type SmsThreadQueryParams } from '../services/sms'
import { fetchSmsMessageTarget, type SmsMessageTarget } from '../services/sms-message-target'
import { includeSmsTargetThread } from '../utils/smsMessageTarget'
import EmptyState from '../components/EmptyState.vue'
import ErrorState from '../components/ErrorState.vue'
import SmsDeviceRail from '../components/sms/SmsDeviceRail.vue'
import SmsThreadListPane from '../components/sms/SmsThreadListPane.vue'
import SmsConversationHeader from '../components/sms/SmsConversationHeader.vue'
import SmsMessageTimeline from '../components/sms/SmsMessageTimeline.vue'
import SmsComposer from '../components/sms/SmsComposer.vue'
import PhoneContactsDrawer from '../components/PhoneContactsDrawer.vue'
import type { DeviceMgmtListItem, SMSMessage } from '../types/api'
import type { NumberPoolResource } from '../types/admin-resources'
import { Delete24Regular, Person24Regular, Send24Regular } from '@vicons/fluent'
import 'vue-virtual-scroller/dist/vue-virtual-scroller.css'
import { formatDeviceDate } from '../utils/deviceTime'
import { createSmsConversationContext, createSmsDeviceChannels, smsDeviceLabel } from '../utils/smsPresentation'
import { isNearTimelineEnd } from '../utils/timelineFollow'
import {
  SMS_THREAD_PAGE_SIZE,
  mergeSmsThreadPages,
  threadAlreadyHasLatest
} from '../utils/smsThreadMessages'
import {
  chooseSmsPoolID,
  smsDispatchErrorMessage,
  smsPoolAvailableCount,
  smsPoolEnabled
} from '../utils/smsDispatch'

type SmsThread = {
  key: string
  imsi: string
  iccid: string
  peer: string
  deviceId?: string
  lastTs: number
  lastSmsId: number
  lastMessage: string
  lastDeviceName?: string
  localPhone?: string
  unreadCount: number
  peerLower: string
  lastMessageLower: string
}

const route = useRoute()
const router = useRouter()
const smsStore = useSMSStore()
const auth = useAuthStore()

const devices = ref<DeviceMgmtListItem[]>([])
const devicesLastOkAt = ref<number | null>(null)
const devicesError = ref<{ message: string; status?: number; method?: string; url?: string } | null>(null)

const loading = ref(false)
const threads = ref<SmsThread[]>([])
const messagesLastOkAt = ref<number | null>(null)
const messagesError = ref<{ message: string; status?: number; method?: string; url?: string } | null>(null)

const selectedDevice = ref<string>(auth.isAdmin && typeof route.query.device === 'string' ? route.query.device : 'all')
const selectedThreadKey = ref<string>(typeof route.query.contact === 'string' ? route.query.contact : '')
const targetMessageQuery = ref<unknown>(route.query.message)
const messageTarget = ref<SmsMessageTarget | null>(null)
const viewingTarget = computed(() => !!messageTarget.value && route.query.latest !== '1')
const searchQuery = ref('')

type SmsMobileStage = 'devices' | 'threads' | 'conversation'

const mobileStage = ref<SmsMobileStage>(
  selectedThreadKey.value || targetMessageQuery.value !== undefined
    ? 'conversation'
    : selectedDevice.value !== 'all'
      ? 'threads'
      : auth.isAdmin ? 'devices' : 'threads'
)

const smsPageRef = ref<HTMLElement | null>(null)
const smsPageWidth = ref(0)
const SMS_NARROW_BREAKPOINT = 980
let smsPageResizeObserver: ResizeObserver | null = null

function syncSmsPageWidth() {
  smsPageWidth.value = smsPageRef.value?.clientWidth || 0
}

function dateKey(timestamp: string) {
  return formatDeviceDate(timestamp, { fallback: '未知日期' })
}

const filteredThreads = computed(() => {
  const q = String(searchQuery.value || '').trim().toLowerCase()
  if (!q) return threads.value
  return threads.value.filter(t => {
    if (t.peerLower.includes(q)) return true
    if (t.localPhone?.includes(q)) return true
    return t.lastMessageLower.includes(q)
  })
})

const presentedThreads = computed(() => {
  return filteredThreads.value
})

const selectedThread = computed(() => {
  return threads.value.find(t => t.key === selectedThreadKey.value) || null
})

const loadingHistoryMore = ref(false)
const threadLoading = ref(false)
const threadMessages = ref<SMSMessage[]>([])
const threadHasMore = ref(false)

const canLoadMoreHistory = computed(() => {
  return !!selectedThread.value && threadHasMore.value
})

const selectedThreadGroups = computed(() => {
  if (!selectedThread.value) return []
  const out: Array<{ date: string; items: SMSMessage[] }> = []
  let last = ''
  for (const m of threadMessages.value) {
    const key = dateKey(m.timestamp)
    if (!out.length || key !== last) {
      out.push({ date: key, items: [m] })
      last = key
    } else {
      out[out.length - 1].items.push(m)
    }
  }
  return out
})

const isNarrowLayout = computed(() => smsPageWidth.value > 0 && smsPageWidth.value < SMS_NARROW_BREAKPOINT)

const showSendModal = ref(false)
const showContactsPicker = ref(false)
const sending = ref(false)
const deletingMessageId = ref<number | null>(null)
const deletingThreadKey = ref<string | null>(null)
const showActionSheet = ref(false)
const actionSheetTarget = ref<{ type: 'thread'; thread: SmsThread } | { type: 'message'; message: SMSMessage } | null>(null)
const composer = ref('')
const GSM7_BASIC_CHARS = new Set(Array.from(`@£$¥èéùìòÇ\nØø\rÅåΔ_ΦΓΛΩΠΨΣΘΞ !"#¤%&'()*+,-./0123456789:;<=>?¡ABCDEFGHIJKLMNOPQRSTUVWXYZÄÖÑÜ§¿abcdefghijklmnopqrstuvwxyzäöñüà`))
const GSM7_EXT_CHARS = new Set(Array.from(`^{}\\[~]|€`))

function estimateSegments(text: string) {
  const raw = String(text || '')
  let gsm7Units = 0
  let isGSM7 = true
  for (const ch of Array.from(raw)) {
    if (GSM7_BASIC_CHARS.has(ch)) {
      gsm7Units += 1
      continue
    }
    if (GSM7_EXT_CHARS.has(ch)) {
      gsm7Units += 2
      continue
    }
    isGSM7 = false
    break
  }
  if (isGSM7) {
    const single = 160
    const multi = 153
    const parts = gsm7Units <= single ? 1 : Math.ceil(gsm7Units / multi)
    return { encoding: 'GSM7', parts, units: gsm7Units, unitName: 'septets' }
  }
  const ucs2Units = Array.from(raw).length
  const single = 70
  const multi = 67
  const parts = ucs2Units <= single ? 1 : Math.ceil(ucs2Units / multi)
  return { encoding: 'UCS2', parts, units: ucs2Units, unitName: 'chars' }
}

const composerLen = computed(() => Array.from(String(composer.value || '')).length)
const composerEstimate = computed(() => estimateSegments(String(composer.value || '')))
const detailScrollbar = ref<HTMLElement | null>(null)
const followingLatest = ref(true)
let followLatestTimer = 0

const sendForm = ref({
  phone: '',
  message: ''
})
const sendEstimate = computed(() => estimateSegments(String(sendForm.value.message || '')))

type SmsSendMode = 'pool' | 'diagnostic'
const sendMode = ref<SmsSendMode>('pool')
const selectedSendDeviceId = ref('')
const sendDeviceOptions = computed(() => devices.value.filter(d => d.running).map(d => ({ label: smsDeviceLabel(d), value: d.id })))
const numberPools = ref<NumberPoolResource[]>([])
const poolsLoading = ref(false)
const poolsError = ref('')
const selectedSendPoolId = ref('')
const selectedSendNumberId = ref('')
const selectableNumberPools = computed(() => numberPools.value.filter(
  (pool): pool is NumberPoolResource & { id: string } => typeof pool.id === 'string' && !!pool.id
))
const effectiveSendMode = computed<SmsSendMode>(() => auth.isAdmin && sendMode.value === 'diagnostic' ? 'diagnostic' : 'pool')
const selectedSendPool = computed(() => numberPools.value.find(pool => pool.id === selectedSendPoolId.value))
const selectedPoolNumbers = computed(() => (selectedSendPool.value?.members || [])
  .filter(member => member.enabled !== false && member.phone_number_id)
  .map(member => ({
    value: member.phone_number_id,
    label: member.number?.label
      ? `${member.number.label} · ${member.number.e164 || member.phone_number_id}`
      : member.number?.e164 || member.phone_number_id
  })))
const selectedPoolAvailable = computed(() => smsPoolAvailableCount(selectedSendPool.value))
const sendRouteReason = computed(() => {
  if (effectiveSendMode.value === 'diagnostic') {
    return selectedSendDeviceId.value ? '' : '请选择管理员诊断设备'
  }
  if (poolsLoading.value) return '正在加载已授权号码池'
  if (poolsError.value) return poolsError.value
  if (numberPools.value.length === 0) return '当前账号没有已授权号码池，请联系管理员授权'
  if (!selectedSendPool.value || !smsPoolEnabled(selectedSendPool.value)) return '请选择可用号码池'
  if (selectedPoolAvailable.value === 0) return '当前号码池暂无可发送短信的线路'
  return ''
})
const sendRouteReady = computed(() => !sendRouteReason.value)
const contactsDeviceId = computed(() => effectiveSendMode.value === 'diagnostic' ? selectedSendDeviceId.value : '')

const deviceSidebarItems = computed(() => devicesLastOkAt.value === null ? [] : createSmsDeviceChannels(devices.value))
const conversationContext = computed(() => createSmsConversationContext({
  selectedDeviceId: selectedDevice.value,
  thread: selectedThread.value,
  devices: devices.value,
  lastMessage: threadMessages.value.at(-1)
}))

watch(selectedSendPoolId, () => {
  if (!selectedPoolNumbers.value.some(option => option.value === selectedSendNumberId.value)) {
    selectedSendNumberId.value = ''
  }
})

function normalizeQueryDevice(device: string) {
  const v = String(device || '').trim()
  if (!v || v === 'all') return undefined
  return v
}

function buildSmsQuery(device: string, contact?: string) {
  const nextContact = String(contact || '').trim()
  return {
    ...route.query,
    message: undefined,
    latest: undefined,
    device: normalizeQueryDevice(device),
    contact: nextContact || undefined
  }
}

async function markThreadSeen(t: SmsThread | null) {
  if (!t || threadMessages.value.length === 0) return true
  const hasDisplayedUnread = threadMessages.value.some(message => message.type === 1 && message.status === 0)
  if (t.unreadCount <= 0 && !hasDisplayedUnread) return true
  const messageIDs = threadMessages.value.map(message => message.id)
  const scope = viewingTarget.value
    ? { message_ids: messageIDs }
    : { through_id: Math.max(...messageIDs) }
  if (!t.iccid) {
    messagesError.value = { message: '短信会话缺少 ICCID，无法保存已读状态' }
    return false
  }
  const result = await smsStore.markThreadRead({ iccid: t.iccid, peer: t.peer, ...scope })
  if (!result.ok) {
    messagesError.value = result.error
    return false
  }
  threads.value = threads.value.map(thread => (
    thread.key === t.key ? { ...thread, unreadCount: result.data.unread_count } : thread
  ))
  return true
}

function scrollThreadToBottom() {
  followingLatest.value = true
  const snap = () => {
    const wrap = detailScrollbar.value
    if (!wrap) return
    wrap.scrollTop = wrap.scrollHeight
  }
  nextTick(() => {
    snap()
    requestAnimationFrame(() => {
      snap()
      requestAnimationFrame(snap)
    })
    window.clearTimeout(followLatestTimer)
    followLatestTimer = window.setTimeout(snap, 80)
  })
}

function getDetailWrap() {
  return detailScrollbar.value
}

async function loadMoreHistory() {
  if (!canLoadMoreHistory.value) return
  if (loadingHistoryMore.value) return
  if (!selectedThread.value) return
  if (threadMessages.value.length === 0) return
  const wrap = getDetailWrap()
  const prevTop = wrap?.scrollTop || 0
  const prevHeight = wrap?.scrollHeight || 0
  const requestThreadKey = selectedThreadKey.value
  loadingHistoryMore.value = true
  try {
    const oldest = threadMessages.value[0]
    const params: SmsThreadQueryParams = {
      peer: selectedThread.value.peer,
      limit: SMS_THREAD_PAGE_SIZE,
      before_ts: oldest.timestamp,
      before_id: oldest.id
    }
    if (selectedThread.value.iccid) {
      params.iccid = selectedThread.value.iccid
    } else if (auth.isAdmin && selectedDevice.value && selectedDevice.value !== 'all') {
      params.device_id = selectedDevice.value
    } else if (!auth.isAdmin) {
      params.imsi = selectedThread.value.imsi
    } else {
      params.device_id = 'all'
      params.imsi = selectedThread.value.imsi
    }
    const result = await smsStore.fetchThread(params)
    if (selectedThreadKey.value !== requestThreadKey) return
    if (!result.ok) {
      messagesError.value = result.error
      return
    }
    const list = (result.data || []) as SMSMessage[]
    threadMessages.value = mergeSmsThreadPages(list, threadMessages.value)
    threadHasMore.value = list.length === params.limit
    await nextTick()
    requestAnimationFrame(() => {
      const w = getDetailWrap()
      if (!w) return
      const nextHeight = w.scrollHeight
      const delta = Math.max(0, nextHeight - prevHeight)
      w.scrollTop = prevTop + delta
    })
    messagesError.value = null
    if (viewingTarget.value) await markThreadSeen(selectedThread.value)
  } catch (error: unknown) {
    if (selectedThreadKey.value !== requestThreadKey) return
    messagesError.value = toAppError(error)
  } finally {
    loadingHistoryMore.value = false
  }
}

function onDetailScroll(e: Event) {
  const target = e.target as HTMLElement
  if (!target) return
  followingLatest.value = isNearTimelineEnd({
    scrollTop: target.scrollTop,
    clientHeight: target.clientHeight,
    scrollHeight: target.scrollHeight
  }, 160)
  if (target.scrollTop <= 80) {
    loadMoreHistory()
  }
}

let devicesFetchSeq = 0
let messagesFetchSeq = 0
let threadFetchSeq = 0
function showThreadActionSheet(thread: SmsThread) {
  actionSheetTarget.value = { type: 'thread', thread }
  showActionSheet.value = true
}

function showMessageActionSheet(message: SMSMessage) {
  actionSheetTarget.value = { type: 'message', message }
  showActionSheet.value = true
}

function closeActionSheet() {
  showActionSheet.value = false
  actionSheetTarget.value = null
}

async function onActionSheetDelete() {
  const target = actionSheetTarget.value
  closeActionSheet()
  if (!target) return
  if (target.type === 'thread') {
    await confirmDeleteThread(target.thread)
    return
  }
  await confirmDeleteMessage(target.message)
}

function clearSelectedThread(syncRoute = false) {
  targetMessageQuery.value = undefined
  messageTarget.value = null
  messagesFetchSeq += 1
  threadFetchSeq += 1
  selectedThreadKey.value = ''
  threadMessages.value = []
  threadHasMore.value = false
  threadLoading.value = false
  if (isNarrowLayout.value && mobileStage.value === 'conversation') {
    mobileStage.value = 'threads'
  }
  if (syncRoute) {
    void router.replace({ query: buildSmsQuery(selectedDevice.value) })
  }
}

async function fetchDevices() {
  if (!auth.isAdmin) {
    devices.value = []
    selectedDevice.value = 'all'
    return true
  }
  const seq = ++devicesFetchSeq
  devicesError.value = null
  const result = await smsStore.fetchDevices()
  if (seq !== devicesFetchSeq) return false
  if (result.ok) {
    devices.value = result.data
    if (!sendDeviceOptions.value.some(device => device.value === selectedSendDeviceId.value)) {
      selectedSendDeviceId.value = sendDeviceOptions.value.some(device => device.value === selectedDevice.value)
        ? selectedDevice.value
        : (sendDeviceOptions.value[0]?.value || '')
    }
    devicesLastOkAt.value = Date.now()
    if (selectedDevice.value !== 'all' && !devices.value.some(d => d.id === selectedDevice.value)) {
      selectedDevice.value = 'all'
      if (!selectedThread.value) {
        clearSelectedThread(false)
        mobileStage.value = 'devices'
      }
      void router.replace({ query: { ...route.query, device: undefined } })
    }
    return true
  }
  devicesError.value = result.error
  return false
}

async function fetchMessages(silent = false) {
  const seq = ++messagesFetchSeq
  if (!silent) loading.value = true
  messagesError.value = null
  const result = await smsStore.fetchThreads(auth.isAdmin ? selectedDevice.value : undefined)
  if (seq !== messagesFetchSeq) return false
  if (targetMessageQuery.value !== undefined) {
    const target = await fetchSmsMessageTarget(targetMessageQuery.value)
    if (seq !== messagesFetchSeq) return false
    if (!target.ok) {
      messagesError.value = target.error
      loading.value = false
      return false
    }
    messageTarget.value = target.data
    selectedThreadKey.value = target.data.thread.key
  }
  if (result.ok) {
    threads.value = messageTarget.value ? includeSmsTargetThread(result.data, messageTarget.value.thread) : result.data
    messagesLastOkAt.value = Date.now()
  } else {
    messagesError.value = result.error
  }
  if (!silent) loading.value = false
  return result.ok
}

async function fetchThreadLatest(silent = false) {
  const t = selectedThread.value
  if (!t) {
    threadMessages.value = []
    threadHasMore.value = false
    return false
  }
  if (viewingTarget.value && messageTarget.value?.thread.key === t.key) {
    threadMessages.value = messageTarget.value.messages
    threadHasMore.value = messageTarget.value.hasMore
    return true
  }
  if (silent && threadAlreadyHasLatest(threadMessages.value, t.lastSmsId)) {
    return true
  }
  const seq = ++threadFetchSeq
  if (!silent) threadLoading.value = true
  const params: SmsThreadQueryParams = { peer: t.peer, limit: SMS_THREAD_PAGE_SIZE }
  if (t.iccid) {
    params.iccid = t.iccid
  } else if (auth.isAdmin && selectedDevice.value && selectedDevice.value !== 'all') {
    params.device_id = selectedDevice.value
  } else if (!auth.isAdmin) {
    params.imsi = t.imsi
  } else {
    params.device_id = 'all'
    params.imsi = t.imsi
  }
  const result = await smsStore.fetchThread(params)
  if (seq !== threadFetchSeq) return false
  if (result.ok) {
    const list = (result.data || []) as SMSMessage[]
    if (silent && threadMessages.value.length > 0) {
      threadMessages.value = mergeSmsThreadPages(threadMessages.value, list)
      if (!threadHasMore.value) threadHasMore.value = list.length === params.limit
    } else {
      threadMessages.value = list
      threadHasMore.value = list.length === params.limit
    }
  } else {
    messagesError.value = result.error
  }
  if (!silent) threadLoading.value = false
  return result.ok
}

async function ensureThreadSelection(options: { syncRoute?: boolean; silent?: boolean; scrollToBottom?: boolean } = {}) {
  const syncRoute = options.syncRoute === true
  const silent = options.silent === true
  const scrollToBottom = options.scrollToBottom ?? !viewingTarget.value

  const requestedKey = selectedThreadKey.value
  let current = selectedThread.value
  if (!current && requestedKey) {
    const resolvedKey = resolveSmsThreadKey(requestedKey, threads.value)
    if (resolvedKey) {
      selectedThreadKey.value = resolvedKey
      current = selectedThread.value
      if (resolvedKey !== requestedKey) {
        void router.replace({ query: buildSmsQuery(selectedDevice.value, resolvedKey) })
      }
    }
  }
  if (current) {
    const previousCount = threadMessages.value.length
    const previousLastId = threadMessages.value.at(-1)?.id
    const ok = await fetchThreadLatest(silent)
    if (ok) {
      await applyThreadSeen(current)
      const changed = threadMessages.value.length !== previousCount || threadMessages.value.at(-1)?.id !== previousLastId
      if (!viewingTarget.value && (scrollToBottom || (silent && followingLatest.value && changed))) {
        scrollThreadToBottom()
      }
    }
    return
  }

  threadMessages.value = []
  threadHasMore.value = false
  if (requestedKey) {
    selectedThreadKey.value = ''
    if (isNarrowLayout.value) mobileStage.value = 'threads'
    void router.replace({ query: buildSmsQuery(selectedDevice.value) })
    return
  }
  if (isNarrowLayout.value || filteredThreads.value.length === 0) return
  await selectThread(filteredThreads.value[0].key, { syncRoute, silent, scrollToBottom })
}

async function selectThread(key: string, options: { syncRoute?: boolean; silent?: boolean; scrollToBottom?: boolean } = {}) {
  if (!key) return
  if (isNarrowLayout.value) mobileStage.value = 'conversation'
  if (selectedThreadKey.value === key && threadMessages.value.length > 0) return
  targetMessageQuery.value = undefined
  messageTarget.value = null
  messagesFetchSeq += 1

  const syncRoute = options.syncRoute !== false
  const silent = options.silent === true
  const scrollToBottom = options.scrollToBottom !== false
  followingLatest.value = scrollToBottom

  selectedThreadKey.value = key
  threadFetchSeq += 1
  threadMessages.value = []
  threadHasMore.value = false
  threadLoading.value = false
  messagesError.value = null
  if (syncRoute) {
    void router.replace({ query: buildSmsQuery(selectedDevice.value, key) })
  }

  const t = threads.value.find(x => x.key === key) || null
  if (!t) {
    threadMessages.value = []
    threadHasMore.value = false
    return
  }

  const ok = await fetchThreadLatest(silent)
  if (!ok) return
  await applyThreadSeen(t)
  if (scrollToBottom) scrollThreadToBottom()
}

async function applyThreadSeen(thread: SmsThread) {
  await markThreadSeen(thread)
}

async function handleSelectDevice(deviceId: string, options: { syncRoute?: boolean; silent?: boolean } = {}) {
  if (!auth.isAdmin) return
  const nextDevice = String(deviceId || 'all').trim() || 'all'
  const syncRoute = options.syncRoute !== false
  const silent = options.silent === true

  selectedDevice.value = nextDevice
  clearSelectedThread(false)
  if (isNarrowLayout.value) mobileStage.value = 'threads'
  if (syncRoute) {
    void router.replace({ query: buildSmsQuery(nextDevice) })
  }

  const ok = await fetchMessages(silent)
  if (!ok || selectedDevice.value !== nextDevice) return
  await ensureThreadSelection({ syncRoute, silent, scrollToBottom: !viewingTarget.value })
}

function showMobileDevices() {
  mobileStage.value = auth.isAdmin ? 'devices' : 'threads'
  closeActionSheet()
}

function showMobileThreads() {
  mobileStage.value = 'threads'
  closeActionSheet()
}

async function fetchMessagesAndThread(silent = false) {
  const ok = await fetchMessages(silent)
  if (!ok) return
  await ensureThreadSelection({ syncRoute: false, silent, scrollToBottom: !silent })
}

async function refreshAll() {
  await Promise.all([fetchDevices(), fetchNumberPools()])
  await fetchMessagesAndThread()
}

async function fetchNumberPools() {
  poolsLoading.value = true
  poolsError.value = ''
  const result = await smsStore.fetchNumberPools()
  poolsLoading.value = false
  if (!result.ok) {
    poolsError.value = result.error.message || '号码池加载失败'
    return false
  }
  numberPools.value = result.data
  selectedSendPoolId.value = chooseSmsPoolID(numberPools.value, selectedSendPoolId.value)
  return true
}

async function showLatestMessages() {
  followingLatest.value = true
  if (viewingTarget.value) {
    targetMessageQuery.value = undefined
    messageTarget.value = null
    void router.replace({ query: { ...route.query, latest: '1' } })
    const ok = await fetchThreadLatest(false)
    if (ok) scrollThreadToBottom()
    return
  }
  scrollThreadToBottom()
}

async function pollRefresh() {
  if (loading.value || threadLoading.value || loadingHistoryMore.value) return
  try {
    await fetchMessagesAndThread(true)
  } catch {
    // Ignore polling failures; scheduler keeps retrying.
  }
}

usePollingScheduler(pollRefresh, 5000, {
  maxIntervalMs: 60000,
  backgroundIntervalMs: 15000
})

usePollingScheduler(async () => {
  if (!await fetchDevices()) throw new Error('短信设备列表刷新失败')
}, 15000, { enabled: computed(() => auth.isAdmin) })

watch(
  () => isNarrowLayout.value,
  async (isNarrow) => {
    if (isNarrow) {
      if (selectedThreadKey.value) mobileStage.value = 'conversation'
      return
    }
    if (selectedThreadKey.value) return
    if (filteredThreads.value.length === 0) return
    await selectThread(filteredThreads.value[0].key, { syncRoute: true, scrollToBottom: true })
  }
)

onMounted(async () => {
  syncSmsPageWidth()
  if (typeof ResizeObserver !== 'undefined') {
    smsPageResizeObserver = new ResizeObserver(() => {
      syncSmsPageWidth()
    })
    if (smsPageRef.value) {
      smsPageResizeObserver.observe(smsPageRef.value)
    }
  } else {
    window.addEventListener('resize', syncSmsPageWidth, { passive: true })
  }
  const initialDevice = selectedDevice.value
  let [, messagesOk] = await Promise.all([
    Promise.all([fetchDevices(), fetchNumberPools()]),
    fetchMessages()
  ])
  if (!messagesOk && selectedDevice.value !== initialDevice) {
    messagesOk = await fetchMessages()
  }
  if (messagesOk) await ensureThreadSelection({ syncRoute: false, silent: false, scrollToBottom: !viewingTarget.value })
})

onUnmounted(() => {
  messagesFetchSeq += 1
  devicesFetchSeq += 1
  threadFetchSeq += 1
  smsPageResizeObserver?.disconnect()
  smsPageResizeObserver = null
  window.removeEventListener('resize', syncSmsPageWidth)
  window.clearTimeout(followLatestTimer)
})

function openSendModal() {
  sendForm.value.phone = ''
  sendForm.value.message = ''
  selectedSendDeviceId.value = sendDeviceOptions.value.some(device => device.value === selectedDevice.value)
    ? selectedDevice.value
    : (sendDeviceOptions.value[0]?.value || '')
  selectedSendPoolId.value = chooseSmsPoolID(numberPools.value, selectedSendPoolId.value)
  if (numberPools.value.length === 0 && !poolsLoading.value) void fetchNumberPools()
  showSendModal.value = true
}

function applyContactNumber(number: string) {
  sendForm.value.phone = number
  showContactsPicker.value = false
}

async function handleSendModal() {
  if (!sendForm.value.phone.trim() || !sendForm.value.message.trim()) {
    ElMessage.warning('请填写完整信息')
    return
  }
  if (!sendRouteReady.value) {
    ElMessage.warning(sendRouteReason.value)
    return
  }
  sending.value = true
  try {
    const result = effectiveSendMode.value === 'diagnostic'
      ? await smsStore.send({
          device_id: selectedSendDeviceId.value,
          phone: sendForm.value.phone.trim(),
          purpose: 'marketing',
          message: sendForm.value.message.trim()
        })
      : await smsStore.send({
          pool_id: selectedSendPoolId.value,
          number_id: selectedSendNumberId.value || undefined,
          phone: sendForm.value.phone.trim(),
          purpose: 'marketing',
          message: sendForm.value.message.trim()
        })
    if (!result.ok) {
      ElMessage.error('发送失败：' + smsDispatchErrorMessage(result.error))
      return
    }
    if (result.data.queuedNotice) {
      ElMessage.info(result.data.queuedNotice)
    } else if (result.data.submissionWarning) {
      ElMessage.warning(result.data.submissionWarning)
    } else {
      const parts = result.data.partsTotal
      ElMessage.success(`短信已提交${parts > 1 ? `（${parts}段）` : ''}`)
    }
    showSendModal.value = false
    setTimeout(async () => {
      await fetchMessagesAndThread()
    }, 800)
  } catch (e: unknown) {
    ElMessage.error('发送失败：' + smsDispatchErrorMessage(e))
  } finally {
    sending.value = false
  }
}

async function sendToCurrentThread() {
  const t = selectedThread.value
  if (!t) return
  const text = String(composer.value || '').trim()
  const replyID = threadMessages.value.slice().reverse().find(m => m.type === 1)?.id
  if (!text) return
  if (!sendRouteReady.value) {
    ElMessage.warning(sendRouteReason.value)
    return
  }
  sending.value = true
  try {
    const result = effectiveSendMode.value === 'diagnostic'
      ? await smsStore.send({ iccid: t.iccid, phone: t.peer, message: text, purpose: 'reply', reply_to_id: replyID })
      : await smsStore.send({
          pool_id: selectedSendPoolId.value,
          number_id: selectedSendNumberId.value || undefined,
          phone: t.peer,
          message: text,
          purpose: 'reply',
          reply_to_id: replyID
        })
    if (!result.ok) {
      ElMessage.error('发送失败：' + smsDispatchErrorMessage(result.error))
      return
    }
    if (result.data.submissionWarning) {
      ElMessage.warning(result.data.submissionWarning)
    }
    composer.value = ''
    if (viewingTarget.value && selectedThreadKey.value === t.key) {
      showLatestMessages()
      return
    }
    scrollThreadToBottom()
    setTimeout(async () => {
      await fetchMessagesAndThread()
    }, 800)
  } catch (e: unknown) {
    ElMessage.error('发送失败：' + smsDispatchErrorMessage(e))
  } finally {
    sending.value = false
  }
}

async function confirmDeleteMessage(message: SMSMessage) {
  if (!message.id || deletingMessageId.value === message.id) return
  try {
    await ElMessageBox.confirm(
      '删除后无法恢复。仅删除短信中心历史记录。',
      '删除这条短信？',
      {
        confirmButtonText: '删除',
        cancelButtonText: '取消',
        type: 'warning'
      }
    )
  } catch {
    return
  }

  deletingMessageId.value = message.id
  try {
    const result = await smsStore.deleteMessage(message.id)
    if (!result.ok) throw new Error(result.error.message || '删除失败')
    ElMessage.success('已删除短信')
    if (messageTarget.value?.message.id === message.id) {
      clearSelectedThread(true)
      await fetchMessages(false)
      return
    }
    await fetchMessagesAndThread()
    if (result.data.thread_empty) {
      clearSelectedThread(true)
    }
  } catch (e: unknown) {
    const err = toAppError(e)
    ElMessage.error('删除失败：' + (err.message || '未知错误'))
  } finally {
    deletingMessageId.value = null
  }
}

async function confirmDeleteThread(thread: SmsThread) {
  if (deletingThreadKey.value === thread.key) return
  if (!thread.iccid) {
    ElMessage.error('短信会话缺少 ICCID，无法确定要删除的会话')
    return
  }
  try {
    await ElMessageBox.confirm(
      `将删除与 ${thread.peer} 的全部短信历史，无法恢复。仅删除短信中心历史记录。`,
      '永久删除整个对话？',
      {
        confirmButtonText: '删除对话',
        cancelButtonText: '取消',
        type: 'warning'
      }
    )
  } catch {
    return
  }

  deletingThreadKey.value = thread.key
  try {
    const payload = { iccid: thread.iccid, peer: thread.peer }
    const result = await smsStore.deleteThread(payload)
    if (!result.ok) throw new Error(result.error.message || '删除失败')
    ElMessage.success('已删除对话')
    const deletingCurrent = selectedThreadKey.value === thread.key
    if (deletingCurrent) clearSelectedThread(true)
    await fetchMessages(false)
  } catch (e: unknown) {
    const err = toAppError(e)
    ElMessage.error('删除失败：' + (err.message || '未知错误'))
  } finally {
    deletingThreadKey.value = null
  }
}

</script>

<template>
  <div ref="smsPageRef" class="app-page sms-page h-[calc(100vh-144px)] flex flex-col">
    <div class="sms-page-errors" aria-live="polite">
      <ErrorState
        v-if="auth.isAdmin && devicesError"
        class="sms-page-error"
        title="设备列表加载失败"
        :message="devicesError.message"
        :status-code="devicesError.status"
        :request-method="devicesError.method"
        :request-url="devicesError.url"
        :last-success-at="devicesLastOkAt"
        retry-text="重试"
        @retry="fetchDevices"
      />

      <ErrorState
        v-if="messagesError"
        class="sms-page-error"
        title="短信加载失败"
        :message="messagesError.message"
        :status-code="messagesError.status"
        :request-method="messagesError.method"
        :request-url="messagesError.url"
        :last-success-at="messagesLastOkAt"
        retry-text="重试"
        @retry="refreshAll"
      />
    </div>

    <div class="flex-1 sms-workspace ui-card ui-workspace-glow overflow-hidden relative">
      <div v-if="loading && threads.length === 0" class="absolute inset-0 z-20 flex items-center justify-center bg-white/70 dark:bg-black/40">
        <el-icon class="is-loading" size="28"><Loading /></el-icon>
      </div>

      <div class="sms-main-layout" :class="{ 'is-member': !auth.isAdmin }" :data-mobile-stage="mobileStage">
        <SmsDeviceRail
          v-if="auth.isAdmin"
          class="sms-stage-pane sms-stage-devices"
          :items="deviceSidebarItems"
          :selected-id="selectedDevice"
          @select="(deviceId) => void handleSelectDevice(deviceId)"
        />

        <SmsThreadListPane
          v-model="searchQuery"
          class="sms-stage-pane sms-stage-threads"
          :items="presentedThreads"
          :selected-key="selectedThreadKey"
          :loading="loading"
          :deleting-key="deletingThreadKey"
          :show-back="isNarrowLayout && auth.isAdmin"
          @back="showMobileDevices"
          @select="(key) => void selectThread(key)"
          @delete="(thread) => void confirmDeleteThread(thread)"
          @open-actions="showThreadActionSheet"
          @new-message="openSendModal"
        />

        <section class="sms-stage-pane sms-stage-conversation sms-conversation-pane flex flex-col min-w-0 min-h-0">
          <SmsConversationHeader
            :peer="selectedThread?.peer || ''"
            :context="conversationContext"
            :loading="threadLoading"
            :show-back="isNarrowLayout"
            @back="showMobileThreads"
            @refresh="() => void fetchMessagesAndThread(false)"
            @latest="() => void showLatestMessages()"
            @delete="selectedThread && void confirmDeleteThread(selectedThread)"
          />

          <div v-if="viewingTarget" class="sms-target-notice" role="status">
            <span>正在查看提醒短信</span>
            <el-button text type="primary" @click="showLatestMessages">返回最新短信</el-button>
          </div>

          <div v-if="!selectedThread" class="flex-1 flex items-center justify-center p-6">
            <EmptyState title="请选择一个会话" subtitle="从左侧联系人列表进入短信明细" />
          </div>

          <div v-else ref="detailScrollbar" class="flex-1 min-h-0 overflow-y-auto sms-detail-scroll" @scroll="onDetailScroll">
            <SmsMessageTimeline
              :groups="selectedThreadGroups"
              :loading="threadLoading"
              :can-load-more="canLoadMoreHistory"
              :loading-more="loadingHistoryMore"
              :deleting-id="deletingMessageId"
              :highlighted-id="viewingTarget ? messageTarget?.message.id : undefined"
              @load-more="loadMoreHistory"
              @delete="(message) => void confirmDeleteMessage(message)"
              @open-actions="showMessageActionSheet"
            />
          </div>

          <div v-if="selectedThread" class="sms-send-route" :class="{ 'is-warning': !!sendRouteReason }">
            <div v-if="auth.isAdmin" class="sms-send-mode">
              <span>发送方式</span>
              <el-radio-group v-model="sendMode" size="small">
                <el-radio-button value="pool">号码池调度</el-radio-button>
                <el-radio-button value="diagnostic">管理员设备诊断</el-radio-button>
              </el-radio-group>
            </div>
            <div v-if="effectiveSendMode === 'pool'" class="sms-route-controls">
              <el-select v-model="selectedSendPoolId" :loading="poolsLoading" placeholder="选择已授权号码池" aria-label="短信发送号码池">
                <el-option
                  v-for="pool in selectableNumberPools"
                  :key="pool.id"
                  :disabled="!smsPoolEnabled(pool)"
                  :label="`${pool.name || '未命名号码池'} · ${smsPoolAvailableCount(pool)} 条可用`"
                  :value="pool.id"
                />
              </el-select>
              <el-select v-model="selectedSendNumberId" clearable placeholder="自动选择线路" aria-label="指定号码（可选）">
                <el-option v-for="number in selectedPoolNumbers" :key="number.value" :label="number.label" :value="number.value" />
              </el-select>
            </div>
            <div v-else class="sms-route-controls sms-diagnostic-controls">
              <el-select v-model="selectedSendDeviceId" placeholder="选择诊断设备" aria-label="管理员短信诊断设备">
                <el-option v-for="opt in sendDeviceOptions" :key="opt.value" :label="opt.label" :value="opt.value" />
              </el-select>
              <p>管理员诊断：指定当前设备线路发送，仍受设备占用、卡停用和调度锁限制。</p>
            </div>
            <p v-if="sendRouteReason" class="sms-route-reason" role="status">{{ sendRouteReason }}</p>
            <p v-else-if="effectiveSendMode === 'pool'" class="sms-route-ready">将由「{{ selectedSendPool?.name }}」调度，当前 {{ selectedPoolAvailable }} 条线路可用</p>
          </div>

          <SmsComposer
            v-if="selectedThread"
            v-model="composer"
            :encoding="composerEstimate.encoding"
            :parts="composerEstimate.parts"
            :length="composerLen"
            :sending="sending"
            :disabled="!sendRouteReady"
            :disabled-reason="sendRouteReason"
            @send="sendToCurrentThread"
          />
        </section>
      </div>
    </div>

    <transition name="sms-sheet-fade">
      <div v-if="showActionSheet && isNarrowLayout" class="sms-action-sheet-mask" @click="closeActionSheet">
        <div class="sms-action-sheet" @click.stop>
          <div class="sms-action-sheet-title">操作</div>
          <el-button class="sms-danger-ghost-btn !w-full !justify-center" @click="void onActionSheetDelete()">
            <el-icon><Delete24Regular /></el-icon>
            {{ actionSheetTarget?.type === 'thread' ? '删除对话' : '删除短信' }}
          </el-button>
          <el-button class="!w-full !justify-center" @click="closeActionSheet">取消</el-button>
        </div>
      </div>
    </transition>

    <!-- Send Modal -->
    <el-dialog v-model="showSendModal" title="发送短信" width="min(520px, 92vw)" class="glass-modal">
      <el-form label-position="top" class="mt-2">
        <el-form-item v-if="auth.isAdmin" label="发送方式">
          <el-radio-group v-model="sendMode">
            <el-radio-button value="pool">号码池调度</el-radio-button>
            <el-radio-button value="diagnostic">管理员设备诊断</el-radio-button>
          </el-radio-group>
        </el-form-item>
        <template v-if="effectiveSendMode === 'pool'">
          <el-form-item label="已授权号码池">
            <el-select v-model="selectedSendPoolId" :loading="poolsLoading" placeholder="选择号码池">
              <el-option
                v-for="pool in selectableNumberPools"
                :key="pool.id"
                :disabled="!smsPoolEnabled(pool)"
                :label="`${pool.name || '未命名号码池'} · ${smsPoolAvailableCount(pool)} 条可用`"
                :value="pool.id"
              />
            </el-select>
          </el-form-item>
          <el-form-item label="指定号码（可选）">
            <el-select v-model="selectedSendNumberId" clearable placeholder="由系统自动选择可用线路">
              <el-option v-for="number in selectedPoolNumbers" :key="number.value" :label="number.label" :value="number.value" />
            </el-select>
          </el-form-item>
        </template>
        <el-form-item v-else label="管理员诊断设备">
          <el-select v-model="selectedSendDeviceId" placeholder="选择设备">
            <el-option v-for="opt in sendDeviceOptions" :key="opt.value" :label="opt.label" :value="opt.value" />
          </el-select>
          <small class="text-xs text-[var(--ui-text-muted)]">指定当前设备线路发送，仍受设备占用、卡停用和调度锁限制。</small>
        </el-form-item>
        <div v-if="sendRouteReason" class="sms-modal-route-state" role="status">{{ sendRouteReason }}</div>
        <el-form-item label="目标号码">
          <div class="sms-recipient-field">
            <el-input v-model="sendForm.phone" placeholder="+86138..." />
            <el-button class="sms-contact-picker-button" aria-label="从联系人选择" @click="showContactsPicker = true">
              <el-icon><Person24Regular /></el-icon>
              联系人
            </el-button>
          </div>
          <small class="text-xs text-[var(--ui-text-muted)]">本地号码会按最终调度线路的归属地转换为国际格式；也可直接输入 + 国家码。</small>
        </el-form-item>
        <el-form-item label="短信内容">
          <p class="mb-1 text-xs text-[var(--ui-muted)]">发往美国号码的新建短信按营销规则处理。客服回复请从原会话发送。</p>
          <el-input
            v-model="sendForm.message"
            type="textarea"
            placeholder="输入短信内容..."
            :autosize="{ minRows: 4, maxRows: 10 }"
            resize="none"
          />
          <div class="mt-2 text-xs flex justify-end text-[var(--ui-muted)]">
            {{ sendEstimate.encoding }} · 预计 {{ sendEstimate.parts }} 段 · {{ Array.from(String(sendForm.message || '')).length }} 字
          </div>
        </el-form-item>
      </el-form>
      <template #footer>
        <div class="flex justify-end gap-3">
          <el-button @click="showSendModal = false">取消</el-button>
          <el-button type="primary" :loading="sending" :disabled="!sendRouteReady" @click="handleSendModal">
            <el-icon><Send24Regular /></el-icon>
            发送
          </el-button>
        </div>
      </template>
    </el-dialog>

    <PhoneContactsDrawer
      v-model="showContactsPicker"
      :device-id="contactsDeviceId"
      kind="sms"
      @select="applyContactNumber"
    />
  </div>
</template>

<style scoped>
.sms-target-notice { display: flex; align-items: center; justify-content: space-between; gap: 12px; padding: 4px 16px; border-bottom: 1px solid var(--ui-border); background: var(--ui-selected); color: var(--ui-text); font-size: 13px; }
.sms-target-notice :deep(.el-button) { min-height: 44px; flex-shrink: 0; }
.sms-page {
  container-type: inline-size;
  position: relative;
}

.sms-page-errors {
  position: absolute;
  z-index: 30;
  top: 10px;
  right: 10px;
  left: 10px;
  max-height: min(52dvh, 460px);
  display: grid;
  gap: 8px;
  overflow: auto;
  pointer-events: none;
}

.sms-page-error {
  pointer-events: auto;
}

.sms-recipient-field {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  gap: 8px;
  width: 100%;
}

.sms-recipient-field :deep(.el-input) {
  min-width: 0;
}

.sms-contact-picker-button {
  min-width: 88px;
  margin: 0;
}

.sms-modal-route-state {
  margin: -2px 0 14px;
  padding: 10px 12px;
  border: 1px solid color-mix(in srgb, var(--ui-warning) 36%, var(--ui-border));
  border-radius: var(--ui-radius-md);
  background: color-mix(in srgb, var(--ui-warning) 9%, var(--ui-surface));
  color: var(--ui-text);
  font-size: 13px;
}

.sms-workspace {
  min-height: 0;
  animation: sms-workspace-enter 220ms var(--ui-ease-out) both;
}

.sms-main-layout {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: 0;
  height: 100%;
  min-height: 0;
}

.sms-conversation-pane {
  overflow: hidden;
  background: transparent;
}

.sms-send-route {
  padding: 9px 14px;
  display: grid;
  gap: 7px;
  border-top: 1px solid var(--ui-border);
  background: color-mix(in srgb, var(--ui-surface) 92%, var(--ui-primary) 8%);
}

.sms-send-mode,
.sms-route-controls {
  display: flex;
  align-items: center;
  gap: 10px;
}

.sms-send-mode > span {
  color: var(--ui-text-muted);
  font-size: 12px;
  font-weight: 700;
}

.sms-route-controls :deep(.el-select) {
  width: min(290px, 50%);
}

.sms-diagnostic-controls p,
.sms-route-reason,
.sms-route-ready {
  margin: 0;
  color: var(--ui-text-muted);
  font-size: 12px;
  line-height: 1.45;
}

.sms-route-reason { color: var(--ui-warning); font-weight: 650; }
.sms-route-ready { color: var(--ui-success); }

.sms-workspace :deep(.sms-device-rail),
.sms-workspace :deep(.sms-thread-list),
.sms-workspace :deep(.sms-conversation-header) {
  background: transparent;
}

.sms-workspace :deep(.sms-composer) {
  background: color-mix(in srgb, var(--ui-surface) 82%, transparent);
}

@keyframes sms-workspace-enter {
  from { opacity: 0; transform: translateY(6px); }
  to { opacity: 1; transform: translateY(0); }
}

@media (prefers-reduced-motion: reduce) {
  .sms-workspace { animation-name: sms-workspace-fade; }
  @keyframes sms-workspace-fade { from { opacity: 0; } to { opacity: 1; } }
}

.sms-action-sheet-mask {
  position: fixed;
  inset: 0;
  z-index: 2200;
  background: color-mix(in srgb, var(--ui-primary-solid) 36%, transparent);
  display: flex;
  align-items: flex-end;
  justify-content: center;
}

.sms-action-sheet {
  width: min(520px, 100%);
  background: var(--ui-surface);
  border-top-left-radius: 8px;
  border-top-right-radius: 8px;
  border: 1px solid var(--ui-border);
  border-bottom: none;
  box-shadow: var(--ui-shadow-lg);
  padding: 12px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.sms-action-sheet-title {
  font-size: 12px;
  font-weight: 700;
  color: var(--ui-text-muted);
  text-align: center;
  letter-spacing: 0.03em;
}

.sms-sheet-fade-enter-active,
.sms-sheet-fade-leave-active {
  transition: opacity 0.18s ease;
}

.sms-sheet-fade-enter-from,
.sms-sheet-fade-leave-to {
  opacity: 0;
}

:deep(.sms-danger-ghost-btn.el-button) {
  color: var(--ui-danger);
  border-color: color-mix(in srgb, var(--ui-danger) 24%, var(--ui-border));
  background: color-mix(in srgb, var(--ui-danger) 9%, transparent);
}

:deep(.sms-danger-ghost-btn.el-button:hover) {
  color: var(--ui-danger);
  border-color: color-mix(in srgb, var(--ui-danger) 38%, var(--ui-border));
  background: color-mix(in srgb, var(--ui-danger) 15%, transparent);
}

:deep(.sms-danger-ghost-btn.el-button:focus-visible) {
  outline: 2px solid color-mix(in srgb, var(--ui-danger) 25%, transparent);
  outline-offset: 2px;
}

@container (min-width: 980px) {
  .sms-main-layout {
    grid-template-columns: 218px 310px minmax(0, 1fr);
  }

  .sms-main-layout.is-member {
    grid-template-columns: 330px minmax(0, 1fr);
  }
}

@container (max-width: 979px) {
  .sms-workspace {
    flex: 1 1 auto;
    min-height: 580px;
    overflow: hidden;
  }

  .sms-main-layout {
    position: relative;
    display: block;
    min-height: 0;
  }

  .sms-main-layout > :deep(.sms-stage-pane) {
    display: none !important;
    width: 100%;
    height: 100%;
    min-height: 0;
  }

  .sms-main-layout[data-mobile-stage="devices"] > :deep(.sms-stage-devices),
  .sms-main-layout[data-mobile-stage="threads"] > :deep(.sms-stage-threads),
  .sms-main-layout[data-mobile-stage="conversation"] > .sms-stage-conversation {
    display: flex !important;
  }

  .sms-main-layout > :deep(.sms-thread-list) {
    border-right: 0;
  }

  .sms-conversation-pane {
    min-height: 0;
  }
}

@media (max-width: 1180px) {
  .sms-page {
    height: calc(100dvh - 124px) !important;
    min-height: 600px;
  }
}

@media (max-width: 820px) {
  .sms-page {
    height: calc(100dvh - 164px - env(safe-area-inset-bottom, 0px)) !important;
    min-height: 500px;
  }

  .sms-workspace {
    min-height: 500px;
  }

  .sms-page-errors {
    top: 6px;
    right: 6px;
    left: 6px;
    max-height: 62dvh;
  }

  .sms-send-route { padding: 8px 9px; }
  .sms-send-mode,
  .sms-route-controls { align-items: stretch; flex-direction: column; gap: 6px; }
  .sms-send-mode :deep(.el-radio-group) { width: 100%; display: flex; }
  .sms-send-mode :deep(.el-radio-button) { flex: 1; }
  .sms-send-mode :deep(.el-radio-button__inner) { width: 100%; }
  .sms-route-controls :deep(.el-select) { width: 100%; }
}

/* 消息详情区域原生滚动条样式 */
.sms-detail-scroll::-webkit-scrollbar {
  width: 6px;
}
.sms-detail-scroll::-webkit-scrollbar-track {
  background: transparent;
}
.sms-detail-scroll::-webkit-scrollbar-thumb {
  background: color-mix(in srgb, var(--ui-text-muted) 30%, transparent);
  border-radius: 3px;
}
.sms-detail-scroll::-webkit-scrollbar-thumb:hover {
  background: color-mix(in srgb, var(--ui-text-muted) 50%, transparent);
}
/* Firefox */
.sms-detail-scroll {
  scrollbar-width: thin;
  scrollbar-color: color-mix(in srgb, var(--ui-text-muted) 30%, transparent) transparent;
}
</style>
