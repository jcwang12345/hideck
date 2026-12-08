<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import PageHeader from '../components/PageHeader.vue'
import { t } from '../i18n'
import { billingDateTime } from '../services/billing'
import { devicesService } from '../services/devices'
import { toAppError } from '../services/http'
import { api } from '../stores/auth'
import { deviceIMEI, railPhone } from '../utils/deviceRail'

type ProfileOption = { key: string; label: string; active: boolean }
type SwitchItem = {
  id: string
  batch_id: string
  device_name: string
  profile_label: string
  scheduled_at: string
  status: 'pending' | 'waiting' | 'running' | 'completed' | 'failed' | 'canceled'
  message?: string
  finished_at?: string
}

const endpoint = '/scheduled-profile-switches'
const createOpen = ref(false)
const scheduledAt = ref('')
const devices = ref<{ id: string; name: string }[]>([])
const devicesLoading = ref(false)
const devicesError = ref('')
const selectedDevices = ref<string[]>([])
const profileOptions = ref<Record<string, ProfileOption[]>>({})
const profilesLoading = ref<Record<string, boolean>>({})
const profileErrors = ref<Record<string, string>>({})
const targets = ref<Record<string, string>>({})
const rows = ref<SwitchItem[]>([])
const loading = ref(false)
const saving = ref(false)
const formError = ref('')
const listError = ref('')
let poll: ReturnType<typeof setInterval> | undefined
let listRequest = 0

const statusText = {
  pending: '等待到点', waiting: '等待空闲', running: '切换中',
  completed: '已完成', failed: '切换失败', canceled: '已取消'
}
const statusType = {
  pending: 'info', waiting: 'warning', running: 'primary',
  completed: 'success', failed: 'danger', canceled: 'info'
} as const

const batches = computed(() => {
  const byID = new Map<string, SwitchItem[]>()
  for (const row of rows.value) {
    const batch = byID.get(row.batch_id)
    if (batch) batch.push(row)
    else byID.set(row.batch_id, [row])
  }
  return Array.from(byID, ([id, items]) => ({
    id, items, scheduledAt: items[0].scheduled_at,
    canCancel: items.some(item => item.status === 'pending' || item.status === 'waiting'),
    inProgress: items.some(item => item.status === 'pending' || item.status === 'waiting' || item.status === 'running')
  })).sort((left, right) => {
    if (left.inProgress !== right.inProgress) return left.inProgress ? -1 : 1
    const difference = Date.parse(left.scheduledAt) - Date.parse(right.scheduledAt)
    return left.inProgress ? difference : -difference
  })
})

const deviceName = (id: string) => devices.value.find(device => device.id === id)?.name || id

async function refreshPlans() {
  const request = ++listRequest
  loading.value = true
  try {
    const response = await api.get<{ items: SwitchItem[] }>(endpoint)
    if (request !== listRequest) return
    rows.value = response.data.items || []
    listError.value = ''
  } catch (error) {
    if (request === listRequest) listError.value = toAppError(error).message
  } finally {
    if (request === listRequest) loading.value = false
  }
}

async function refreshDevices() {
  if (devicesLoading.value) return
  devicesLoading.value = true
  devicesError.value = ''
  try {
    const result = await devicesService.listForBusiness()
    if (!result.ok) {
      devicesError.value = result.error.message
      return
    }
    const candidates = result.data.devices.filter(device => device.running)
    const terminals = new Set(candidates.map(device => device.terminal_id || ''))
    const lists = await Promise.all(Array.from(terminals, async terminalId => ({
      terminalId, result: await devicesService.listManaged(undefined, terminalId, '1')
    })))
    const identities = new Map(lists.flatMap(({ result: list }) => list.ok
      ? list.data.devices.map(device => [device.id, device] as const)
      : []))
    const unavailable = lists.filter(({ result: list }) => !list.ok).map(({ terminalId }) => terminalId || '本机')
    if (unavailable.length) devicesError.value = `设备标识读取失败（${unavailable.join('、')}）`

    const labelCounts = new Map<string, number>()
    const options = candidates.map(device => {
      const identity = identities.get(device.id) || device
      const imei = deviceIMEI(identity).slice(-8)
      const phone = railPhone(identity)
      const label = `${imei || t('devices.imeiUnavailable')} · ${phone || t('devices.railPhoneUnavailable')}`
      labelCounts.set(label, (labelCounts.get(label) || 0) + 1)
      return { device, label }
    })
    devices.value = options.map(({ device, label }) => ({
      id: device.id,
      name: (labelCounts.get(label) || 0) > 1
        ? `${label}（${device.name || device.local_device_id || device.id}）`
        : label
    }))
  } finally {
    devicesLoading.value = false
  }
}

