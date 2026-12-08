<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import ResourceCollectionView, { type ResourceColumn, type ResourceRow } from '../components/resources/ResourceCollectionView.vue'
import ResourceEditorDrawer from '../components/resources/ResourceEditorDrawer.vue'
import { useResourceCollection } from '../composables/useResourceCollection'
import { useResourceDeletion } from '../composables/useResourceDeletion'
import { adminResourcesService } from '../services/admin-resources'
import { devicesService, type NetworkTerminal } from '../services/devices'
import { toAppError } from '../services/http'
import { useAuthStore } from '../stores/auth'
import type {
  NumberPoolMemberResource,
  NumberPoolResource,
  PhoneNumberResource
} from '../types/admin-resources'
import {
  e164Error,
  poolDescriptionError,
  poolNameError,
  selectDeviceNumberSources,
  validatePoolMembers
} from '../utils/resourceManagement'
import { displayStatus, displayValue, maskIdentifier, statusTone } from '../utils/resourcePresentation'
import { t } from '../i18n'

type DeviceNumberOption = { profileID: string; e164: string; label: string }
type PoolChoice = { id: string; label: string; source?: DeviceNumberOption; deviceHint?: string }
type PoolMemberDraft = Required<Pick<NumberPoolMemberResource, 'phone_number_id' | 'priority' | 'weight' | 'enabled'>> & {
  source?: DeviceNumberOption
}

const auth = useAuthStore()
const poolsState = useResourceCollection(adminResourcesService.numberPools)
const numbersState = useResourceCollection(adminResourcesService.phoneNumbers)
const cardsState = useResourceCollection(adminResourcesService.cards)
const terminals = ref<NetworkTerminal[]>([])
const { deletingID, confirmDeletion } = useResourceDeletion()

const poolDrawerOpen = ref(false)
const numberDrawerOpen = ref(false)
const busy = ref(false)
const formError = ref('')
const selectedPoolID = ref('')
const selectedNumberID = ref('')
let inventoryTimer: ReturnType<typeof window.setInterval>

onMounted(() => {
  inventoryTimer = window.setInterval(() => {
    if (!document.hidden && !busy.value && !poolDrawerOpen.value && !numberDrawerOpen.value && !numbersState.loading.value) {
      void numbersState.load()
    }
  }, 30_000)
})
onUnmounted(() => window.clearInterval(inventoryTimer))

const poolDraft = reactive({
  name: '',
  description: '',
  enabled: true,
  members: [] as PoolMemberDraft[]
})

const numberDraft = reactive({
  label: '',
  subscription_profile_id: '',
  status: 'available',
  allowedCallingCodes: '',
  sharedIncoming: false
})

const columns = computed<ResourceColumn[]>(() => [
  { key: 'members', label: t('resources.pools.members') },
  { key: 'available', label: t('resources.pools.availability') },
  { key: 'updated', label: t('resources.pools.updated'), compact: true }
])
const rows = computed<ResourceRow[]>(() => poolsState.items.value.map((pool, index) => {
  const status = pool.enabled === false
    ? t('resources.common.disabled')
    : displayStatus(pool.status, t('resources.common.pending'))
  return {
    id: displayValue(pool.id, `pool-${index}`),
    title: displayValue(pool.name, `${t('resources.pools.title')} ${index + 1}`),
    subtitle: displayValue(pool.description, t('resources.pools.subtitle')),
    status,
    tone: pool.enabled === false ? 'danger' : statusTone(pool.status),
    values: {
      members: t('resources.common.numberCount', { count: Number(pool.member_count ?? pool.members?.length ?? 0) }),
      available: t('resources.common.availableBusy', {
        available: Number(pool.available_count || 0),
        busy: Number(pool.occupied_count || 0)
      }),
      updated: displayValue(pool.updated_at)
    }
  }
}))

