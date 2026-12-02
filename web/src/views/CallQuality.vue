<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import PageHeader from '../components/PageHeader.vue'
import { billingDateTime } from '../services/billing'
import { callQuality, type Finding, type QualityCall, type QualityDetail, type QualityEnterprise, type Rule } from '../services/call-quality'
import { toAppError } from '../services/http'
import { useAuthStore } from '../stores/auth'
import { formatDuration } from '../utils/phone'

const auth = useAuthStore()
const tab = ref('calls')
const rows = ref<QualityCall[]>([])
const rules = ref<Rule[]>([])
const enterprises = ref<QualityEnterprise[]>([])
const modeEnabled = ref(false)
const semanticAvailable = ref(false)
const listError = ref('')
const audioError = ref('')
const busy = ref(false)
const total = ref(0)
const page = ref(1)
const filter = ref({ dates: [] as string[], employee: '', number: '', status: '', review: '' })
const drawer = ref(false)
const current = ref('')
const detail = ref<QualityDetail>()
const detailBusy = ref(false)
const writing = ref(false)
const audioURL = ref('')
const player = ref<HTMLAudioElement>()
const transcript = ref<HTMLElement>()
const time = ref(0)
const focusSegment = ref<number>()
const ruleDialog = ref(false)
const ruleForm = ref<Rule>(newRule())
const phraseText = ref('')
const exclusionText = ref('')
const reviewDialog = ref(false)
const reviewFinding = ref<Finding>()
const reviewDecision = ref('confirmed')
const reviewNote = ref('')
const semanticDialog = ref(false)
const semanticConfirmed = ref(false)
const semanticRows = ref<Array<{ id: number; start_ms: number; text: string }>>([])
let listRequest = 0
let detailRequest = 0
let audioRequest: AbortController | undefined
let refresh: ReturnType<typeof setInterval> | undefined
let lastScroll = 0

const statusNames: Record<string, string> = {
  unprocessed: '待转写', queued: '排队中', processing: '转写中', ready: '已完成', failed: '转写失败',
  suspected: '疑似违规', pass: '通过', not_applicable: '不适用', needs_review: '待复核',
  confirmed: '确认违规', dismissed: '驳回判定'
}
const roleNames: Record<string, string> = { agent: '坐席', remote: '对方声道', unknown: '角色待确认' }
const activeIDs = computed(() => new Set(
  (detail.value?.job.segments || []).filter(row => row.start_ms <= time.value && row.end_ms > time.value).map(row => row.id)
))
const latestReviews = computed(() => {
  const result = new Map<string, QualityDetail['reviews'][number]>()
  for (const review of detail.value?.reviews || []) if (!result.has(review.rule_id)) result.set(review.rule_id, review)
  return result
})

