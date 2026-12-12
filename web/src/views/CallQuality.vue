<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { ArrowClockwise24Regular, ChevronRight24Regular, Search24Regular } from '@vicons/fluent'
import PageHeader from '../components/PageHeader.vue'
import { billingDateTime } from '../services/billing'
import { callQuality, type QualityCall, type QualityEnterprise, type QualitySchedule, type QualityUser, type Rule } from '../services/call-quality'
import { toAppError } from '../services/http'
import { useAuthStore } from '../stores/auth'
import { emptyQualityFilters, useCallQualityList } from '../stores/callQualityList'
import { canAccess } from '../utils/accessControl'
import { qualityDirection, qualityQueueStatus, qualityStatus } from '../utils/callQuality'
import { formatDuration } from '../utils/phone'

const auth = useAuthStore()
const canReview = computed(() => canAccess(auth.user, { permissions: ['call-quality:review'] }))
const navigation = useCallQualityList()
navigation.openFor(auth.user?.id || '')

const tab = ref('calls')
const workspace = ref<HTMLElement>()
const rows = ref<QualityCall[]>([])
const rules = ref<Rule[]>([])
const qualityUsers = ref<QualityUser[]>([])
const enterprises = ref<QualityEnterprise[]>([])
const modeEnabled = ref(true)
const semanticAvailable = ref(false)
const listError = ref('')
const busy = ref(false)
const writing = ref(false)
const total = ref(0)
const schedule = ref<QualitySchedule>()
const hasPendingWork = computed(() => rows.value.some(row => row.status === 'queued' || row.status === 'processing'))
const scheduleNotice = computed(() => {
  const status = schedule.value
  if (!status || !hasPendingWork.value || status.state === 'running' || status.state === 'idle') return ''
  const next = status.next_check.startsWith('0001-') ? '' : ` · 下次检查 ${billingDateTime(status.next_check)}`
  if (status.state === 'busy') return `通话占用 ${status.occupied}/${status.usable}，已暂停质检${next}`
  if (status.state === 'unavailable') return `暂未取得可通话卡状态，等待检查${next}`
  return `等待下一次质检调度${next}`
})
const draft = ref({ ...navigation.filters })
const ruleDialog = ref(false)
const ruleForm = ref<Rule>(newRule())
const phraseText = ref('')
const exclusionText = ref('')
let listRequest = 0
let refresh: ReturnType<typeof setInterval> | undefined

const queues = [
  { value: 'all', label: '全部录音' },
  { value: 'pending', label: '待复核' },
  { value: 'unprocessed', label: '待转写' }
]
const selectedQueue = computed(() => {
  if (navigation.filters.review === 'pending') return 'pending'
  if (navigation.filters.status === 'unprocessed') return 'unprocessed'
  return 'all'
})
const userNames = computed(() => new Map(qualityUsers.value.map(user => [user.id, user.username])))

function newRule(): Rule {
  return { name: '', kind: 'required', direction: 'all', window_seconds: 30, phrases: [], exclusions: [], user_ids: [], enabled: true }
}
function assignedUsers(rule: Rule) {
  return (rule.user_ids || []).map(id => userNames.value.get(id) || '已停用或移出的用户').join('、')
}
function searchBoundary(date: string, nextDay = false) {
  const start = new Date(date + 'T00:00:00+08:00').getTime()
  return new Date(start + (nextDay ? 86400000 : 0)).toISOString()
}