const poolByID = computed(() => new Map(poolsState.items.value.map(pool => [String(pool.id || ''), pool])))
const numberByID = computed(() => new Map(numbersState.items.value.map(number => [number.id, number])))
const numberSourceCards = computed(() => selectDeviceNumberSources(cardsState.items.value, numbersState.items.value))
const deviceNumberOptions = computed(() => {
  const result: DeviceNumberOption[] = []
  for (const card of numberSourceCards.value) {
    const profileID = card.active_profile_id || ''
    const e164 = card.detected_number || ''
    if (!card.device_id || !profileID || e164Error(e164)) continue
    const deviceLabel = card.device_name || card.device_id
    result.push({ profileID, e164, label: `${deviceLabel} · ${e164}` })
  }
  return result
})
const devicesWithoutNumbers = computed(() => numberSourceCards.value
  .filter(card => card.device_id && card.active_profile_id && card.status !== 'offline' && e164Error(card.detected_number || ''))
  .map(card => ({ id: card.active_profile_id ?? '', label: card.device_name || card.device_id || '' })))
const terminalsWithoutCards = computed(() => terminals.value.filter(terminal =>
  !cardsState.loading.value &&
  !cardsState.items.value.some(card => card.device_id?.startsWith(terminal.id + '~') && card.status !== 'offline')
))
const editingPool = computed(() => poolByID.value.get(selectedPoolID.value))
const editingNumber = computed(() => numberByID.value.get(selectedNumberID.value))
const importableDeviceNumbers = computed(() => deviceNumberOptions.value.filter(option =>
  !numbersState.items.value.some(number => number.e164 === option.e164 &&
    (number.device_verified || (number.subscription_profile_id && number.subscription_profile_id !== option.profileID)))
))
const catalogedDeviceNumbers = computed(() => {
  const importable = new Set(importableDeviceNumbers.value.map(option => option.profileID))
  return deviceNumberOptions.value.filter(option => !importable.has(option.profileID))
})
const deviceNumberLabels = {
  current: 'SIM 在位',
  not_present: 'SIM 不在位',
  not_current: '档案未在用',
  inactive_profile: 'eSIM 未启用',
  switching: '档案切换中',
  offline: '设备离线',
  unknown: '状态待确认',
  number_changed: '号码已更换',
  unverified: '号码未核验'
} as const

function numberStatus(number: PhoneNumberResource) {
  if (number.status === 'disabled') return { label: '已停用', tone: 'danger' } as const
  if (number.status === 'suspended') return { label: '已暂停', tone: 'warning' } as const
  const state = number.device_status ?? (number.device_verified ? 'unknown' : 'unverified')
  return { label: deviceNumberLabels[state], tone: state === 'current' ? 'success' : 'info' } as const
}

const numberStatuses = computed(() => new Map(numbersState.items.value.map(number => [number.id, numberStatus(number)])))

function numberDeviceLabel(number: PhoneNumberResource) {
  if (!number.device_id) return '暂无设备记录'
  if (number.device_name && number.device_name !== number.device_id) {
    return `${number.device_name}（${number.device_id}）`
  }
  return number.device_id
}

const poolChoices = computed<PoolChoice[]>(() => {
  const previouslySelected = new Set((editingPool.value?.members || []).map(member => member.phone_number_id))
  const choices: PoolChoice[] = numbersState.items.value
    .filter(number => number.device_verified || previouslySelected.has(number.id))
    .map(number => ({
      id: number.id,
      label: deviceNumberOptions.value.find(option =>
        option.profileID === number.subscription_profile_id && option.e164 === number.e164
      )?.label || numberLabel(number),
      deviceHint: number.device_status === 'current' ? undefined : numberStatus(number).label
    }))
  for (const option of importableDeviceNumbers.value) {
    if (choices.some(choice => numberByID.value.get(choice.id)?.e164 === option.e164)) continue
    choices.push({ id: `device:${option.profileID}`, label: option.label, source: option })
  }
  return choices
})

function numberLabel(number: PhoneNumberResource | undefined) {
  if (!number) return '未知号码'
  return [number.e164, number.label].filter(Boolean).join(' · ')
}