function openCreatePlan() {
  scheduledAt.value = ''
  selectedDevices.value = []
  targets.value = {}
  formError.value = ''
  createOpen.value = true
  void refreshDevices()
}

async function loadProfiles(device: string) {
  if (profilesLoading.value[device]) return
  profilesLoading.value[device] = true
  profileErrors.value[device] = ''
  try {
    const response = await api.get<{ profiles: ProfileOption[] }>(endpoint + '/profiles', { params: { device_id: device } })
    const profiles = response.data.profiles
    profileOptions.value[device] = profiles
    if (!profiles.some(profile => profile.key === targets.value[device])) delete targets.value[device]
    if (!profiles.length) profileErrors.value[device] = '未读取到 eSIM 档案，请在设备管理刷新该设备的档案。'
  } catch (error) {
    profileErrors.value[device] = toAppError(error).message
  } finally {
    profilesLoading.value[device] = false
  }
}

watch(selectedDevices, (ids, previous) => {
  for (const id of previous) if (!ids.includes(id)) delete targets.value[id]
  for (const id of ids) if (!previous.includes(id)) void loadProfiles(id)
})

async function createPlan() {
  if (saving.value) return
  const local = scheduledAt.value
  const planned = new Date(local + ':00+08:00')
  if (!local || !Number.isFinite(planned.getTime()) || planned.getTime() <= Date.now()) {
    formError.value = '请选择未来的切换日期和时间'
    return
  }
  if (!selectedDevices.value.length || selectedDevices.value.some(id => !targets.value[id])) {
    formError.value = '请选择设备，并为每台设备选择目标号码或档案'
    return
  }
  saving.value = true
  formError.value = ''
  try {
    const { data } = await api.post<{ items: SwitchItem[] }>(endpoint, {
      scheduled_at: planned.toISOString(),
      targets: selectedDevices.value.map(id => ({ device_id: id, profile_key: targets.value[id] }))
    })
    rows.value = [...rows.value, ...data.items]
    createOpen.value = false
    ElMessage.success('切卡计划已保存')
    void refreshPlans()
  } catch (error) {
    formError.value = toAppError(error).message
  } finally {
    saving.value = false
  }
}

async function cancelPlan(id: string) {
  const confirmed = await ElMessageBox.confirm('取消此计划中仍在等待的设备？', '取消切卡计划', { type: 'warning' })
    .then(() => true).catch(() => false)
  if (!confirmed) return
  try {
    await api.post(`${endpoint}/${encodeURIComponent(id)}/cancel`)
    await refreshPlans()
  } catch (error) {
    ElMessage.error(toAppError(error).message)
  }
}

onMounted(() => {
  void refreshPlans()
  poll = setInterval(() => {
    if (!loading.value) void refreshPlans()
  }, 10000)
})
onUnmounted(() => clearInterval(poll))
</script>

