<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import {
  ArrowDownload24Regular, Call24Regular, CallCheckmark24Regular,
  Clock24Regular, DataBarVertical24Regular, Document24Regular, PeopleTeam24Regular,
  TaskListSquareLtr24Regular
} from '@vicons/fluent'
import EnterpriseCallTrend from '../components/EnterpriseCallTrend.vue'
import EnterpriseEmployeeCalls from '../components/EnterpriseEmployeeCalls.vue'
import { billingToday } from '../services/billing'
import {
  enterpriseService, type EnterpriseActivity, type EnterpriseActivityFilter, type EnterpriseCallDirection,
  type EnterpriseDashboard, type EnterpriseDownloadKind, type EnterpriseEmployeeActivity
} from '../services/enterprises'
import { toAppError } from '../services/http'
import { departmentOptions } from '../utils/enterpriseDepartments'

type DateRange = [string, string]

const datePresets = [
  { label: '今天', days: 1 },
  { label: '最近7天', days: 7 },
  { label: '最近30天', days: 30 }
] as const
const directionOptions = [
  { label: '呼入与呼出', value: '' },
  { label: '呼出', value: 'outbound' },
  { label: '呼入', value: 'inbound' }
] as const

function recentDates(days: number, today = billingToday()): DateRange {
  const start = new Date(today + 'T00:00:00Z')
  start.setUTCDate(start.getUTCDate() - days + 1)
  return [start.toISOString().slice(0, 10), today]
}

const dates = ref<DateRange>(recentDates(7))
const direction = ref<EnterpriseCallDirection>('')
const durationOverTenSeconds = ref(false)
const preset = computed(() => datePresets.find(({ days }) => {
  const [from, to] = recentDates(days)
  return dates.value?.[0] === from && dates.value?.[1] === to
})?.days ?? 0)

const report = ref<EnterpriseDashboard>()
const loadedFilter = ref<EnterpriseActivityFilter>()
const departmentChoices = computed(() => departmentOptions(report.value?.departments ?? []))
const departmentNames = computed(() => new Map(departmentChoices.value.map(row => [row.id, row.label])))
const selectedEmployee = ref<EnterpriseEmployeeActivity>()
const showDetails = ref(false)
const callsEmployee = ref<EnterpriseEmployeeActivity>()
const showCallRecords = ref(false)
const downloadOpen = ref(false)
const downloadEmployees = ref<string[]>([])
const downloading = ref<EnterpriseDownloadKind>()
const downloadError = ref('')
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
const points = new Intl.NumberFormat('zh-CN', { signDisplay: 'exceptZero', maximumFractionDigits: 1 })
const totals = computed(() => {
  const result: EnterpriseActivity = {
    tasks: 0, tasks_dialed: 0, calls: 0, answered: 0, unanswered: 0, connected_seconds: 0,
    quality_calls: 0, quality_ready: 0, quality_pending: 0, quality_confirmed: 0
  }
  const keys = Object.keys(result) as Array<keyof EnterpriseActivity>
  for (const employee of report.value?.employees ?? []) {
    for (const key of keys) result[key] += employee[key]
  }
  return result
})

const rateChange = computed(() => {
  const previous = report.value?.trend?.previous
  if (!previous?.calls || !totals.value.calls) return undefined
  return Math.round(1000 * (totals.value.answered / totals.value.calls - previous.answered / previous.calls)) / 10
})

const metrics = computed(() => [
  { label: '通话数', value: number.format(totals.value.calls), icon: Call24Regular },
  { label: '接通率', value: ratioLabel(totals.value.answered, totals.value.calls), icon: DataBarVertical24Regular },
  { label: '接通数', value: number.format(totals.value.answered), icon: CallCheckmark24Regular },
  { label: '任务完成率', value: ratioLabel(totals.value.tasks_dialed, totals.value.tasks), icon: TaskListSquareLtr24Regular }
])

function ratioLabel(part: number, total: number) {
  return total ? percent.format(part / total) : '—'
}