function refreshNumberSources() {
  void cardsState.load()
  void devicesService.listTerminals().then(result => {
    if (result.ok) terminals.value = result.data.terminals
  })
}

function openCreatePool() {
  selectedPoolID.value = ''
  Object.assign(poolDraft, { name: '', description: '', enabled: true, members: [] })
  formError.value = ''
  poolDrawerOpen.value = true
  refreshNumberSources()
}

function openEditPool(pool: NumberPoolResource | undefined) {
  if (!pool) return
  selectedPoolID.value = String(pool.id || '')
  Object.assign(poolDraft, {
    name: String(pool.name || ''),
    description: String(pool.description || ''),
    enabled: pool.enabled !== false,
    members: (pool.members || []).map(member => ({
      phone_number_id: member.phone_number_id,
      priority: Number(member.priority || 0),
      weight: Number(member.weight || 1),
      enabled: member.enabled !== false
    }))
  })
  formError.value = ''
  poolDrawerOpen.value = true
  refreshNumberSources()
}

function memberSelected(id: string) {
  return poolDraft.members.some(item => item.phone_number_id === id)
}

function setMemberSelected(choice: PoolChoice, value: unknown) {
  const selected = value === true
  const index = poolDraft.members.findIndex(item => item.phone_number_id === choice.id)
  if (selected && index < 0) poolDraft.members.push({ phone_number_id: choice.id, priority: 0, weight: 1, enabled: true, source: choice.source })
  if (!selected && index >= 0) poolDraft.members.splice(index, 1)
}

function memberDraft(id: string) {
  return poolDraft.members.find(item => item.phone_number_id === id)
}

function validatePoolDraft() {
  const numbers = poolDraft.members.map(member => member.source?.e164 || numberByID.value.get(member.phone_number_id)?.e164 || member.phone_number_id)
  if (new Set(numbers).size !== numbers.length) return '同一个号码不能重复加入号码池'
  return poolNameError(poolDraft.name) ||
    poolDescriptionError(poolDraft.description) ||
    validatePoolMembers(poolDraft.members)
}

async function savePool() {
  if (!auth.isAdmin || busy.value) return
  formError.value = validatePoolDraft()
  if (formError.value) return
  const existing = editingPool.value
  if (existing) {
    const disabling = existing.enabled !== false && !poolDraft.enabled
    try {
      await ElMessageBox.confirm(
        `${disabling ? '将停用该号码池。' : ''}将把「${existing.name || existing.id}」的成员替换为 ${poolDraft.members.length} 个号码。`,
        `更新号码池：${existing.name || existing.id}`,
        { confirmButtonText: '确认替换', cancelButtonText: '取消', type: disabling ? 'warning' : 'info', closeOnClickModal: false }
      )
    } catch (error) {
      if (error !== 'cancel' && error !== 'close') ElMessage.error(toAppError(error).message)
      return
    }
  }
  busy.value = true
  formError.value = ''
  try {
    const members = []
    for (const draft of poolDraft.members) {
      const { source, ...member } = draft
      if (source) {
        const number = await adminResourcesService.upsertPhoneNumber({ subscription_profile_id: source.profileID, e164: source.e164 })
        draft.phone_number_id = number.id
        draft.source = undefined
        member.phone_number_id = number.id
      }
      members.push(member)
    }
    const pool = existing
      ? await adminResourcesService.updateNumberPool(String(existing.id), {
        name: poolDraft.name.trim(), description: poolDraft.description.trim(), enabled: poolDraft.enabled
      })
      : await adminResourcesService.createNumberPool({
        name: poolDraft.name.trim(), description: poolDraft.description.trim(), enabled: poolDraft.enabled
      })
    const poolID = String(pool.id || existing?.id || '')
    if (!poolID) throw new Error('服务端未返回号码池 ID')
    await adminResourcesService.replaceNumberPoolMembers(poolID, members)
    await refreshAll()
    poolDrawerOpen.value = false
    ElMessage.success(existing ? '号码池已更新' : '号码池已创建')
  } catch (error) {
    formError.value = toAppError(error).message
    ElMessage.error(formError.value)
    await refreshAll()
  } finally {
    busy.value = false
  }
}