async function load(quiet = false) {
  if (!canReview.value) return
  const request = ++listRequest
  if (!quiet) {
    busy.value = true
    listError.value = ''
  }
  try {
    if (tab.value === 'rules') {
      const result = await callQuality.rules()
      if (request === listRequest) {
        rules.value = result.rules
        qualityUsers.value = result.users
        semanticAvailable.value = result.semantic_available
      }
    } else if (tab.value === 'enterprises') {
      const result = await callQuality.enterprises()
      if (request === listRequest) enterprises.value = result
    } else {
      const { dates, employee, number, status, review } = navigation.filters
      const [start, end] = dates || []
      const result = await callQuality.list({
        page: navigation.page, employee, number, status, review,
        from: start ? searchBoundary(start) : undefined, until: end ? searchBoundary(end, true) : undefined
      })
      if (request === listRequest) {
        const lastPage = Math.max(1, Math.ceil(result.total / 30))
        if (navigation.page > lastPage) {
          navigation.page = lastPage
          await load(quiet)
          return
        }
        rows.value = result.calls
        total.value = result.total
        modeEnabled.value = result.transcriber_available
        schedule.value = result.schedule
        navigation.ids = result.calls.map(row => row.id)
      }
    }
  } catch (error) {
    if (request === listRequest && !quiet) listError.value = toAppError(error).message
  } finally {
    if (request === listRequest) busy.value = false
  }
}
function search() {
  navigation.filters = { ...draft.value, employee: draft.value.employee.trim(), number: draft.value.number.trim() }
  goToPage(1)
}
function chooseQueue(value: string) {
  draft.value.status = value === 'unprocessed' ? value : ''
  draft.value.review = value === 'pending' ? value : ''
  search()
}
function resetFilters() {
  draft.value = emptyQualityFilters()
  search()
}
function goToPage(page: number) {
  navigation.page = page
  navigation.scrollTop = 0
  workspace.value?.closest('.app-main')?.scrollTo(0, 0)
  void load()
}
function rememberScroll() {
  navigation.scrollTop = workspace.value?.closest('.app-main')?.scrollTop || 0
}
function editRule(rule?: Rule) {
  ruleForm.value = rule ? { ...rule, user_ids: [...(rule.user_ids || [])] } : newRule()
  phraseText.value = ruleForm.value.phrases.join('\n')
  exclusionText.value = ruleForm.value.exclusions.join('\n')
  ruleDialog.value = true
}
async function saveRule() {
  if (!ruleForm.value.user_ids.length) {
    ElMessage.warning('请至少选择一个适用用户')
    return
  }
  writing.value = true
  try {
    await callQuality.save({ ...ruleForm.value, phrases: phraseText.value.split('\n'), exclusions: exclusionText.value.split('\n') })
    ruleDialog.value = false
    await load()
  } catch (error) { ElMessage.error(toAppError(error).message) }
  finally { writing.value = false }
}
async function grant(row: QualityEnterprise, enabled: boolean) {
  try {
    await ElMessageBox.confirm(enabled ? '授权后，该企业的管理员可查看并复核授权期间新产生的企业录音。' : '撤销后，该企业的管理员将失去质检访问权限。', row.name)
  } catch { return }
  writing.value = true
  try { await callQuality.grant(row.id, enabled); await load() }
  catch (error) { ElMessage.error(toAppError(error).message) }
  finally { writing.value = false }
}
watch(tab, () => { void load() })
onMounted(() => {
  void load().then(async () => {
    await nextTick()
    workspace.value?.closest('.app-main')?.scrollTo(0, navigation.scrollTop)
  })
  refresh = setInterval(() => {
    if (tab.value === 'calls' && !busy.value && hasPendingWork.value) void load(true)
  }, 5000)
})
onUnmounted(() => {
  if (refresh) clearInterval(refresh)
  ++listRequest
})
</script>