function newRule(): Rule {
  return { name: '', kind: 'required', direction: 'all', window_seconds: 30, phrases: [], exclusions: [], enabled: true }
}
function seconds(ms: number) { return formatDuration(Math.floor(ms / 1000)) }
function cleanupAudio() {
  audioRequest?.abort()
  if (audioURL.value) URL.revokeObjectURL(audioURL.value)
  audioURL.value = ''
  audioError.value = ''
  time.value = 0
  lastScroll = 0
  focusSegment.value = undefined
}
async function load(quiet = false) {
  const request = ++listRequest
  if (!quiet) { busy.value = true; listError.value = '' }
  try {
    if (tab.value === 'rules') {
      const result = await callQuality.rules()
      if (request === listRequest) { rules.value = result.rules; semanticAvailable.value = result.semantic_available }
    } else if (tab.value === 'enterprises') {
      const result = await callQuality.enterprises()
      if (request === listRequest) enterprises.value = result
    } else {
      const [start, end] = filter.value.dates || []
      const date = (date: string, nextDay = false) => {
        const value = new Date(`${date}T00:00:00+08:00`).getTime()
        return new Date(value + (nextDay ? 86400000 : 0)).toISOString()
      }
      const result = await callQuality.list({
        page: page.value, employee: filter.value.employee, number: filter.value.number, status: filter.value.status,
        review: filter.value.review, from: start ? date(start) : undefined, until: end ? date(end, true) : undefined
      })
      if (request === listRequest) { rows.value = result.calls; total.value = result.total; modeEnabled.value = result.transcriber_available }
    }
  } catch (error) {
    if (request === listRequest && !quiet) listError.value = toAppError(error).message
  } finally {
    if (request === listRequest) busy.value = false
  }
}
function search() {
  if (page.value !== 1) page.value = 1
  else void load()
}
async function loadDetail(id: string, quiet = false) {
  const request = ++detailRequest
  if (!quiet) detailBusy.value = true
  try {
    const result = await callQuality.details(id)
    if (request === detailRequest && current.value === id) detail.value = result
  } catch (error) {
    if (!quiet && request === detailRequest) ElMessage.error(toAppError(error).message)
  } finally {
    if (request === detailRequest) detailBusy.value = false
  }
}
async function open(row: QualityCall) {
  cleanupAudio()
  current.value = row.id
  detail.value = undefined
  drawer.value = true
  void loadDetail(row.id)
  const request = new AbortController()
  audioRequest = request
  try {
    const blob = await callQuality.audio(row.id, request.signal)
    if (!request.signal.aborted) audioURL.value = URL.createObjectURL(blob)
  } catch {
    if (!request.signal.aborted) audioError.value = '录音暂时不可用'
  }
}
function close() {
  ++detailRequest
  current.value = ''
  cleanupAudio()
  detail.value = undefined
  semanticDialog.value = false
}
function openSemantic() {
  semanticConfirmed.value = false
  semanticRows.value = (detail.value?.job.segments || []).filter(row => row.role === 'agent').map(row => ({
    id: row.id,
    start_ms: row.start_ms,
    text: row.text.replace(/[\w.+-]+@[\w.-]+\.[a-z]{2,}|\+?[0-9][0-9 ()-]{6,}[0-9]/gi, '[已脱敏]')
  }))
  semanticDialog.value = true
}
async function submitSemantic() {
  if (!current.value || writing.value || !semanticConfirmed.value) return
  const id = current.value
  writing.value = true
  try {
    await callQuality.queueSemantic(id, Object.fromEntries(semanticRows.value.map(row => [row.id, row.text])))
    semanticDialog.value = false
    semanticRows.value = []
    await loadDetail(id)
  } catch (error) {
    ElMessage.error(toAppError(error).message)
  } finally {
    writing.value = false
  }
}
function updateTime() { time.value = (player.value?.currentTime ?? 0) * 1000 }
function seek(ms: number, id?: number) {
  const audio = player.value
  if (!audio || !Number.isFinite(audio.duration)) return
  audio.currentTime = Math.min(audio.duration, ms / 1000)
  focusSegment.value = id
  updateTime()
}
function jump(finding: Finding) {
  const segment = detail.value?.job.segments?.find(row => row.id === finding.segment_ids?.[0])
  seek(segment?.start_ms ?? finding.start_ms, segment?.id)
}
watch(activeIDs, async (ids) => {
  const id = ids.values().next().value
  if (id === undefined || id === lastScroll) return
  lastScroll = id
  await nextTick()
  const box = transcript.value
  const row = box?.querySelector<HTMLElement>(`[data-segment="${id}"]`)
  if (box && row) {
    const offset = row.getBoundingClientRect().top - box.getBoundingClientRect().top
    if (offset < 0 || offset + row.offsetHeight > box.clientHeight) box.scrollTop += offset - 12
  }
})
async function queue() {
  const id = current.value
  writing.value = true
  try {
    await callQuality.queue(id)
    if (id === current.value) await loadDetail(id, true)
    await load()
  } catch (error) { ElMessage.error(toAppError(error).message) }
  finally { writing.value = false }
}
function editRule(rule?: Rule) {
  ruleForm.value = rule ? { ...rule } : newRule()
  phraseText.value = ruleForm.value.phrases.join('\n')
  exclusionText.value = ruleForm.value.exclusions.join('\n')
  ruleDialog.value = true
}
async function saveRule() {
  writing.value = true
  try {
    await callQuality.save({ ...ruleForm.value, phrases: phraseText.value.split('\n'), exclusions: exclusionText.value.split('\n') })
    ruleDialog.value = false
    await load()
  } catch (error) { ElMessage.error(toAppError(error).message) }
  finally { writing.value = false }
}
function editReview(finding: Finding) {
  reviewFinding.value = finding
  const previous = latestReviews.value.get(finding.rule_id)
  reviewDecision.value = previous?.decision || 'confirmed'
  reviewNote.value = previous?.note || ''
  reviewDialog.value = true
}
async function saveReview() {
  const id = current.value
  if (!reviewFinding.value) return
  writing.value = true
  try {
    await callQuality.review(id, reviewFinding.value.rule_id, reviewDecision.value, reviewNote.value)
    reviewDialog.value = false
    if (id === current.value) await loadDetail(id, true)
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
watch(page, () => { if (tab.value === 'calls') void load() })
onMounted(() => {
  void load()
  refresh = setInterval(() => {
    if (drawer.value && current.value && ['queued', 'processing'].includes(detail.value?.job.status || '')) void loadDetail(current.value, true)
    if (tab.value === 'calls' && !busy.value && !writing.value && rows.value.some(row => ['queued', 'processing'].includes(row.status))) void load(true)
  }, 5000)
})
onUnmounted(() => { if (refresh) clearInterval(refresh); close(); ++listRequest })
</script>

<template>
  <main class="app-page">
    <PageHeader title="通话质检" subtitle="筛选通话、回听话术证据并复核判定。">
      <template #actions><el-button :loading="busy" @click="load()">刷新</el-button></template>
    </PageHeader>
    <el-alert v-if="listError" :title="listError" type="error" :closable="false" />
    <el-tabs v-model="tab">
      <el-tab-pane label="质检记录" name="calls">
        <section class="ui-card quality-panel">
          <form class="quality-filters" @submit.prevent="search">
            <el-date-picker v-model="filter.dates" type="daterange" value-format="YYYY-MM-DD" start-placeholder="开始日期" end-placeholder="结束日期" aria-label="通话日期" />
            <el-input v-model="filter.employee" aria-label="员工" placeholder="员工" clearable />
            <el-input v-model="filter.number" aria-label="通话号码" placeholder="主叫或对方号码" clearable />
            <el-select v-model="filter.status" aria-label="处理状态" placeholder="处理状态" clearable>
              <el-option v-for="status in ['unprocessed', 'queued', 'processing', 'ready', 'failed']" :key="status" :value="status" :label="statusNames[status]" />
            </el-select>
            <el-checkbox :model-value="filter.review === 'pending'" @change="filter.review = $event ? 'pending' : ''">仅待复核</el-checkbox>
            <el-button native-type="submit" type="primary">查询</el-button>
          </form>
          <el-alert v-if="!busy && !modeEnabled && !listError" title="本机转写服务不可用" type="warning" :closable="false" />
          <el-table v-loading="busy" :data="rows" empty-text="暂无符合条件的录音">
            <el-table-column label="通话开始时间" min-width="160"><template #default="{ row }">{{ billingDateTime(row.started_at) }}</template></el-table-column>
            <el-table-column prop="username" label="员工" min-width="90" />
            <el-table-column prop="peer" label="对方号码" min-width="155" />
            <el-table-column label="通话时长" width="95"><template #default="{ row }">{{ formatDuration(row.duration_seconds) }}</template></el-table-column>
            <el-table-column label="处理状态" width="115"><template #default="{ row }">{{ statusNames[row.status] || row.status }}</template></el-table-column>
            <el-table-column prop="suspected" label="疑似违规" width="95" />
            <el-table-column prop="needs_review" label="待复核" width="90" />
            <el-table-column label="操作" width="95"><template #default="{ row }"><el-button link type="primary" @click="open(row)">查看质检</el-button></template></el-table-column>
          </el-table>
          <el-pagination v-model:current-page="page" :page-size="30" :total="total" layout="prev, pager, next, total" />
        </section>
      </el-tab-pane>
      <el-tab-pane label="话术规则" name="rules">
        <section class="ui-card quality-panel">
          <el-button type="primary" @click="editRule()">新增规则</el-button>
          <el-table v-loading="busy" :data="rules" empty-text="暂无话术规则">
            <el-table-column prop="name" label="规则" min-width="150" />
            <el-table-column label="类型" width="105"><template #default="{ row }">{{ row.kind === 'required' ? '必说' : '禁说' }}</template></el-table-column>
            <el-table-column label="适用场景" width="115"><template #default="{ row }">{{ row.direction === 'outbound' ? '外呼' : row.direction === 'inbound' ? '来电' : '全部通话' }}</template></el-table-column>
            <el-table-column label="检查时段" width="120"><template #default="{ row }">{{ row.window_seconds ? `前 ${row.window_seconds} 秒` : '整通' }}</template></el-table-column>
            <el-table-column label="状态" width="100"><template #default="{ row }">{{ row.enabled ? '启用' : '停用' }} · v{{ row.version }}</template></el-table-column>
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

    <el-drawer v-model="drawer" title="质检详情" size="min(920px, 100%)" destroy-on-close @close="close">
      <div v-loading="detailBusy" class="quality-detail">
        <template v-if="detail">
          <div class="detail-heading">
            <div><strong>{{ detail.call.peer || '未知号码' }}</strong><p>{{ detail.call.username }} · {{ billingDateTime(detail.call.started_at) }} · {{ statusNames[detail.job.status] }}</p></div>
            <el-button v-if="['failed', 'unprocessed'].includes(detail.job.status)" :disabled="!modeEnabled" :loading="writing" @click="queue">{{ detail.job.status === 'failed' ? '重试转写' : '开始转写' }}</el-button>
          </div>
          <el-alert v-if="detail.job.failure" :title="detail.job.failure" type="warning" :closable="false" />
          <el-alert v-if="audioError" :title="audioError" type="warning" :closable="false" />
          <audio v-if="audioURL" ref="player" :src="audioURL" controls preload="metadata" aria-label="质检录音" @timeupdate="updateTime" @seeked="updateTime" />
          <template v-if="detail.job.status === 'ready'">
            <div class="semantic-actions">
              <el-button v-if="detail.job.audio_mode === 'both' && detail.job.segments?.some(row => row.role === 'agent')"
                :disabled="!detail.semantic_available" @click="openSemantic">脱敏并提交 AI 质检</el-button>
              <span v-if="!detail.semantic_available" class="subtle">DeepSeek 尚未配置，可先回听复核。</span>
            </div>
            <div class="detail-columns">
              <section>
                <h3>逐句转写</h3>
                <p v-if="detail.job.audio_mode === 'mixed'" class="subtle">历史录音为单声道，角色待确认。</p>
                <p v-if="!(detail.job.segments || []).length" class="subtle">未识别到可转写的语音。</p>
                <div ref="transcript" class="transcript">
                  <button v-for="row in detail.job.segments || []" :key="row.id" :data-segment="row.id" type="button"
                    class="segment" :class="{ active: activeIDs.has(row.id), selected: focusSegment === row.id }"
                    :aria-current="activeIDs.has(row.id) ? 'true' : undefined" @click="seek(row.start_ms, row.id)">
                    <span class="segment-meta">{{ seconds(row.start_ms) }} · {{ roleNames[row.role] || row.role }}</span>
                    <span>{{ row.text }}</span>
                    <small v-if="row.zh">{{ row.zh }}</small>
                  </button>
                </div>
              </section>
              <section>
                <h3>话术判定</h3>
                <p v-if="!(detail.job.findings || []).length" class="subtle">质检时没有启用的话术规则。</p>
                <article v-for="finding in detail.job.findings || []" :key="finding.rule_id" class="finding">
                  <strong>{{ finding.name }}</strong>
                  <el-tag :type="finding.result === 'suspected' ? 'danger' : finding.result === 'needs_review' ? 'warning' : 'info'" size="small">{{ statusNames[finding.result] }}</el-tag>
                  <p>{{ finding.reason }} · v{{ finding.rule_version }}</p>
                  <el-button link type="primary" :disabled="!audioURL" @click="jump(finding)">{{ finding.segment_ids?.length ? '回听原话' : `回听 ${seconds(finding.start_ms)}–${seconds(finding.end_ms)}` }}</el-button>
                  <el-button v-if="['suspected', 'needs_review'].includes(finding.result)" link type="primary" @click="editReview(finding)">复核</el-button>
                  <p v-if="latestReviews.get(finding.rule_id)" class="review-note">
                    {{ statusNames[latestReviews.get(finding.rule_id)!.decision] }} · {{ latestReviews.get(finding.rule_id)!.reviewer }}<br>
                    {{ latestReviews.get(finding.rule_id)!.note }}
                  </p>
                </article>
              </section>
            </div>
          </template>
          <p v-else-if="detail.job.status === 'processing' || detail.job.status === 'queued'" class="subtle">正在后台处理，完成后会自动更新。</p>
        </template>
      </div>
    </el-drawer>

    <el-dialog v-model="ruleDialog" :title="ruleForm.id ? '编辑话术规则' : '新增话术规则'" width="min(540px, 94vw)">
      <el-form label-position="top">
        <el-form-item label="规则名称"><el-input v-model="ruleForm.name" maxlength="120" /></el-form-item>
        <div class="rule-fields">
          <el-form-item label="规则类型"><el-select v-model="ruleForm.kind"><el-option label="必说" value="required" /><el-option label="禁说" value="forbidden" /></el-select></el-form-item>
          <el-form-item label="通话场景"><el-select v-model="ruleForm.direction"><el-option label="全部" value="all" /><el-option label="外呼" value="outbound" /><el-option label="来电" value="inbound" /></el-select></el-form-item>
          <el-form-item label="检查前多少秒（0 为整通）"><el-input-number v-model="ruleForm.window_seconds" :min="0" :max="1800" :step="1" step-strictly /></el-form-item>
        </div>
        <el-form-item label="匹配表达（同义表达一行一条）"><el-input v-model="phraseText" type="textarea" :rows="3" /></el-form-item>
        <el-form-item label="例外表达（包含匹配内容的否定句等，一行一条）"><el-input v-model="exclusionText" type="textarea" :rows="3" /></el-form-item>
        <el-form-item label="判定方式"><span>DeepSeek 语义质检{{ semanticAvailable ? '' : ' · 尚未配置' }}</span></el-form-item>
        <el-form-item label="启用"><el-switch v-model="ruleForm.enabled" /></el-form-item>
      </el-form>
      <template #footer><el-button @click="ruleDialog = false">取消</el-button><el-button type="primary" :loading="writing" @click="saveRule">保存规则</el-button></template>
    </el-dialog>

    <el-dialog v-model="semanticDialog" title="确认脱敏后提交" width="min(680px, 94vw)" @closed="semanticRows = []">
      <p>请删除姓名、病情和其他可识别客户的信息，保留判断话术所需的原意。无法脱敏的整句请改成 [无法脱敏]，该句所在的规则时段交由人工复核。</p>
      <div class="semantic-editor">
        <el-form-item v-for="row in semanticRows" :key="row.id" :label="seconds(row.start_ms)">
          <el-input v-model="row.text" type="textarea" :rows="2" />
        </el-form-item>
      </div>
      <el-checkbox v-model="semanticConfirmed">我已确认这些片段可以发送给 DeepSeek</el-checkbox>
      <template #footer>
        <el-button @click="semanticDialog = false">取消</el-button>
        <el-button type="primary" :loading="writing" :disabled="!semanticConfirmed" @click="submitSemantic">提交质检</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="reviewDialog" title="复核话术判定" width="min(460px, 94vw)">
      <el-form label-position="top">
        <el-form-item label="复核结论"><el-select v-model="reviewDecision"><el-option label="确认违规" value="confirmed" /><el-option label="驳回判定" value="dismissed" /><el-option label="仍需复核" value="needs_review" /></el-select></el-form-item>
        <el-form-item label="备注"><el-input v-model="reviewNote" type="textarea" maxlength="500" :rows="3" /></el-form-item>
      </el-form>
      <template #footer><el-button @click="reviewDialog = false">取消</el-button><el-button type="primary" :loading="writing" @click="saveReview">保存复核</el-button></template>
    </el-dialog>
  </main>
</template>

<style scoped>
.semantic-actions { display: flex; gap: 12px; align-items: center; margin: 12px 0; flex-wrap: wrap; }
.semantic-editor { max-height: 52vh; overflow: auto; padding-inline-end: 8px; }
.quality-panel { padding: 16px; display: grid; gap: 14px; justify-items: start; min-width: 0; }
.quality-panel > .el-table { width: 100%; }
.quality-filters { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; width: 100%; }
.quality-filters .el-input, .quality-filters .el-select { width: 144px; }
.quality-filters :deep(.el-date-editor) { width: 270px; flex-grow: 0; max-width: 100%; }
.quality-detail { display: grid; gap: 12px; min-height: 140px; }
.detail-heading { display: flex; justify-content: space-between; align-items: start; gap: 8px; }
.detail-heading strong { font-size: 19px; }
.detail-heading p, .subtle, .finding p { margin: 6px 0; color: var(--el-text-color-secondary); font-size: 13px; }
audio { width: 100%; }
.detail-columns { display: grid; grid-template-columns: minmax(0, 1.2fr) minmax(0, 1fr); gap: 18px; }
.detail-columns h3 { margin: 8px 0; }
.transcript { max-height: 55vh; overflow-y: auto; display: grid; align-content: start; gap: 6px; }
.segment { display: grid; text-align: left; gap: 3px; padding: 8px 10px; border: 1px solid transparent; border-radius: 8px; background: var(--el-fill-color-light); color: var(--el-text-color-primary); overflow-wrap: anywhere; }
.segment.active { border-color: var(--el-color-primary); background: var(--el-color-primary-light-9); }
.segment.selected { border-color: var(--el-color-primary-light-5); }
.segment-meta, .segment small { color: var(--el-text-color-secondary); }
.segment-meta { font-size: 12px; font-weight: 600; }
.finding { border: 1px solid var(--el-border-color-light); padding: 10px; margin-bottom: 8px; border-radius: 8px; }
.finding strong { margin-right: 8px; }
.finding .review-note { white-space: pre-wrap; overflow-wrap: anywhere; }
.rule-fields { display: flex; flex-wrap: wrap; gap: 12px; }
.rule-fields .el-select { width: 105px; }
@media (max-width: 680px) { .detail-columns { grid-template-columns: minmax(0, 1fr); } }
</style>