function openCreateNumber() {
  selectedNumberID.value = ''
  Object.assign(numberDraft, {
    label: '', subscription_profile_id: '', status: 'available', allowedCallingCodes: '', sharedIncoming: false
  })
  formError.value = ''
  numberDrawerOpen.value = true
  refreshNumberSources()
}

function openEditNumber(number: PhoneNumberResource) {
  selectedNumberID.value = number.id
  Object.assign(numberDraft, {
    label: number.label || '',
    subscription_profile_id: number.subscription_profile_id || '',
    status: number.status || 'available',
    allowedCallingCodes: number.allowed_calling_codes?.join('、') || '',
    sharedIncoming: number.shared_incoming === true
  })
  formError.value = ''
  numberDrawerOpen.value = true
}

const draftCallingCodes = computed(() => [...new Set(numberDraft.allowedCallingCodes.trim().split(/[\s,，、]+/).filter(Boolean))])

function validateNumberDraft() {
  if (!editingNumber.value && !importableDeviceNumbers.value.some(option => option.profileID === numberDraft.subscription_profile_id)) {
    return '请选择已识别号码的设备'
  }
  if ([...numberDraft.label.trim()].length > 128) return '标签不能超过 128 个字符'
  if (!['available', 'disabled', 'suspended'].includes(numberDraft.status)) return '请选择有效号码状态'
  if (draftCallingCodes.value.some(code => !/^\+[1-9][0-9]{0,2}$/.test(code))) return '请输入 +1、+44 这样的国际区号'
  return ''
}

async function saveNumber() {
  if (!auth.isAdmin || busy.value) return
  formError.value = validateNumberDraft()
  if (formError.value) return
  const existing = editingNumber.value
  if (existing) {
    try {
      await ElMessageBox.confirm(
        `将更新号码资源「${numberLabel(existing)}」的配置。`,
        `更新号码：${existing.e164}`,
        { confirmButtonText: '确认更新', cancelButtonText: '取消', type: 'warning', closeOnClickModal: false }
      )
    } catch (error) {
      if (error !== 'cancel' && error !== 'close') ElMessage.error(toAppError(error).message)
      return
    }
  }
  busy.value = true
  try {
    const option = importableDeviceNumbers.value.find(item => item.profileID === numberDraft.subscription_profile_id)
    await adminResourcesService.upsertPhoneNumber({
      id: existing?.id,
      label: numberDraft.label.trim(),
      subscription_profile_id: existing ? undefined : option?.profileID,
      e164: existing ? undefined : option?.e164,
      status: numberDraft.status,
      allowed_calling_codes: draftCallingCodes.value,
      shared_incoming: numberDraft.sharedIncoming
    })
    await refreshAll()
    numberDrawerOpen.value = false
    ElMessage.success(existing ? '号码资源已更新' : '号码资源已创建')
  } catch (error) {
    formError.value = toAppError(error).message
    ElMessage.error(formError.value)
  } finally {
    busy.value = false
  }
}

async function refreshAll() {
  await Promise.all([poolsState.load(), numbersState.load(), cardsState.load()])
}

function deletePool(pool: NumberPoolResource | undefined) {
  if (!auth.isAdmin || !pool?.id) return
  return confirmDeletion({
    id: pool.id,
    title: '删除号码池',
    message: `删除「${pool.name}」会移除池内的号码关联。号码仍可在号码资源中使用。`,
    remove: adminResourcesService.deleteNumberPool,
    refresh: refreshAll
  })
}

function deleteNumber(number: PhoneNumberResource) {
  if (!auth.isAdmin || !number.id) return
  return confirmDeletion({
    id: number.id,
    title: '删除号码资源',
    message: `确定从号码资源删除「${number.e164}」？以后可从设备重新导入。`,
    remove: adminResourcesService.deletePhoneNumber,
    refresh: refreshAll
  })
}
</script>