<template>
  <main ref="workspace" class="app-page">
    <PageHeader title="通话质检">
      <template v-if="canReview" #actions>
        <el-button v-if="tab === 'rules'" type="primary" @click="editRule()">新增规则</el-button>
        <el-button :loading="busy" @click="load()">
          <el-icon v-if="!busy"><ArrowClockwise24Regular /></el-icon>刷新
        </el-button>
      </template>
    </PageHeader>
    <el-alert v-if="!canReview" title="本企业的通话质检尚未开通" description="平台管理员开通质检后，可在这里查看和复核企业录音。" type="info" :closable="false" />
    <el-alert v-else-if="listError" :title="listError" type="error" :closable="false" />
    <el-tabs v-if="canReview" v-model="tab" class="workspace-tabs">
      <el-tab-pane label="质检记录" name="calls">
        <section class="ui-card review-list" aria-label="质检记录">
          <div class="list-header">
            <div class="queue-switch" role="group" aria-label="质检队列">
              <button v-for="item in queues" :key="item.value" type="button" :aria-pressed="selectedQueue === item.value"
                @click="chooseQueue(item.value)">{{ item.label }}</button>
            </div>
            <span class="result-count" aria-live="polite">共 {{ total }} 通</span>
          </div>
          <form class="quality-filters" @submit.prevent="search">
            <el-input v-model="draft.number" aria-label="通话号码" placeholder="搜索主叫或客户号码" clearable>
              <template #prefix><el-icon><Search24Regular /></el-icon></template>
            </el-input>
            <el-input v-model="draft.employee" aria-label="员工账号" placeholder="员工账号" clearable />
            <el-date-picker v-model="draft.dates" type="daterange" value-format="YYYY-MM-DD"
              start-placeholder="开始日期" end-placeholder="结束日期" aria-label="通话日期" />
            <el-select v-model="draft.status" aria-label="转写状态" placeholder="转写状态" clearable @change="draft.review = ''">
              <el-option v-for="status in ['unprocessed', 'queued', 'processing', 'ready', 'failed']" :key="status" :value="status" :label="qualityStatus(status)" />
            </el-select>
            <div class="filter-actions">
              <el-button type="primary" native-type="submit">查询</el-button>
              <el-button text @click="resetFilters">重置</el-button>
            </div>
          </form>
          <el-alert v-if="!busy && !modeEnabled && !listError" title="本机转写服务不可用" type="warning" :closable="false" />
          <el-alert v-else-if="scheduleNotice" :title="scheduleNotice" type="info" :closable="false" />
          <div v-loading="busy" class="record-body">
            <template v-if="rows.length">
              <div class="record-grid column-heading" aria-hidden="true">
                <span>客户与线路</span><span>通话时间</span><span>质检进度</span><span />
              </div>
              <ul class="records">
                <li v-for="row in rows" :key="row.id">
                  <router-link class="record-grid record-row" :class="{ 'needs-review': row.needs_review > 0 }"
                    :to="{ name: 'CallQualityDetail', params: { callId: row.id }, state: { fromQualityList: true } }" @click="rememberScroll">
                    <div class="contact-cell">
                      <div class="record-peer">{{ row.peer || '未知号码' }}</div>
                      <div class="record-meta">
                        <span v-if="qualityDirection(row.direction)" class="direction">{{ qualityDirection(row.direction) }}</span>
                        <span v-if="row.username">{{ row.username }}</span>
                        <span v-if="row.source_number">{{ row.source_number }}</span>
                      </div>
                    </div>
                    <div class="date-cell">
                      <span>{{ billingDateTime(row.started_at) }}</span>
                      <small>{{ formatDuration(row.duration_seconds) }}</small>
                    </div>
                    <div class="review-cell">
                      <span v-if="!row.queue && row.needs_review" class="review-chip pending">{{ row.needs_review }} 项待复核</span>
                      <span v-else-if="!row.queue && row.suspected" class="review-chip neutral">已复核</span>
                      <span v-else class="review-chip" :class="row.queue?.state || row.status">{{ qualityQueueStatus(row) }}</span>
                      <small v-if="row.needs_review && row.suspected">{{ row.suspected }} 项疑似违规</small>
                      <small v-if="row.queue?.reason">{{ row.queue.reason }}</small>
                      <small v-if="row.queue?.next_at">{{ row.queue.state === 'retry' ? '最早重试' : '下次检查' }} {{ billingDateTime(row.queue.next_at) }}</small>
                    </div>
                    <span class="record-action">查看质检<el-icon><ChevronRight24Regular /></el-icon></span>
                  </router-link>
                </li>
              </ul>
            </template>
            <p v-else-if="!busy && !listError" class="empty-records">{{ selectedQueue === 'pending' ? '没有符合条件的待复核通话' : '没有符合条件的录音' }}</p>
          </div>
          <div v-if="total > 30" class="list-footer">
            <el-pagination :current-page="navigation.page" :page-size="30" :total="total" layout="prev, pager, next"
              :pager-count="5" @current-change="goToPage" />
          </div>
        </section>
      </el-tab-pane>
      <el-tab-pane label="话术规则" name="rules">
        <section class="ui-card quality-panel">
          <el-table v-loading="busy" :data="rules" empty-text="暂无话术规则">
            <el-table-column prop="name" label="规则" min-width="150" />
            <el-table-column label="类型" width="105"><template #default="{ row }">{{ row.kind === 'required' ? '必须说' : '不能说' }}</template></el-table-column>
            <el-table-column label="适用用户" min-width="165" show-overflow-tooltip>
              <template #default="{ row }">{{ assignedUsers(row) || '待绑定' }}</template>
            </el-table-column>
            <el-table-column label="适用场景" width="115"><template #default="{ row }">{{ row.direction === 'outbound' ? '外呼' : row.direction === 'inbound' ? '来电' : '全部通话' }}</template></el-table-column>
            <el-table-column label="检查时段" width="120"><template #default="{ row }">{{ row.window_seconds ? `前 ${row.window_seconds} 秒` : '整通' }}</template></el-table-column>
            <el-table-column label="状态" width="100"><template #default="{ row }">{{ !row.user_ids?.length || !row.enabled ? '停用' : '启用' }} · v{{ row.version }}</template></el-table-column>
            <el-table-column width="90" label="操作"><template #default="{ row }"><el-button link type="primary" @click="editRule(row)">编辑</el-button></template></el-table-column>
          </el-table>
        </section>
      </el-tab-pane>
      <el-tab-pane v-if="auth.isAdmin" label="企业授权" name="enterprises">
        <section class="ui-card quality-panel">
          <el-table v-loading="busy" :data="enterprises" empty-text="暂无企业">
            <el-table-column prop="name" label="企业" />
            <el-table-column label="质检授权" width="130"><template #default="{ row }">{{ row.enabled ? '已授权' : '未授权' }}</template></el-table-column>
            <el-table-column label="操作" width="100"><template #default="{ row }"><el-button link type="primary" :disabled="writing" @click="grant(row, !row.enabled)">{{ row.enabled ? '撤销' : '授权' }}</el-button></template></el-table-column>
          </el-table>
        </section>
      </el-tab-pane>
    </el-tabs>

    <el-dialog v-model="ruleDialog" :title="ruleForm.id ? '编辑话术规则' : '新增话术规则'" width="min(540px, 94vw)">
      <el-form label-position="top">
        <el-form-item label="规则名称"><el-input v-model="ruleForm.name" maxlength="120" /></el-form-item>
        <div class="rule-fields">
          <el-form-item label="规则类型"><el-select v-model="ruleForm.kind"><el-option label="必须说" value="required" /><el-option label="不能说" value="forbidden" /></el-select></el-form-item>
          <el-form-item label="通话场景"><el-select v-model="ruleForm.direction"><el-option label="全部" value="all" /><el-option label="外呼" value="outbound" /><el-option label="来电" value="inbound" /></el-select></el-form-item>
          <el-form-item label="检查前多少秒（0 为整通）"><el-input-number v-model="ruleForm.window_seconds" :min="0" :max="1800" :step="1" step-strictly /></el-form-item>
        </div>
        <el-form-item label="适用用户" required>
          <el-select v-model="ruleForm.user_ids" multiple filterable collapse-tags collapse-tags-tooltip
            placeholder="选择账号，可多选" aria-label="适用用户">
            <el-option v-for="user in qualityUsers" :key="user.id" :label="user.username" :value="user.id" />
            <el-option v-for="id in ruleForm.user_ids.filter(id => !userNames.has(id))" :key="id" :value="id" label="已停用或移出的用户" />
          </el-select>
        </el-form-item>
        <el-form-item label="匹配表达（同义表达一行一条）"><el-input v-model="phraseText" type="textarea" :rows="3" /></el-form-item>
        <el-form-item label="例外表达（包含匹配内容的否定句等，一行一条）"><el-input v-model="exclusionText" type="textarea" :rows="3" /></el-form-item>
        <el-form-item label="判定方式"><span>DeepSeek 语义质检{{ semanticAvailable ? '' : ' · 尚未配置' }}</span></el-form-item>
        <el-form-item label="启用"><el-switch v-model="ruleForm.enabled" /></el-form-item>
      </el-form>
      <template #footer><el-button @click="ruleDialog = false">取消</el-button><el-button type="primary" :loading="writing" @click="saveRule">保存规则</el-button></template>
    </el-dialog>

  </main>