function answerRatio(row: EnterpriseEmployeeActivity) {
  return row.calls ? row.answered / row.calls : -1
}

function averageDuration(row: EnterpriseEmployeeActivity) {
  return row.answered ? row.connected_seconds / row.answered : -1
}

function averageLabel(row: EnterpriseEmployeeActivity) {
  return row.answered ? callDuration(Math.round(averageDuration(row))) : '—'
}

function callDuration(seconds: number) {
  const hours = Math.floor(seconds / 3600)
  const minutes = Math.floor((seconds % 3600) / 60)
  return `${hours ? hours + '小时' : ''}${minutes}分${seconds % 60}秒`
}

function roleLabel(row: EnterpriseEmployeeActivity) {
  const role = row.enterprise_role === 'admin' ? '企业管理员' : '企业员工'
  return row.disabled ? role + ' · 已停用' : role
}

function changePreset(days: number) {
  dates.value = recentDates(days)
}

function openDetails(row: EnterpriseEmployeeActivity) {
  selectedEmployee.value = row
  showDetails.value = true
}

function openCallRecords(row: EnterpriseEmployeeActivity) {
  callsEmployee.value = row
  showCallRecords.value = true
}

function departmentLabel(row: EnterpriseEmployeeActivity) {
  return departmentNames.value.get(row.department_id ?? '') ?? '未分配部门'
}

function changeDepartment(departmentID: string) {
  if (loadedFilter.value) void requestReport({ ...loadedFilter.value, department_id: departmentID || undefined })
}

async function load() {
  const [from, to] = dates.value ?? []
  if (!from || !to) return
  await requestReport({
    from, to, direction: direction.value, duration_gt_10: durationOverTenSeconds.value,
    department_id: loadedFilter.value?.department_id
  })
}

async function requestReport(filter: EnterpriseActivityFilter) {
  const request = ++revision
  loading.value = true
  error.value = ''
  showDetails.value = false
  showCallRecords.value = false
  try {
    const result = await enterpriseService.dashboard(filter)
    if (request === revision) {
      report.value = result
      loadedFilter.value = filter
    }
  } catch (cause) {
    if (request === revision) error.value = toAppError(cause).message
  } finally {
    if (request === revision) loading.value = false
  }
}

function csvCell(value: string | number) {
  const raw = String(value)
  const safe = typeof value === 'string' && /^[\s]*[=+@-]|^[\t\r\n]/.test(raw) ? "'" + raw : raw
  return '"' + safe.replaceAll('"', '""') + '"'
}

function exportReport() {
  if (!report.value || !loadedFilter.value) return
  const { from, to, direction } = loadedFilter.value
  const qualityMetrics = report.value.quality_enabled ? qualityColumns : []
  const csv = [
    ['开始日期', '结束日期', '通话方向', '员工', '部门', '角色', ...metricColumns.map(column => column.label),
      '接通率', '任务完成率', '通话时长（秒）', '平均通话时长（秒）', ...qualityMetrics.map(column => column.label)],
    ...report.value.employees.map(row => [
      from, to, directionOptions.find(option => option.value === direction)?.label ?? '',
      row.username, departmentLabel(row), roleLabel(row), ...metricColumns.map(column => row[column.key]),
      ratioLabel(row.answered, row.calls), ratioLabel(row.tasks_dialed, row.tasks), row.connected_seconds,
      row.answered ? Math.round(averageDuration(row)) : '', ...qualityMetrics.map(column => row[column.key])
    ])
  ].map(row => row.map(csvCell).join(',')).join('\r\n')
  downloadFile(new Blob(['\uFEFF', csv], { type: 'text/csv;charset=utf-8' }), `sky-card-员工统计-${from}-${to}.csv`)
}

function downloadFile(file: Blob, name: string) {
  const url = URL.createObjectURL(file)
  const link = document.createElement('a')
  link.href = url
  link.download = name
  link.click()
  setTimeout(() => URL.revokeObjectURL(url), 0)
}