<template>
  <div class="pool-management-page">
    <ResourceCollectionView
      :title="t('resources.pools.title')"
      :subtitle="t('resources.pools.subtitle')"
      :count-label="t('resources.pools.count', { count: rows.length })"
      :rows="rows"
      :columns="columns"
      :loading="poolsState.loading.value"
      :error="poolsState.error.value"
      :last-ok-at="poolsState.lastOkAt.value"
      :empty-title="t('resources.pools.empty')"
      :empty-subtitle="t('resources.pools.emptyHint')"
      @refresh="refreshAll"
    >
      <template v-if="auth.isAdmin" #actions>
        <el-button @click="openCreateNumber">新增号码</el-button>
        <el-button type="primary" @click="openCreatePool">新建号码池</el-button>
      </template>
      <template v-if="auth.isAdmin" #row-actions="{ row }">
        <el-button type="primary" plain @click="openEditPool(poolByID.get(row.id))">编辑号码池</el-button>
        <el-button type="danger" plain :loading="deletingID === row.id" @click="deletePool(poolByID.get(row.id))">删除</el-button>
      </template>
    </ResourceCollectionView>

    <section class="number-catalog ui-card" aria-label="号码资源">
      <header>
        <div>
          <span>PHONE NUMBER INVENTORY</span>
          <strong>号码资源</strong>
          <p>号码状态会随设备当前的 SIM 或 eSIM 档案更新。</p>
        </div>
        <el-button v-if="auth.isAdmin" type="primary" plain @click="openCreateNumber">新增号码</el-button>
      </header>
      <p v-if="numbersState.error.value" class="catalog-error" role="alert">{{ numbersState.error.value.message }}</p>
      <div v-else-if="numbersState.loading.value && !numbersState.items.value.length" class="catalog-empty">正在读取号码资源……</div>
      <div v-else-if="!numbersState.items.value.length" class="catalog-empty">暂无号码资源。可从设备选择号码，或在号码池内直接勾选。</div>
      <div v-else class="number-grid">
        <article v-for="number in numbersState.items.value" :key="number.id">
          <div>
            <strong>{{ number.e164 }}</strong>
            <small>{{ number.label || '未设标签' }}</small>
          </div>
          <el-tag :type="numberStatuses.get(number.id)?.tone">
            {{ numberStatuses.get(number.id)?.label }}
          </el-tag>
          <p class="number-device">
            <span>{{ !number.device_id || number.device_status === 'current' || number.device_status === 'inactive_profile' ? '所属设备' : '上次所属设备' }}</span>
            <b>{{ numberDeviceLabel(number) }}</b>
          </p>
          <p>Profile：{{ number.subscription_profile_id ? maskIdentifier(number.subscription_profile_id) : '未绑定' }}</p>
          <p>可拨区号 {{ number.allowed_calling_codes?.join('、') || '不限' }}</p>
          <div v-if="auth.isAdmin" class="number-actions">
            <el-button @click="openEditNumber(number)">编辑号码</el-button>
            <el-button type="danger" plain :loading="deletingID === number.id" @click="deleteNumber(number)">删除</el-button>
          </div>
        </article>
      </div>
    </section>
  </div>

  <ResourceEditorDrawer
    v-if="auth.isAdmin"
    v-model="poolDrawerOpen"
    :title="editingPool ? `编辑号码池 · ${editingPool.name}` : '新建号码池'"
    subtitle="保存时会用当前选择替换池内号码。给用户绑定号码请前往「用户管理 → 套餐设置」。"
    :busy="busy"
  >
    <p v-if="formError" class="resource-form-error" role="alert">{{ formError }}</p>
    <el-form class="resource-editor-form" label-position="top">
      <el-form-item label="号码池名称" required>
        <el-input v-model="poolDraft.name" maxlength="128" show-word-limit autocomplete="off" />
      </el-form-item>
      <el-form-item label="说明">
        <el-input v-model="poolDraft.description" type="textarea" :rows="3" maxlength="512" show-word-limit />
      </el-form-item>
      <el-form-item label="号码池状态">
        <el-switch v-model="poolDraft.enabled" inline-prompt active-text="启用" inactive-text="停用" />
      </el-form-item>
    </el-form>

    <section class="resource-editor-section">
      <header>
        <div><strong>号码成员</strong><p>从已添加的设备选择号码。已选 {{ poolDraft.members.length }} 个。</p></div>
      </header>
      <p v-if="numbersState.error.value" class="resource-form-error">{{ numbersState.error.value.message }}</p>
      <div v-else-if="poolChoices.length" class="resource-choice-list">
        <article v-for="choice in poolChoices" :key="choice.id" class="resource-choice-row">
          <el-checkbox :model-value="memberSelected(choice.id)" @change="setMemberSelected(choice, $event)">
            {{ choice.label }}{{ choice.deviceHint ? ' · ' + choice.deviceHint : '' }}
          </el-checkbox>
          <div v-if="memberSelected(choice.id)" class="resource-choice-options">
            <el-input-number v-model="memberDraft(choice.id)!.priority" :min="0" :step="1" controls-position="right" />
            <el-input-number v-model="memberDraft(choice.id)!.weight" :min="1" :step="1" controls-position="right" />
            <small>优先级</small><small>权重</small>
          </div>
        </article>
      </div>
      <p v-else-if="cardsState.error.value" class="resource-form-error">{{ cardsState.error.value.message }}</p>
      <p v-else class="resource-form-hint">
        {{ cardsState.loading.value ? '正在读取设备号码……' : '暂无可选号码。请在设备管理中确认 SIM 已识别到本机号码。' }}
      </p>
      <p v-if="devicesWithoutNumbers.length" class="resource-form-hint">
        暂未读到本机号码的设备：{{ devicesWithoutNumbers.map(device => device.label).join('、') }}。读取到号码后即可选择。
      </p>
      <p v-for="terminal in terminalsWithoutCards" :key="terminal.id" class="resource-form-hint">
        {{ terminal.name }} · {{ terminal.online ? '暂无可入池的 SIM 号码' : '终端离线' }}
      </p>
    </section>

    <template #actions>
      <el-button type="primary" :loading="busy" @click="savePool">保存号码池</el-button>
    </template>
  </ResourceEditorDrawer>

  <ResourceEditorDrawer
    v-if="auth.isAdmin"
    v-model="numberDrawerOpen"
    :title="editingNumber ? `编辑号码 · ${editingNumber.e164}` : '新增号码'"
    :subtitle="editingNumber ? '维护号码标签、状态与外呼白名单。' : '从已添加的设备中选择系统识别到的 SIM 号码。'"
    :busy="busy"
  >
    <p v-if="formError" class="resource-form-error" role="alert">{{ formError }}</p>
    <el-form class="resource-editor-form" label-position="top">
      <el-form-item v-if="editingNumber" label="设备号码">
        <span>{{ editingNumber.e164 }}</span>
      </el-form-item>
      <el-form-item v-else label="设备号码" required>
        <el-select v-model="numberDraft.subscription_profile_id" filterable :loading="cardsState.loading.value" placeholder="选择设备和号码">
          <el-option v-for="option in importableDeviceNumbers" :key="option.profileID" :label="option.label" :value="option.profileID" />
          <el-option
            v-for="device in devicesWithoutNumbers"
            :key="device.id"
            :label="`${device.label} · 未读到本机号码`"
            :value="device.id"
            disabled
          />
          <el-option
            v-for="option in catalogedDeviceNumbers"
            :key="option.profileID"
            :label="`${option.label} · 已在号码资源`"
            :value="option.profileID"
            disabled
          />
        </el-select>
        <p v-if="cardsState.error.value" class="resource-form-error">{{ cardsState.error.value.message }}</p>
        <p v-else-if="!cardsState.loading.value && !importableDeviceNumbers.length && !devicesWithoutNumbers.length && !catalogedDeviceNumbers.length" class="resource-form-hint">
          请在设备管理中确认 SIM 已识别到本机号码。
        </p>
        <p v-for="terminal in terminalsWithoutCards" :key="terminal.id" class="resource-form-hint">
          {{ terminal.name }} · {{ terminal.online ? '暂无可入池的 SIM 号码' : '终端离线' }}
        </p>
      </el-form-item>
      <el-form-item label="标签">
        <el-input v-model="numberDraft.label" maxlength="128" placeholder="例如：美国客服线" />
      </el-form-item>
      <el-form-item label="号码状态" required>
        <el-select v-model="numberDraft.status">
          <el-option label="可用" value="available" />
          <el-option label="已停用" value="disabled" />
          <el-option label="已暂停" value="suspended" />
        </el-select>
      </el-form-item>
      <el-form-item label="外呼区号白名单">
        <el-input v-model="numberDraft.allowedCallingCodes" type="textarea" :rows="2" placeholder="+1、+44、+852" aria-label="外呼区号白名单" />
        <p class="resource-form-hint">多个区号用逗号或空格分开。留空表示不限。+1 包含美国、加拿大等共用此区号的地区。</p>
      </el-form-item>
      <el-form-item label="共享接听">
        <el-switch v-model="numberDraft.sharedIncoming" aria-label="共享接听" />
        <p class="resource-form-hint">开启后，首位用户接通时，另一位获准接听的用户可以加入同一通话。</p>
      </el-form-item>
    </el-form>
    <template #actions>
      <el-button type="primary" :loading="busy" @click="saveNumber">保存号码</el-button>
    </template>
  </ResourceEditorDrawer>
