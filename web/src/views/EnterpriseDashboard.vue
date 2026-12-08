<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import PageHeader from '../components/PageHeader.vue'
import { billingToday } from '../services/billing'
import { enterpriseService, type EnterpriseActivity, type EnterpriseCallDirection, type EnterpriseDashboard } from '../services/enterprises'
import { toAppError } from '../services/http'

const today = billingToday()
const dates = ref<[string, string]>([today, today])
const direction = ref<EnterpriseCallDirection>('')
const report = ref<EnterpriseDashboard>()
const error = ref('')
const loading = ref(false)
let revision = 0

const metricColumns = [
  { key: 'tasks', label: '呼叫任务' }, { key: 'tasks_dialed', label: '已拨任务' },
  { key: 'calls', label: '通话数' }, { key: 'answered', label: '接通数' },
  { key: 'unanswered', label: '未接通数' }
] as const
const qualityColumns = [
  { key: 'quality_calls', label: '质检录音' }, { key: 'quality_ready', label: '已转写' },
  { key: 'quality_pending', label: '待复核' }, { key: 'quality_confirmed', label: '确认违规' }
] as const
const number = new Intl.NumberFormat('zh-CN')
const percent = new Intl.NumberFormat('zh-CN', { style: 'percent', maximumFractionDigits: 1 })
const totals = computed(() => {
  const result: EnterpriseActivity = {
    tasks: 0, tasks_dialed: 0, calls: 0, answered: 0, unanswered: 0, connected_seconds: 0,
    quality_calls: 0, quality_ready: 0, quality_pending: 0, quality_confirmed: 0
  }
  for (const employee of report.value?.employees ?? []) {
    for (const key of Object.keys(result) as Array<keyof EnterpriseActivity>) result[key] += employee[key]
  }
  return result
})

function answerRate(answered: number, calls: number) {
  return calls ? percent.format(answered / calls) : '—'
}

function callDuration(seconds: number) {
  const hours = Math.floor(seconds / 3600)
  const minutes = String(Math.floor((seconds % 3600) / 60)).padStart(2, '0')
  const remaining = String(seconds % 60).padStart(2, '0')
  return `${hours}小时${minutes}分${remaining}秒`
}

async function load() {
  const [from, to] = dates.value ?? []
  if (!from || !to) return
  const request = ++revision
  loading.value = true
  error.value = ''
  report.value = undefined
  try {
    const result = await enterpriseService.dashboard({ from, to, direction: direction.value })
    if (request === revision) report.value = result
  } catch (cause) {
    if (request === revision) error.value = toAppError(cause).message
  } finally {
    if (request === revision) loading.value = false
  }
}

onMounted(load)
</script>