function openDownloads() {
  downloadEmployees.value = []
  downloadError.value = ''
  downloadOpen.value = true
}

async function downloadCalls(kind: EnterpriseDownloadKind) {
  const filter = loadedFilter.value
  if (!filter || downloading.value) return
  downloading.value = kind
  downloadError.value = ''
  try {
    const file = await enterpriseService.download(kind, {
      ...filter, user_id: downloadEmployees.value.length ? [...downloadEmployees.value] : undefined
    })
    const suffix = kind === 'recordings' ? 'zip' : 'csv'
    const label = kind === 'recordings' ? '通话录音' : '通话记录'
    downloadFile(file, `sky-card-${label}-${filter.from}_${filter.to}.${suffix}`)
  } catch (cause) {
    downloadError.value = toAppError(cause).message
  } finally {
    downloading.value = undefined
  }
}

onMounted(load)
</script>

<template>
  <main class="app-page enterprise-dashboard">
    <header class="dashboard-header">
      <h1>企业总控台</h1>
      <div class="dashboard-actions">
        <RouterLink class="dashboard-action" to="/enterprises"><Document24Regular aria-hidden="true" />企业账单</RouterLink>
        <button class="dashboard-action" type="button" :disabled="!report?.employees.length" @click="exportReport">
          <ArrowDownload24Regular aria-hidden="true" />导出报表
        </button>
        <button class="dashboard-action" type="button" :disabled="!loadedFilter || loading" @click="openDownloads">
          <ArrowDownload24Regular aria-hidden="true" />通话下载
        </button>
      </div>
    </header>

    <section class="ui-card filters-panel" aria-label="统计筛选">
      <form class="filters" @submit.prevent="load">
        <el-select class="preset-filter" :model-value="preset" aria-label="日期快捷选择" @change="changePreset">
          <el-option label="自定义" :value="0" disabled />
          <el-option v-for="option in datePresets" :key="option.days" :label="option.label" :value="option.days" />
        </el-select>
        <el-date-picker v-model="dates" type="daterange" value-format="YYYY-MM-DD" :clearable="false"
          range-separator="至" start-placeholder="开始日期" end-placeholder="结束日期" aria-label="日期范围（北京时间）" />
        <el-select v-model="direction" class="direction-filter" :empty-values="[null, undefined]" aria-label="通话方向">
          <el-option v-for="option in directionOptions" :key="option.value" :label="option.label" :value="option.value" />
        </el-select>
        <el-switch v-model="durationOverTenSeconds" class="duration-filter" active-text="通话时长大于 10 秒"
          aria-label="仅统计通话时长大于 10 秒" />
        <el-button class="query-button" type="primary" native-type="submit" :loading="loading">查询</el-button>
        <span class="filter-timezone"><Clock24Regular aria-hidden="true" />北京时间</span>
      </form>
    </section>

    <el-alert v-if="error" :title="error" type="error" :closable="false" />
    <p v-if="loading" role="status" class="load-status">正在统计企业通话与任务…</p>
    <template v-if="report">
      <dl class="ui-card summary" aria-label="企业通话汇总">
        <div v-for="metric in metrics" :key="metric.label" class="summary-item">
          <span class="summary-icon"><component :is="metric.icon" aria-hidden="true" /></span>
          <div class="summary-data">
            <dt>{{ metric.label }}</dt>
            <dd>{{ metric.value }}</dd>
            <dd v-if="metric.label === '接通率' && rateChange !== undefined" class="comparison"
              title="与所选日期之前同样天数、相同通话方向的接通率比较">
              较上期 <strong>{{ points.format(rateChange) }}</strong> 个百分点
            </dd>
            <dd v-if="metric.label === '任务完成率' && totals.tasks" class="comparison">
              {{ number.format(totals.tasks_dialed) }} / {{ number.format(totals.tasks) }} 个任务已拨
            </dd>
          </div>
        </div>
      </dl>

      <EnterpriseCallTrend :days="report.trend?.daily" />

      <section class="ui-card employee-panel" aria-labelledby="enterprise-employees">
        <header class="panel-heading">
          <h2 id="enterprise-employees"><PeopleTeam24Regular aria-hidden="true" />员工统计</h2>
          <div class="employee-filters">
            <el-select class="department-filter" :model-value="loadedFilter?.department_id || ''"
              :empty-values="[null, undefined]" :disabled="loading" aria-label="按部门查询" filterable @change="changeDepartment">
              <el-option label="全部部门" value="" />
              <el-option v-for="department in departmentChoices" :key="department.id" :label="department.label" :value="department.id" />
              <el-option label="未分配部门" value="unassigned" />
            </el-select>
            <RouterLink v-if="report.quality_enabled" class="dashboard-action" to="/call-quality">查看通话质检</RouterLink>
          </div>
        </header>
        <dl class="employee-totals" aria-label="员工统计合计">
          <div><dt>通话数合计</dt><dd>{{ number.format(totals.calls) }}</dd></div>
          <div><dt>接通数合计</dt><dd>{{ number.format(totals.answered) }}</dd></div>
          <div><dt>总接通率</dt><dd>{{ ratioLabel(totals.answered, totals.calls) }}</dd></div>
          <div><dt>通话时长合计</dt><dd>{{ callDuration(totals.connected_seconds) }}</dd></div>
        </dl>
        <el-table v-loading="loading" :data="report.employees" row-key="user_id"
          :empty-text="loadedFilter?.department_id ? '该范围暂无员工' : '暂无企业成员'" aria-label="按员工统计">
          <el-table-column prop="username" label="员工" min-width="135" sortable>
            <template #default="{ row }">
              <button class="employee-link" type="button" :title="roleLabel(row)" @click="openDetails(row)">{{ row.username }}</button>
            </template>
          </el-table-column>
          <el-table-column v-if="departmentChoices.length" label="部门" min-width="125" show-overflow-tooltip>
            <template #default="{ row }">{{ departmentLabel(row) }}</template>
          </el-table-column>
          <el-table-column prop="calls" label="通话数" min-width="90" align="right" sortable>
            <template #default="{ row }">{{ number.format(row.calls) }}</template>
          </el-table-column>
          <el-table-column prop="answered" label="接通数" min-width="90" align="right" sortable>
            <template #default="{ row }">{{ number.format(row.answered) }}</template>
          </el-table-column>
          <el-table-column label="接通率" min-width="90" align="right" sortable
            :sort-method="(left: EnterpriseEmployeeActivity, right: EnterpriseEmployeeActivity) => answerRatio(left) - answerRatio(right)">
            <template #default="{ row }">{{ ratioLabel(row.answered, row.calls) }}</template>
          </el-table-column>
          <el-table-column label="平均通话时长" min-width="125" align="right" sortable
            :sort-method="(left: EnterpriseEmployeeActivity, right: EnterpriseEmployeeActivity) => averageDuration(left) - averageDuration(right)">
            <template #default="{ row }">{{ averageLabel(row) }}</template>
          </el-table-column>
          <el-table-column prop="connected_seconds" label="总通话时长" min-width="120" align="right" sortable>
            <template #default="{ row }">{{ callDuration(row.connected_seconds) }}</template>
          </el-table-column>
          <el-table-column label="操作" width="151" align="center" class-name="employee-action-cell">
            <template #default="{ row }">
              <div class="employee-actions">
                <button class="row-action" type="button" :aria-label="`查看 ${row.username} 的统计明细`" @click="openDetails(row)">详情</button>
                <button class="row-action" type="button" :aria-label="`查看 ${row.username} 的通话记录`" @click="openCallRecords(row)">通话记录</button>
              </div>
            </template>
          </el-table-column>
        </el-table>
        <p class="metric-note">任务按任务日期统计。通话按开始时间统计已结束的呼叫，接通时长从接通起累计。</p>
      </section>
    </template>

    <el-dialog v-model="downloadOpen" title="通话下载" width="min(480px, calc(100vw - 32px))"
      :show-close="!downloading" :close-on-click-modal="!downloading" :close-on-press-escape="!downloading">
      <div v-if="loadedFilter" class="download-options">
        <p class="metric-note">
          {{ loadedFilter.from }} 至 {{ loadedFilter.to }}（北京时间）
          · {{ directionOptions.find(option => option.value === loadedFilter?.direction)?.label }}
          · {{ loadedFilter.department_id ? departmentNames.get(loadedFilter.department_id) ?? '未分配部门' : '全部部门' }}
          <span v-if="loadedFilter.duration_gt_10"> · 通话时长大于 10 秒</span>
        </p>
        <el-form-item label="员工">
          <el-select v-model="downloadEmployees" multiple filterable clearable collapse-tags collapse-tags-tooltip
            placeholder="全部员工" :disabled="!!downloading">
            <el-option v-for="employee in report?.employees ?? []" :key="employee.user_id"
              :label="employee.username" :value="employee.user_id" />
          </el-select>
        </el-form-item>
        <el-alert v-if="downloadError" :title="downloadError" type="error" :closable="false" />
        <p v-if="downloading" class="metric-note" role="status">正在生成并下载文件…</p>
      </div>
      <template #footer>
        <el-button :loading="downloading === 'call-records'" :disabled="downloading === 'recordings'"
          @click="downloadCalls('call-records')">导出通话记录 CSV</el-button>
        <el-button type="primary" :loading="downloading === 'recordings'" :disabled="downloading === 'call-records'"
          @click="downloadCalls('recordings')">下载录音 ZIP</el-button>
      </template>
    </el-dialog>

    <el-drawer v-model="showDetails" title="员工明细" size="min(420px, 100vw)" @closed="selectedEmployee = undefined">
      <template v-if="selectedEmployee">
        <div class="employee-detail">
          <h2>{{ selectedEmployee.username }}</h2>
          <p>{{ roleLabel(selectedEmployee) }}</p>
          <p v-if="departmentChoices.length">{{ departmentLabel(selectedEmployee) }}</p>
          <p v-if="loadedFilter">{{ loadedFilter.from }} 至 {{ loadedFilter.to }}</p>
          <dl>
            <div v-for="column in metricColumns" :key="column.key">
              <dt>{{ column.label }}</dt><dd>{{ number.format(selectedEmployee[column.key]) }}</dd>
            </div>
            <div><dt>接通率</dt><dd>{{ ratioLabel(selectedEmployee.answered, selectedEmployee.calls) }}</dd></div>
            <div><dt>任务完成率</dt><dd>{{ ratioLabel(selectedEmployee.tasks_dialed, selectedEmployee.tasks) }}</dd></div>
            <div><dt>通话时长</dt><dd>{{ callDuration(selectedEmployee.connected_seconds) }}</dd></div>
            <div><dt>平均通话时长</dt><dd>{{ averageLabel(selectedEmployee) }}</dd></div>
          </dl>
          <template v-if="report?.quality_enabled">
            <h3>通话质检</h3>
            <dl>
              <div v-for="column in qualityColumns" :key="column.key">
                <dt>{{ column.label }}</dt><dd>{{ number.format(selectedEmployee[column.key]) }}</dd>
              </div>
            </dl>
            <p>待复核和确认违规根据每通电话最新的有效复核结果计算。</p>
          </template>
        </div>
      </template>
    </el-drawer>
    <el-drawer
      v-if="callsEmployee && loadedFilter"
      v-model="showCallRecords"
      :title="`${callsEmployee.username} 的通话记录`"
      size="min(820px, 100vw)"
      @closed="callsEmployee = undefined"
    >
      <EnterpriseEmployeeCalls :key="callsEmployee.user_id" :user-id="callsEmployee.user_id" :filter="loadedFilter" />
    </el-drawer>
  </main>
