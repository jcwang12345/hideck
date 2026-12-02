<script setup lang="ts">
import { computed, ref } from 'vue'
import ResourceCollectionView, { type ResourceColumn, type ResourceRow } from '../components/resources/ResourceCollectionView.vue'
import { useResourceCollection } from '../composables/useResourceCollection'
import { adminResourcesService } from '../services/admin-resources'
import { cny } from '../services/billing'
import type { CallRecordFilterOptions, CallRecordFilters, CallResourceType } from '../types/admin-resources'
import { displayDate, displayDuration, displayStatus, displayValue, statusTone } from '../utils/resourcePresentation'
import { t } from '../i18n'

const pageSize = 50
const page = ref(0)
const selectedType = ref<CallResourceType>('device')
const selectedResource = ref('')
const selectedPool = ref('')
const selectedCaller = ref('')
const startedFrom = ref('')
const startedTo = ref('')
const filterError = ref('')
let applied: CallRecordFilters = {}
const optionsState = useResourceCollection(async () => [await adminResourcesService.callRecordFilterOptions()])
const options = computed<CallRecordFilterOptions | undefined>(() => optionsState.items.value[0])
const resourceTypes = ['device', 'card', 'profile', 'number'] as const
const state = useResourceCollection(async () => [
  await adminResourcesService.callRecords({ ...applied, limit: pageSize, offset: page.value * pageSize })
])
const results = computed(() => state.items.value[0])

function loadPage(index: number) {
  page.value = index
  state.items.value = []
  void state.load()
}

function search() {
  const from = startedFrom.value && new Date(startedFrom.value)
  const to = startedTo.value && new Date(startedTo.value)
  if ((from && Number.isNaN(from.getTime())) || (to && Number.isNaN(to.getTime())) ||
      (from && to && from >= to)) {
    filterError.value = t('resources.calls.invalidRange')
    return
  }
  filterError.value = ''
  applied = {
    resource_type: selectedResource.value ? selectedType.value : undefined,
    resource_id: selectedResource.value || undefined,
    pool_id: selectedPool.value || undefined,
    caller: selectedCaller.value || undefined,
    started_from: from ? from.toISOString() : undefined,
    started_to: to ? to.toISOString() : undefined
  }
  loadPage(0)
}

function reset() {
  selectedType.value = 'device'
  selectedResource.value = selectedPool.value = selectedCaller.value = startedFrom.value = startedTo.value = ''
  search()
}

function refresh() {
  void state.load()
  void optionsState.load()
}

const columns = computed<ResourceColumn[]>(() => [
  { key: 'device', label: t('resources.calls.device') },
  { key: 'line', label: t('resources.calls.line') },
  { key: 'duration', label: t('resources.calls.duration') },
  { key: 'billing', label: '套餐 / 通话费' },
  { key: 'started', label: t('resources.calls.started'), compact: true }
])
const rows = computed<ResourceRow[]>(() => (results.value?.call_records ?? []).map((record, index) => {
  const status = displayStatus(record.status, t('resources.common.unknownResult'))
  const peer = displayValue(record.peer, t('resources.common.unknownNumber'))
  return {
    id: displayValue(record.id || record.call_id, `call-${index}`),
    title: `${record.direction === 'inbound' ? t('resources.common.inbound') : t('resources.common.outbound')} · ${peer}`,
    subtitle: displayValue(record.end_reason, `Call ${displayValue(record.call_id)}`),
    status,
    tone: statusTone(record.status),
    values: {
      device: displayValue(record.device_id),
      line: `${displayValue(record.pool_name, t('resources.common.defaultLine'))} · ${displayValue(record.direction === 'inbound' ? record.peer : record.local_number)}`,
      duration: displayDuration(record.duration_seconds),
      billing: record.billing?.ended_at
        ? `${record.billing.plan_name} · ${record.billing.billed_seconds} 秒 · ${cny(record.billing.charge_cents)}`
        : '—',
      started: displayDate(record.started_at)
    }
  }
}))
</script>