<template>
  <div class="app-page scheduled-profile-switch-page">
    <PageHeader :title="t('nav.scheduledProfileSwitches')" subtitle="可为同一设备设置多个切换时间。通话中的设备等到空闲再执行。">
      <template #actions>
        <el-button :loading="loading" @click="refreshPlans">刷新计划</el-button>
        <el-button type="primary" @click="openCreatePlan">新建计划</el-button>
      </template>
    </PageHeader>

    <el-dialog v-model="createOpen" title="新建切卡计划" width="min(680px, calc(100vw - 32px))"
      :close-on-click-modal="false" :close-on-press-escape="!saving" :show-close="!saving">
      <el-form id="scheduled-profile-switch-form" label-position="top" :disabled="saving" @submit.prevent="createPlan">
        <el-alert v-if="formError" class="form-alert" :title="formError" type="error" :closable="false" show-icon />
        <div class="plan-fields">
          <el-form-item label="切换时间（北京时间）" required>
            <el-date-picker v-model="scheduledAt" type="datetime" format="YYYY-MM-DD HH:mm"
              value-format="YYYY-MM-DDTHH:mm" placeholder="选择日期和时间" />
          </el-form-item>
          <el-form-item label="设备" required>
            <el-select v-model="selectedDevices" :loading="devicesLoading" multiple filterable collapse-tags collapse-tags-tooltip
              placeholder="选择一台或多台设备">
              <el-option v-for="device in devices" :key="device.id" :label="device.name" :value="device.id" />
            </el-select>
            <div v-if="devicesError" class="status-detail" role="status">
              {{ devicesError }} <el-button link type="primary" @click="refreshDevices">重试读取</el-button>
            </div>
          </el-form-item>
        </div>

        <el-form-item v-for="id in selectedDevices" :key="id" :label="`${deviceName(id)} 的目标号码或档案`" required>
          <div class="target-field">
            <el-select v-model="targets[id]" :loading="profilesLoading[id]" filterable placeholder="选择目标号码或档案">
              <el-option v-for="profile in profileOptions[id] || []" :key="profile.key" :value="profile.key"
                :label="profile.label + (profile.active ? '（当前启用）' : '')" />
            </el-select>
            <el-button v-if="profileErrors[id]" link type="primary" @click="loadProfiles(id)">重试读取</el-button>
          </div>
          <span v-if="profileErrors[id]" class="status-detail" role="status">{{ profileErrors[id] }}</span>
        </el-form-item>

      </el-form>
      <template #footer>
        <el-button :disabled="saving" @click="createOpen = false">取消</el-button>
        <el-button type="primary" native-type="submit" form="scheduled-profile-switch-form" :loading="saving">保存计划</el-button>
      </template>
    </el-dialog>

    <section class="switch-history" aria-label="切卡计划">
      <header class="plan-list-heading">
        <h2>切卡计划</h2>
        <span v-if="batches.length" class="status-detail">显示 {{ batches.length }} 条计划</span>
      </header>
      <el-alert v-if="listError" :title="listError" type="error" :closable="false" show-icon />
      <el-empty v-else-if="!loading && !batches.length" description="暂无切卡计划" />
      <article v-for="batch in batches" :key="batch.id" class="ui-card switch-panel">
        <header class="plan-heading">
          <div>
            <h2>{{ billingDateTime(batch.scheduledAt) }}</h2>
            <span class="status-detail">{{ batch.items.length }} 台设备</span>
          </div>
          <el-button v-if="batch.canCancel" plain @click="cancelPlan(batch.id)">取消待切换设备</el-button>
        </header>
        <el-table :data="batch.items" row-key="id">
          <el-table-column label="设备" prop="device_name" min-width="155" />
          <el-table-column label="目标号码或档案" prop="profile_label" min-width="200" />
          <el-table-column label="执行状态" min-width="190">
            <template #default="{ row }">
              <el-tag :type="statusType[row.status as SwitchItem['status']]" effect="light">{{ statusText[row.status as SwitchItem['status']] }}</el-tag>
              <div v-if="row.message" class="status-detail">{{ row.message }}</div>
            </template>
          </el-table-column>
          <el-table-column label="完成时间" min-width="160">
            <template #default="{ row }">{{ billingDateTime(row.finished_at) }}</template>
          </el-table-column>
        </el-table>
      </article>
    </section>
  </div>
</template>

<style scoped>
.scheduled-profile-switch-page, .switch-history { display: grid; gap: 14px; }
.switch-panel { padding: 16px; min-width: 0; }
.switch-panel h2 { margin: 0 0 12px; font-size: 16px; }
.form-alert { margin-bottom: 12px; }
.plan-fields { display: grid; grid-template-columns: minmax(0, 220px) minmax(0, 1fr); gap: 16px; }
.plan-fields .el-date-editor, .plan-fields .el-select, .target-field .el-select { width: 100%; }
.target-field { display: flex; align-items: center; gap: 12px; width: min(100%, 560px); }
.plan-heading { display: flex; align-items: center; justify-content: space-between; gap: 12px; margin-bottom: 8px; }
.plan-heading h2 { margin-bottom: 2px; }
.plan-list-heading { display: flex; align-items: baseline; gap: 12px; }
.plan-list-heading h2 { margin: 0; font-size: 16px; }
.status-detail { color: var(--ui-muted); font-size: 12px; }
@media (max-width: 640px) {
  .plan-fields { grid-template-columns: 1fr; gap: 0; }
}
</style>