<template>
  <main class="app-page enterprise-dashboard">
    <PageHeader title="企业总控台" subtitle="按员工查看呼叫任务、通话表现和质检结果。">
      <template #actions>
        <RouterLink class="enterprise-link" to="/enterprises">查看企业账单</RouterLink>
      </template>
    </PageHeader>

    <section class="ui-card filters-panel" aria-label="统计筛选">
      <form class="filters" @submit.prevent="load">
        <label class="filter-field">
          <span>日期范围（北京时间）</span>
          <el-date-picker v-model="dates" type="daterange" value-format="YYYY-MM-DD" :clearable="false"
            start-placeholder="开始日期" end-placeholder="结束日期" aria-label="日期范围（北京时间）" />
        </label>
        <label class="filter-field">
          <span>通话方向</span>
          <el-select v-model="direction" :empty-values="[null, undefined]" aria-label="通话方向">
            <el-option label="呼入与呼出" value="" />
            <el-option label="仅呼出" value="outbound" />
            <el-option label="仅呼入" value="inbound" />
          </el-select>
        </label>
        <el-button type="primary" native-type="submit" :loading="loading">查询</el-button>
      </form>
    </section>

    <el-alert v-if="error" :title="error" type="error" :closable="false" />
    <p v-if="loading" role="status" class="load-status">正在统计企业通话与任务…</p>
    <template v-if="report">
      <dl class="summary" aria-label="企业通话汇总">
        <div v-for="column in metricColumns" :key="column.key" class="ui-card summary-item">
          <dt>{{ column.label }}</dt><dd>{{ number.format(totals[column.key]) }}</dd>
        </div>
        <div class="ui-card summary-item duration-total"><dt>通话时长</dt><dd>{{ callDuration(totals.connected_seconds) }}</dd></div>
        <div class="ui-card summary-item"><dt>接通率</dt><dd>{{ answerRate(totals.answered, totals.calls) }}</dd></div>
      </dl>

      <section class="ui-card employee-panel" aria-labelledby="enterprise-employees">
        <header class="panel-heading">
          <div>
            <h2 id="enterprise-employees">员工统计</h2>
            <p>{{ report.employees.length }} 个企业成员</p>
          </div>
          <RouterLink v-if="report.quality_enabled" class="enterprise-link" to="/call-quality">查看通话质检</RouterLink>
        </header>
        <el-table :data="report.employees" row-key="user_id" empty-text="暂无企业成员" aria-label="按员工统计">
          <el-table-column prop="username" label="员工" min-width="155" sortable>
            <template #default="{ row }">
              <div class="employee-name">{{ row.username }}</div>
              <span class="employee-role">{{ row.enterprise_role === 'admin' ? '企业管理员' : '企业员工' }}{{ row.disabled ? ' · 已停用' : '' }}</span>
            </template>
          </el-table-column>
          <el-table-column label="任务与通话" align="center">
            <el-table-column v-for="column in metricColumns" :key="column.key" :prop="column.key" :label="column.label"
              align="right" min-width="95" sortable />
            <el-table-column prop="connected_seconds" label="通话时长" align="right" min-width="128" sortable>
              <template #default="{ row }">{{ callDuration(row.connected_seconds) }}</template>
            </el-table-column>
            <el-table-column label="接通率" align="right" min-width="88">
              <template #default="{ row }">{{ answerRate(row.answered, row.calls) }}</template>
            </el-table-column>
          </el-table-column>
          <el-table-column v-if="report.quality_enabled" label="通话质检" align="center">
            <el-table-column v-for="column in qualityColumns" :key="column.key" :prop="column.key" :label="column.label"
              align="right" min-width="98" sortable />
          </el-table-column>
        </el-table>
        <footer class="metric-note">
          <p>任务按任务日期统计。通话按开始时间统计已结束的呼叫，通话时长从接通开始累计。接通按通话信令记录。</p>
          <p v-if="report.quality_enabled">质检按通话数统计。待复核和确认违规根据该通话最新的有效复核结果计算。</p>
          <p v-else>本企业尚未开通通话质检。</p>
        </footer>
      </section>
    </template>
  </main>
</template>

<style scoped>
.enterprise-dashboard { display: grid; gap: 14px; min-width: 0; }
.filters-panel { padding: 14px 16px; }
.filters { display: flex; align-items: end; gap: 12px; flex-wrap: wrap; }
.filter-field { display: grid; gap: 6px; min-width: 0; color: var(--ui-text-muted); }
.filter-field :deep(.el-date-editor) { width: min(285px, 76vw); }
.filter-field :deep(.el-select) { width: 136px; }
.enterprise-link { color: var(--ui-primary, var(--el-color-primary)); font-weight: 600; }
.summary { display: grid; grid-template-columns: repeat(auto-fit, minmax(110px, 1fr)); gap: 10px; margin: 0; }
.summary-item { padding: 12px 14px; }
.summary-item dt, .employee-role, .metric-note, .load-status { color: var(--ui-text-muted); font-size: var(--ui-font-body-sm); }
.summary-item dd { margin: 4px 0 0; font-size: 1.35rem; font-weight: 650; font-variant-numeric: tabular-nums; }
.duration-total dd { font-size: 1.1rem; overflow-wrap: anywhere; }
.employee-panel { min-width: 0; overflow: hidden; }
.panel-heading { display: flex; justify-content: space-between; align-items: center; gap: 14px; flex-wrap: wrap; padding: 14px 16px; }
.panel-heading h2 { font-size: 1rem; margin: 0; }
.panel-heading p { color: var(--ui-text-muted); margin: 3px 0 0; }
.employee-name { font-weight: 600; }
.metric-note { padding: 10px 16px; }
.metric-note p { margin: 4px 0; }
</style>