</template>

<style scoped>
.workspace-tabs { margin-top: -8px; }
.quality-panel { padding: 16px; width: 100%; }
.review-list { overflow: hidden; }
.list-header, .quality-filters, .list-footer { padding: 14px 18px; }
.list-header { display: flex; align-items: center; justify-content: space-between; gap: 12px; border-bottom: 1px solid var(--ui-border); }
.queue-switch { display: inline-flex; flex-wrap: wrap; gap: 3px; padding: 3px; background: var(--ui-surface-muted); border-radius: 9px; }
.queue-switch button { padding: 6px 12px; border: 1px solid transparent; border-radius: 7px; color: var(--ui-text-muted); font: inherit; font-size: 13px; cursor: pointer; background: transparent; }
.queue-switch button[aria-pressed="true"] { color: var(--ui-text); background: var(--ui-surface); border-color: var(--ui-border); font-weight: 600; box-shadow: var(--ui-shadow-sm); }
.queue-switch button:focus-visible, .record-row:focus-visible { outline: 2px solid var(--ui-accent); outline-offset: -2px; }
.result-count { color: var(--ui-text-muted); font-size: 13px; flex-shrink: 0; }
.quality-filters { display: flex; align-items: center; flex-wrap: wrap; gap: 9px; }
.quality-filters > .el-input:first-child { width: 215px; }
.quality-filters > .el-input, .quality-filters > .el-select { width: 132px; }
.quality-filters :deep(.el-date-editor) { width: 246px; flex: 0 0 auto; max-width: 100%; }
.filter-actions { display: flex; align-items: center; }
.filter-actions :deep(.el-button + .el-button) { margin-left: 4px; }
.records { list-style: none; padding: 0; margin: 0; }
.record-body { min-height: 100px; }
.record-grid { display: grid; grid-template-columns: minmax(170px, 1.6fr) minmax(140px, 1fr) minmax(110px, .8fr) auto; align-items: center; gap: 16px; padding: 11px 18px; }
.column-heading { background: var(--ui-surface-muted); font-size: 12px; font-weight: 600; color: var(--ui-text-muted); }
.column-heading > :last-child { width: 66px; }
.record-row { min-height: 65px; border-bottom: 1px solid var(--ui-border-muted); text-decoration: none; color: var(--ui-text); box-shadow: inset 3px 0 transparent; }
.records li:last-child .record-row { border-bottom: 0; }
.record-row:hover { background: var(--ui-surface-muted); }
.record-row.needs-review { box-shadow: inset 3px 0 color-mix(in srgb, var(--ui-warning) 60%, transparent); }
.record-peer { font-family: var(--ui-font-mono); font-size: 15px; font-weight: 650; overflow-wrap: anywhere; }
.record-meta { display: flex; flex-wrap: wrap; align-items: center; column-gap: 8px; row-gap: 3px; margin-top: 4px; }
.record-meta, .record-row small { color: var(--ui-text-muted); font-size: 12px; }
.record-meta .direction { padding: 0 5px; border-radius: 4px; background: var(--ui-surface-muted); }
.date-cell, .review-cell { display: grid; justify-items: start; gap: 4px; font-size: 13px; }
.date-cell { font-variant-numeric: tabular-nums; }
.review-chip { white-space: nowrap; border-radius: 5px; padding: 3px 7px; background: var(--ui-surface-muted); color: var(--ui-text-muted); font-size: 12px; font-weight: 550; }
.review-chip.pending, .review-chip.paused, .review-chip.retry { background: var(--ui-warning-surface); color: var(--ui-warning); }
.review-chip.ready { background: var(--ui-success-surface); color: var(--ui-success); }
.review-chip.failed { background: var(--ui-danger-surface); color: var(--ui-danger); }
.record-action { display: flex; align-items: center; gap: 4px; color: var(--ui-primary); font-size: 12px; white-space: nowrap; }
.empty-records { margin: 0; padding: 42px 16px; text-align: center; color: var(--ui-text-muted); }
.list-footer { display: flex; justify-content: flex-end; border-top: 1px solid var(--ui-border); }
.rule-fields { display: flex; flex-wrap: wrap; gap: 12px; }
.rule-fields .el-select { width: 105px; }
@media (max-width: 1050px) {
  .record-grid { grid-template-columns: minmax(140px, 1.3fr) minmax(130px, 1fr) minmax(95px, .7fr) auto; gap: 10px; }
}
@media (max-width: 670px) {
  .list-header, .quality-filters, .list-footer, .record-grid { padding-inline: 12px; }
  .column-heading { display: none; }
  .records { border-top: 1px solid var(--ui-border); }
  .record-grid { grid-template-columns: minmax(0, 1fr) auto; column-gap: 12px; row-gap: 7px; }
  .contact-cell { grid-area: 1 / 1; }
  .review-cell { grid-area: 1 / 2; justify-items: end; }
  .date-cell { grid-area: 2 / 1; display: flex; flex-wrap: wrap; gap: 4px 8px; color: var(--ui-text-muted); font-size: 12px; }
  .record-action { grid-area: 2 / 2; justify-self: end; }
  .quality-filters > .el-input:first-child { width: 100%; }
  .queue-switch button { padding-inline: 8px; }
}
</style>
