<script setup lang="ts">
import { computed, ref } from 'vue'
import ErrorState from './ErrorState.vue'
import { useResourceCollection } from '../composables/useResourceCollection'
import { billingDateTime } from '../services/billing'
import { enterpriseService, type EnterpriseActivityFilter } from '../services/enterprises'
import { displayDuration, displayStatus } from '../utils/resourcePresentation'

const props = defineProps<{ userId: string; filter: EnterpriseActivityFilter }>()
const pageSize = 50
const page = ref(1)
const state = useResourceCollection(async () => [
  await enterpriseService.employeeCallRecords(props.userId, {
    ...props.filter, offset: (page.value - 1) * pageSize
  })
])
const results = computed(() => state.items.value[0])
const directionLabels = { '': '呼入与呼出', inbound: '呼入', outbound: '呼出' }

function loadPage(next: number) {
  page.value = next
  void state.load()
}
</script>

<template>
  <p class="history-filter">
    {{ filter.from }} 至 {{ filter.to }}（北京时间） · {{ directionLabels[filter.direction] }}
    <span v-if="filter.duration_gt_10"> · 通话时长大于 10 秒</span>
  </p>
  <ErrorState
    v-if="state.error.value"
    :message="state.error.value.message"
    :status-code="state.error.value.status"
    @retry="state.load"
  />
  <el-table
    v-else
    v-loading="state.loading.value"
    :data="results?.call_records ?? []"
    row-key="call_id"
    empty-text="该时段暂无通话记录"
    aria-label="员工通话记录"
  >
    <el-table-column label="时间（北京时间）" min-width="163">
      <template #default="{ row }">{{ billingDateTime(row.started_at) }}</template>
    </el-table-column>
    <el-table-column label="方向" width="65">
      <template #default="{ row }">{{ directionLabels[row.direction as 'inbound' | 'outbound'] }}</template>
    </el-table-column>
    <el-table-column prop="peer" label="对方号码" min-width="124">
      <template #default="{ row }">{{ row.peer || '—' }}</template>
    </el-table-column>
    <el-table-column prop="source_number" label="本机号码" min-width="124">
      <template #default="{ row }">{{ row.source_number || '—' }}</template>
    </el-table-column>
    <el-table-column label="状态" min-width="95">
      <template #default="{ row }">
        {{ row.outcome_kind === 'not_placed' ? '未拨出' : row.status === 'failed' && row.answered ? '接通后中断' : displayStatus(row.status, '未知') }}
      </template>
    </el-table-column>
    <el-table-column label="接通时长" width="90" align="right">
      <template #default="{ row }">{{ displayDuration(row.duration_seconds) }}</template>
    </el-table-column>
  </el-table>
  <nav v-if="page > 1 || results?.has_more" class="history-pagination" aria-label="通话记录分页">
    <el-button :disabled="page <= 1 || state.loading.value" @click="loadPage(page - 1)">上一页</el-button>
    <span>第 {{ page }} 页</span>
    <el-button :disabled="!results?.has_more || state.loading.value || !!state.error.value" @click="loadPage(page + 1)">下一页</el-button>
  </nav>
</template>

<style scoped>
.history-filter { margin: 0 0 12px; color: var(--ui-text-muted); font-size: 13px; }
.history-pagination { display: flex; justify-content: flex-end; align-items: center; gap: 10px; margin-top: 14px; }
</style>