<template>
  <ResourceCollectionView
    :title="t('resources.calls.title')"
    :subtitle="t('resources.calls.subtitle')"
    :count-label="t('resources.calls.count', { count: rows.length })"
    :rows="rows"
    :columns="columns"
    :loading="state.loading.value"
    :error="state.error.value"
    :last-ok-at="state.lastOkAt.value"
    :empty-title="t('resources.calls.empty')"
    :empty-subtitle="t('resources.calls.emptyHint')"
    @refresh="refresh"
  >
    <template #filters>
      <form class="call-filters ui-card" :aria-label="t('resources.calls.search')" @submit.prevent="search">
        <label>
          <span>{{ t('resources.calls.resourceType') }}</span>
          <select v-model="selectedType" name="resource_type" @change="selectedResource = ''">
            <option v-for="type in resourceTypes" :key="type" :value="type">{{ t(`resources.calls.${type}`) }}</option>
          </select>
        </label>
        <label>
          <span>{{ t('resources.calls.resource') }}</span>
          <select v-model="selectedResource" name="resource_id">
            <option value="">{{ t('resources.calls.all') }}</option>
            <option v-for="item in options?.resources[selectedType]" :key="item.value" :value="item.value">{{ item.label }}</option>
          </select>
        </label>
        <label>
          <span>{{ t('resources.calls.pool') }}</span>
          <select v-model="selectedPool" name="pool_id">
            <option value="">{{ t('resources.calls.all') }}</option>
            <option v-for="item in options?.pools" :key="item.value" :value="item.value">{{ item.label }}</option>
          </select>
        </label>
        <label>
          <span>{{ t('resources.calls.caller') }}</span>
          <select v-model="selectedCaller" name="caller">
            <option value="">{{ t('resources.calls.all') }}</option>
            <option v-for="item in options?.callers" :key="item.value" :value="item.value">{{ item.label }}</option>
          </select>
        </label>
        <label>
          <span>{{ t('resources.calls.startedFrom') }}</span>
          <input v-model="startedFrom" name="started_from" type="datetime-local">
        </label>
        <label>
          <span>{{ t('resources.calls.startedTo') }}</span>
          <input v-model="startedTo" name="started_to" type="datetime-local">
        </label>
        <div class="filter-actions">
          <el-button type="primary" native-type="submit" :loading="state.loading.value">{{ t('resources.calls.search') }}</el-button>
          <el-button :disabled="state.loading.value" @click="reset">{{ t('resources.calls.reset') }}</el-button>
          <span v-if="filterError" role="alert">{{ filterError }}</span>
          <span v-else-if="optionsState.error.value" role="status">{{ t('resources.calls.optionsError') }}</span>
        </div>
      </form>
    </template>
    <template v-if="page > 0 || results?.has_more" #pagination>
      <nav class="call-pagination" :aria-label="t('resources.calls.title')">
        <el-button :disabled="page === 0 || state.loading.value" @click="loadPage(page - 1)">{{ t('resources.calls.previous') }}</el-button>
        <span>{{ t('resources.calls.page', { page: page + 1 }) }}</span>
        <el-button :disabled="!results?.has_more || state.loading.value" @click="loadPage(page + 1)">{{ t('resources.calls.next') }}</el-button>
      </nav>
    </template>
  </ResourceCollectionView>
</template>

<style scoped>
.call-filters {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(min(100%, 178px), 1fr));
  gap: 12px;
  margin-bottom: 16px;
  padding: 16px 18px;
  background: var(--ui-surface);
}
.call-filters label { min-width: 0; display: grid; gap: 6px; color: var(--ui-text-muted); font-size: var(--ui-font-caption); }
.call-filters :is(select, input) {
  width: 100%;
  min-width: 0;
  min-height: 40px;
  padding: 0 8px;
  border: 1px solid var(--ui-border);
  border-radius: var(--ui-radius-md);
  background: var(--ui-surface);
  color: var(--ui-text);
  font: inherit;
}
.filter-actions, .call-pagination { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.filter-actions { grid-column: 1 / -1; }
.filter-actions span { color: var(--ui-danger); font-size: var(--ui-font-caption); }
.call-pagination { justify-content: flex-end; padding: 12px 18px; border-top: 1px solid var(--ui-border); }
.filter-actions :deep(.el-button), .call-pagination :deep(.el-button) { margin: 0; }
</style>