</template>

<style scoped>
.enterprise-dashboard {
  --dashboard-ink: var(--ui-text);
  --dashboard-muted: var(--ui-text-muted);
  --dashboard-blue: var(--ui-primary);
  --dashboard-bars: #9fc5ff;
  --dashboard-tint: var(--ui-surface-muted);
  --dashboard-border: var(--ui-border);
  display: grid;
  gap: 14px;
  color: var(--dashboard-ink);
}
:global(html:not(.dark):not(.classic) .app-main:has(.enterprise-dashboard)) { background: #f3f7fd; }
:global(html:not(.dark):not(.classic) .enterprise-dashboard) {
  --dashboard-ink: #102345;
  --dashboard-muted: #465c7b;
  --dashboard-blue: #005bef;
  --dashboard-tint: #edf4ff;
  --dashboard-border: #dfe8f5;
}
.dashboard-header { display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 10px 18px; }
.dashboard-header h1 { margin: 0; font-size: clamp(24px, 2.1vw, 30px); font-weight: 750; line-height: 1.35; }
.dashboard-actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.dashboard-actions > * + * { border-left: 1px solid var(--dashboard-border); padding-left: 14px; }
.dashboard-action { display: inline-flex; align-items: center; gap: 5px; color: var(--dashboard-blue); padding-block: 5px; font-weight: 650; }
.dashboard-action svg { width: 19px; height: 19px; }
.dashboard-action:hover:not(:disabled), .employee-link:hover { text-decoration: underline; }
.dashboard-action:disabled { color: var(--dashboard-muted); opacity: .65; cursor: not-allowed; }
.filters-panel { padding: 9px 12px; border-color: var(--dashboard-border); }
.filters { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.preset-filter { width: 114px; }
.direction-filter { width: 151px; }
.duration-filter { white-space: nowrap; }
.filters :deep(.el-date-editor) { flex: 0 1 290px; width: min(290px, 100%); min-width: 0; }
.filters :deep(.el-range-input) { font-variant-numeric: tabular-nums; }
.query-button { min-width: 74px; --ui-primary-solid: #005bef; --el-button-border-color: #005bef; }
.query-button:hover:not(:disabled) { --ui-primary-solid: #004bcc; --el-button-hover-border-color: #004bcc; }
.filter-timezone { display: inline-flex; align-items: center; gap: 5px; margin-left: auto; padding-right: 4px; font-size: 13px; color: var(--dashboard-muted); }
.filter-timezone svg { width: 16px; height: 16px; }
.load-status { margin: 5px 0; color: var(--dashboard-muted); }
.download-options { display: grid; gap: 10px; }
.download-options .el-form-item { margin: 0; }
.summary { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); padding: 16px 0; margin: 0; border-color: var(--dashboard-border); }
.summary-item { display: flex; align-items: flex-start; gap: 13px; min-width: 0; padding-inline: clamp(13px, 1.8vw, 28px); border-inline-end: 1px solid var(--dashboard-border); }
.summary-item:last-child { border: 0; }
.summary-icon { flex: 0 0 46px; height: 46px; display: grid; place-items: center; color: var(--dashboard-blue); background: var(--dashboard-tint); border-radius: 11px; }
.summary-icon svg { width: 26px; height: 26px; }
.summary-data { min-width: 0; }
.summary-data dt { font-size: 14px; font-weight: 650; }
.summary-data dd { margin: 2px 0 0; font-size: clamp(25px, 2.65vw, 43px); font-weight: 750; line-height: 1.13; font-variant-numeric: tabular-nums; }
.summary-data .comparison { margin-top: 5px; color: var(--dashboard-muted); font-size: 13px; font-weight: 450; line-height: 1.4; }
.comparison strong { color: var(--dashboard-blue); }
.employee-panel { min-width: 0; padding: 13px 17px 4px; border-color: var(--dashboard-border); }
.panel-heading { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: center; gap: 10px; margin: 0 3px 10px; }
.panel-heading h2 { display: inline-flex; align-items: center; gap: 9px; margin: 0; font-size: 20px; font-weight: 720; }
.panel-heading h2 svg { width: 23px; height: 23px; color: var(--dashboard-blue); }
.employee-filters { display: flex; flex: 0 1 auto; max-width: 100%; min-width: 0; align-items: center; gap: 10px; }
.department-filter { flex: 0 1 220px; width: 220px; min-width: 0; }
.employee-filters .dashboard-action { flex: none; white-space: nowrap; }
.employee-totals {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 10px 16px;
  margin: 0 0 10px;
  padding: 10px 12px;
  border: 1px solid var(--dashboard-border);
  border-radius: 7px;
  background: var(--dashboard-tint);
}
.employee-totals dt { color: var(--dashboard-muted); font-size: 12px; }
.employee-totals dd { margin: 2px 0 0; font-weight: 700; font-variant-numeric: tabular-nums; overflow-wrap: anywhere; }
.employee-panel :deep(.el-table) {
  --el-table-border-color: var(--dashboard-border);
  --el-table-header-bg-color: var(--dashboard-tint);
  --el-table-header-text-color: var(--dashboard-muted);
  --el-table-text-color: var(--dashboard-ink);
  --el-table-row-hover-bg-color: var(--dashboard-tint);
  border-radius: 7px;
  font-variant-numeric: tabular-nums;
}
.employee-panel :deep(.el-table__cell) { padding-block: 4px; }
.employee-panel :deep(th.el-table__cell) { background: var(--dashboard-tint); }
.employee-panel :deep(.employee-action-cell .cell) { padding-inline: 4px; }
.employee-link { text-align: left; color: inherit; font-weight: 650; overflow-wrap: anywhere; }
.employee-actions { display: flex; justify-content: center; align-items: center; gap: 8px; }
.row-action { min-height: 29px; padding: 0 5px; border-radius: 6px; color: var(--dashboard-blue); white-space: nowrap; }
.row-action:hover { background: var(--dashboard-tint); }
.dashboard-action:focus-visible, .employee-link:focus-visible, .row-action:focus-visible { outline: 2px solid var(--dashboard-blue); outline-offset: 2px; }
.metric-note { margin: 10px 3px 5px; color: var(--dashboard-muted); font-size: 12px; }
.employee-detail h2 { margin: 0 0 4px; font-size: 22px; font-weight: 700; overflow-wrap: anywhere; }
.employee-detail h3 { margin: 20px 0 5px; font-weight: 700; }
.employee-detail p { margin: 3px 0; color: var(--ui-text-muted); font-size: 13px; }
.employee-detail dl { margin: 12px 0; }
.employee-detail dl div { display: flex; justify-content: space-between; gap: 10px; padding: 9px 0; border-bottom: 1px solid var(--ui-border); }
.employee-detail dd { margin: 0; font-weight: 650; font-variant-numeric: tabular-nums; }
@media (max-width: 1060px) {
  .summary-item { gap: 9px; }
  .summary-icon { flex-basis: 36px; height: 36px; }
  .summary-icon svg { width: 21px; height: 21px; }
}
@media (max-width: 850px) {
  .summary { grid-template-columns: repeat(2, minmax(0, 1fr)); padding: 0; }
  .summary-item { padding-block: 13px; }
  .summary-item:nth-child(2n) { border-inline-end: 0; }
  .summary-item:nth-child(-n+2) { border-bottom: 1px solid var(--dashboard-border); }
}
@media (max-width: 520px) {
  .employee-totals { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .filters :deep(.el-date-editor) { order: -1; flex-basis: 100%; max-width: 100%; }
  .preset-filter { width: 105px; }
  .direction-filter { width: 125px; }
  .query-button { min-width: 54px; }
  .filter-timezone { margin-left: 0; }
  .summary-item { padding-inline: 10px; }
  .summary-icon { flex-basis: 30px; height: 30px; }
  .summary-icon svg { width: 18px; height: 18px; }
}
</style>