</template>

<style scoped>
.pool-management-page { width: 100%; max-width: 1500px; margin: 0 auto; display: grid; gap: 18px; }
.number-catalog { overflow: hidden; }
.number-catalog > header { min-height: 88px; padding: 17px 20px; display: flex; align-items: center; justify-content: space-between; gap: 16px; border-bottom: 1px solid var(--ui-border); }
.number-catalog > header > div { display: grid; gap: 3px; }
.number-catalog > header span { color: var(--ui-primary); font: 500 var(--ui-font-caption)/1.2 var(--ui-font-mono); letter-spacing: .08em; }
.number-catalog > header strong { color: var(--ui-text); font-size: 17px; }
.number-catalog > header p { margin: 0; color: var(--ui-text-muted); font-size: 12px; }
.number-grid { padding: 14px; display: grid; grid-template-columns: repeat(auto-fit, minmax(260px, 1fr)); gap: 10px; }
.number-grid article { min-width: 0; padding: 14px; display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: 10px; align-items: start; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-lg); background: var(--ui-surface-muted); }
.number-grid article > div { min-width: 0; display: grid; gap: 3px; }
.number-grid strong { overflow-wrap: anywhere; color: var(--ui-text); font: 650 14px/1.3 var(--ui-font-mono); }
.number-grid small, .number-grid p { overflow-wrap: anywhere; color: var(--ui-text-muted); font-size: 12px; }
.number-grid p { margin: 0; grid-column: 1 / -1; }
.number-grid .number-device { display: flex; flex-wrap: wrap; gap: 4px 8px; }
.number-device b { color: var(--ui-text); font-weight: 600; }
.number-grid article > .number-actions { grid-column: 1 / -1; display: flex; flex-wrap: wrap; gap: 8px; }
.number-actions .el-button { min-height: 40px; margin: 0; }
.catalog-empty, .catalog-error { margin: 0; padding: 28px 20px; text-align: center; color: var(--ui-text-muted); font-size: 13px; }
.catalog-error { color: var(--ui-danger); }
.resource-choice-options { grid-template-columns: repeat(2, minmax(0, 1fr)); }
.resource-choice-options small { text-align: center; }

@media (max-width: 900px) {
  .number-catalog > header { align-items: flex-start; }
}
@media (max-width: 600px) {
  .number-catalog > header { padding: 15px; display: grid; }
  .number-catalog > header .el-button { width: 100%; min-height: 44px; }
  .number-grid { padding: 10px; grid-template-columns: 1fr; }
}
</style>
