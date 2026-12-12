<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { ArrowLeft24Regular, ChevronLeft24Regular, ChevronRight24Regular, Play24Regular, Search24Regular } from '@vicons/fluent'
import ErrorState from '../components/ErrorState.vue'
import QualityRecordingPlayer from '../components/quality/QualityRecordingPlayer.vue'
import { billingDateTime } from '../services/billing'
import { callQuality, type Finding, type QualityDetail, type Review, type Segment } from '../services/call-quality'
import { toAppError } from '../services/http'
import { useAuthStore } from '../stores/auth'
import { useCallQualityList } from '../stores/callQualityList'
import { needsQualityReview, qualityDirection, qualityQueueStatus, qualityStatus, speakerLabels } from '../utils/callQuality'
import { formatDuration } from '../utils/phone'

const route = useRoute()
const router = useRouter()
const navigation = useCallQualityList()
navigation.openFor(useAuthStore().user?.id || '')
const callId = String(route.params.callId || '')
const fromList = window.history.state?.fromQualityList === true &&
  window.history.state?.back?.split('?')[0] === '/call-quality'
const entry = computed(() => navigation.ids.indexOf(callId))
const previousCall = computed(() => entry.value > 0 ? navigation.ids[entry.value - 1] : undefined)
const nextCall = computed(() => entry.value >= 0 ? navigation.ids[entry.value + 1] : undefined)

const detail = ref<QualityDetail>()
const workspace = ref<HTMLElement>()
const loading = ref(true)
const error = ref('')
const writing = ref(false)
const player = ref<InstanceType<typeof QualityRecordingPlayer>>()
const audioReady = ref(false)
const time = ref(-1)
const transcript = ref<HTMLElement>()
const follow = ref(true)
const speaker = ref('all')
const searchText = ref('')
const focusSegment = ref<number>()
const editingRoles = ref(false)
const roleEdits = ref<Record<number, string>>({})
const findingFilter = ref<'pending' | 'all'>()
const reviewing = ref('')
const reviewDecision = ref('confirmed')
const reviewNote = ref('')
const semanticDialog = ref(false)
const semanticConfirmed = ref(false)
const semanticRows = ref<Array<{ id: number; start_ms: number; text: string }>>([])
let semanticRevision = 0
let reviewRevision = 0
let latestRequest = 0
let refresh: ReturnType<typeof setInterval> | undefined

const segments = computed(() => detail.value?.job.segments || [])
const rolesPending = computed(() => Object.keys(roleEdits.value).length > 0)
const isMixed = computed(() => detail.value?.job.audio_mode === 'mixed')
const unlabeled = computed(() => segments.value.filter(row => !speakerLabels[segmentRole(row)]).length)
const bySegment = computed(() => new Map(segments.value.map(row => [row.id, row])))
const visibleSegments = computed(() => {
  const text = searchText.value.trim().toLowerCase()
  return segments.value.filter(row =>
    (speaker.value === 'all' || segmentRole(row) === speaker.value) &&
    (!text || row.text.toLowerCase().includes(text) || row.zh?.toLowerCase().includes(text))
  )
})
const activeIDs = computed(() => new Set(
  visibleSegments.value.filter(row => row.start_ms <= time.value && time.value < row.end_ms).map(row => row.id)
))
const firstActive = computed(() => activeIDs.value.values().next().value)
const latestReviews = computed(() => {
  const result = new Map<string, Review>()
  for (const review of detail.value?.reviews || []) if (!result.has(review.rule_id)) result.set(review.rule_id, review)
  return result
})
const findings = computed(() => detail.value?.job.findings || [])
const pendingFindings = computed(() => findings.value.filter(row => needsQualityReview(row, latestReviews.value.get(row.rule_id))))
const visibleFindingFilter = computed(() => findingFilter.value || (pendingFindings.value.length ? 'pending' : 'all'))
const visibleFindings = computed(() => {
  if (visibleFindingFilter.value === 'pending') return pendingFindings.value
  const pending = new Set(pendingFindings.value.map(row => row.rule_id))
  return [...pendingFindings.value, ...findings.value.filter(row => !pending.has(row.rule_id))]
})
const canQueue = computed(() => ['unprocessed', 'failed'].includes(detail.value?.job.status || ''))
const processing = computed(() => ['queued', 'processing'].includes(detail.value?.job.status || ''))

function backToList() {
  if (fromList) router.back()
  else void router.push({ name: 'CallQuality' })
}
function seconds(ms: number) { return formatDuration(ms / 1000) }
function segmentRole(segment: Segment) { return roleEdits.value[segment.id] || segment.role }
function showFindingResult(finding: Finding) {
  return latestReviews.value.get(finding.rule_id)?.decision || finding.result
}
function findingTone(finding: Finding) {
  const result = showFindingResult(finding)
  if (result === 'confirmed' || result === 'suspected') return 'danger'
  if (result === 'needs_review') return 'warning'
  return result === 'pass' ? 'success' : 'info'
}

async function load(quiet = false) {
  const request = ++latestRequest
  if (!quiet) {
    if (!detail.value) loading.value = true
    error.value = ''
  }
  try {
    const result = await callQuality.details(callId)
    if (request === latestRequest) detail.value = result
  } catch (reason) {
    if (request === latestRequest && !quiet) error.value = toAppError(reason).message
  } finally {
    if (request === latestRequest) loading.value = false
  }
}

function scrollToSegment(id: number) {
  const box = transcript.value
  const row = box?.querySelector<HTMLElement>('[data-segment="' + id + '"]')
  if (!row || !box) return
  const offset = row.getBoundingClientRect().top - box.getBoundingClientRect().top
  if (offset < 0 || offset + row.offsetHeight > box.clientHeight) box.scrollTop += offset - 14
}
watch([firstActive, follow], async ([id, enabled]) => {
  if (id === undefined || !enabled) return
  await nextTick()
  scrollToSegment(id)
})
async function listen(ms: number, id?: number) {
  if (!audioReady.value) return
  if (id !== undefined && !visibleSegments.value.some(row => row.id === id)) {
    speaker.value = 'all'
    searchText.value = ''
  }
  focusSegment.value = id
  player.value?.seek(ms / 1000, true)
  if (id !== undefined) {
    await nextTick()
    scrollToSegment(id)
  }
}
function evidenceFor(finding: Finding) {
  return (finding.segment_ids || []).flatMap(id => {
    const segment = bySegment.value.get(id)
    return segment ? [segment] : []
  })
}
function changeRole(row: Segment, event: Event) {
  const role = (event.target as HTMLSelectElement).value
  if (role === row.role) delete roleEdits.value[row.id]
  else roleEdits.value[row.id] = role
}

async function runWrite(request: () => Promise<void>, onSuccess?: () => void) {
  if (writing.value) return
  writing.value = true
  try {
    await request()
    onSuccess?.()
    await load()
  } catch (reason) {
    ElMessage.error(toAppError(reason).message)
  } finally {
    writing.value = false
  }
}
function saveRoles() {
  if (!detail.value || !rolesPending.value) return
  const revision = detail.value.job.transcript_revision
  void runWrite(() => callQuality.saveRoles(callId, roleEdits.value, revision), () => {
    roleEdits.value = {}
    editingRoles.value = false
    ElMessage.success('说话人已保存')
  })
}
function openSemantic() {
  if (!detail.value?.agent_roles_ready || rolesPending.value) return
  semanticRevision = detail.value.job.transcript_revision
  semanticConfirmed.value = false
  semanticRows.value = segments.value.filter(row => row.role === 'agent').map(row => ({
    id: row.id,
    start_ms: row.start_ms,
    text: row.text.replace(/[\w.+-]+@[\w.-]+\.[a-z]{2,}|\+?[0-9][0-9 ()-]{6,}[0-9]/gi, '[已脱敏]')
  }))
  semanticDialog.value = true
}
function submitSemantic() {
  if (!semanticConfirmed.value) return
  const rows = Object.fromEntries(semanticRows.value.map(row => [row.id, row.text]))
  void runWrite(() => callQuality.queueSemantic(callId, rows, semanticRevision), () => {
    semanticDialog.value = false
    semanticRows.value = []
  })
}
function editReview(finding: Finding) {
  if (!detail.value || rolesPending.value) return
  reviewRevision = detail.value.job.transcript_revision
  const previous = latestReviews.value.get(finding.rule_id)
  reviewDecision.value = previous?.decision || 'confirmed'
  reviewNote.value = previous?.note || ''
  reviewing.value = finding.rule_id
}
function saveReview(id: string) {
  void runWrite(() => callQuality.review(callId, id, reviewDecision.value, reviewNote.value, reviewRevision), () => {
    reviewing.value = ''
    ElMessage.success('复核已保存')
  })
}

onMounted(() => {
  workspace.value?.closest('.app-main')?.scrollTo(0, 0)
  void load()
  refresh = setInterval(() => {
    if (processing.value && !writing.value) void load(true)
  }, 5000)
})
onUnmounted(() => {
  if (refresh) clearInterval(refresh)
  ++latestRequest
})
</script>

<template>
  <main ref="workspace" class="app-page quality-detail">
    <nav class="detail-nav" aria-label="质检详情导航">
      <button class="back-link" type="button" @click="backToList">
        <el-icon><ArrowLeft24Regular /></el-icon>返回质检列表
      </button>
      <div v-if="entry >= 0 && navigation.ids.length > 1" class="record-nav">
        <router-link v-if="previousCall" replace class="nav-link"
          :to="{ name: 'CallQualityDetail', params: { callId: previousCall }, state: { fromQualityList: fromList } }">
          <el-icon><ChevronLeft24Regular /></el-icon>上一通
        </router-link>
        <span class="record-index">{{ entry + 1 }} / {{ navigation.ids.length }}</span>
        <router-link v-if="nextCall" replace class="nav-link"
          :to="{ name: 'CallQualityDetail', params: { callId: nextCall }, state: { fromQualityList: fromList } }">
          下一通<el-icon><ChevronRight24Regular /></el-icon>
        </router-link>
      </div>
    </nav>

    <ErrorState v-if="error" title="质检详情加载失败" :message="error" retry-text="重试" @retry="load()" />
    <el-skeleton v-if="loading && !detail" animated :rows="6" class="detail-loading" />
    <template v-if="detail">
      <header class="detail-header">
        <div>
          <h1>{{ detail.call.peer || '未知号码' }}</h1>
          <dl class="call-meta">
            <div v-if="qualityDirection(detail.call.direction)"><dt>方向</dt><dd>{{ qualityDirection(detail.call.direction) }}</dd></div>
            <div v-if="detail.call.username"><dt>员工</dt><dd>{{ detail.call.username }}</dd></div>
            <div v-if="detail.call.source_number"><dt>线路</dt><dd>{{ detail.call.source_number }}</dd></div>
            <div><dt>开始</dt><dd>{{ billingDateTime(detail.call.started_at) }}</dd></div>
            <div><dt>时长</dt><dd>{{ formatDuration(detail.call.duration_seconds) }}</dd></div>
          </dl>
        </div>
        <div class="header-actions">
          <el-tag :type="detail.job.status === 'failed' ? 'danger' : 'info'">{{ qualityQueueStatus(detail.call) }}</el-tag>
          <el-button v-if="canQueue" type="primary" :loading="writing" @click="runWrite(() => callQuality.queue(callId))">
            {{ detail.job.status === 'failed' ? '重试转写' : '开始转写' }}
          </el-button>
          <el-button v-if="detail.job.status === 'ready' && detail.agent_roles_ready && detail.semantic_available" type="primary"
            :disabled="rolesPending || writing" @click="openSemantic">脱敏并提交 AI 质检</el-button>
        </div>
      </header>

      <div class="sticky-player">
        <QualityRecordingPlayer ref="player" :call-id="callId" @position="time = $event" @ready="audioReady = $event" />
      </div>

      <el-alert v-if="detail.job.status === 'failed' && detail.job.failure" :title="detail.job.failure" type="warning" :closable="false" />
      <div v-if="detail.job.status === 'ready'" class="review-workspace">
        <section class="ui-card workspace-panel" aria-labelledby="transcript-title">
          <header class="panel-header">
            <div class="panel-title">
              <h2 id="transcript-title">逐句转写</h2>
              <div class="transcript-actions">
                <el-button v-if="isMixed && segments.length" text type="primary" :disabled="rolesPending"
                  @click="editingRoles = !editingRoles">{{ editingRoles ? '收起标注' : '标注说话人' }}</el-button>
                <el-button v-if="rolesPending" type="primary" size="small" :loading="writing" @click="saveRoles">保存说话人</el-button>
              </div>
            </div>
            <div v-if="segments.length" class="transcript-tools">
              <div class="switcher" role="group" aria-label="按说话人筛选">
                <button v-for="choice in ['all', 'agent', 'remote']" :key="choice" type="button" :aria-pressed="speaker === choice"
                  @click="speaker = choice">{{ speakerLabels[choice] || '全部' }}</button>
              </div>
              <el-input v-model="searchText" placeholder="搜索转写内容" aria-label="搜索转写内容" clearable size="small">
                <template #prefix><el-icon><Search24Regular /></el-icon></template>
              </el-input>
              <el-checkbox v-model="follow" size="small">跟随播放</el-checkbox>
            </div>
            <p v-if="isMixed && unlabeled && !editingRoles" class="muted">单声道录音，{{ unlabeled }} 句可回听标注。</p>
            <p v-if="isMixed && editingRoles" class="muted">回听每句后，选择「我」或「客户」。</p>
          </header>
          <div ref="transcript" class="panel-scroll transcript">
            <p v-if="!visibleSegments.length" class="panel-empty">{{ segments.length ? '没有匹配的语句' : '未识别到可转写的语音' }}</p>
            <div v-for="row in visibleSegments" :key="row.id" class="segment-row">
              <button type="button" :data-segment="row.id" class="segment" :data-speaker="segmentRole(row)"
                :class="{ active: activeIDs.has(row.id), selected: focusSegment === row.id }"
                :aria-current="activeIDs.has(row.id) ? 'true' : undefined" :disabled="!audioReady" @click="listen(row.start_ms, row.id)">
                <time>{{ seconds(row.start_ms) }}</time>
                <span class="segment-content">
                  <strong v-if="speakerLabels[segmentRole(row)]">{{ speakerLabels[segmentRole(row)] }}</strong>
                  <span>{{ row.text }}</span>
                  <small v-if="row.zh && !roleEdits[row.id]">{{ row.zh }}</small>
                </span>
                <el-icon class="play-sentence" aria-hidden="true"><Play24Regular /></el-icon>
              </button>
              <select v-if="isMixed && editingRoles" class="speaker-select" :aria-label="'第 ' + row.id + ' 句说话人'"
                :disabled="writing" :value="speakerLabels[segmentRole(row)] ? segmentRole(row) : ''" @change="changeRole(row, $event)">
                <option value="" disabled>说话人</option>
                <option value="agent">我</option>
                <option value="remote">客户</option>
              </select>
            </div>
          </div>
        </section>

        <section class="ui-card workspace-panel" aria-labelledby="findings-title">
          <header class="panel-header">
            <div class="panel-title">
              <h2 id="findings-title">话术判定</h2>
              <div v-if="findings.length" class="switcher" role="group" aria-label="判定筛选">
                <button type="button" :aria-pressed="visibleFindingFilter === 'pending'" @click="findingFilter = 'pending'">
                  待复核 {{ pendingFindings.length }}
                </button>
                <button type="button" :aria-pressed="visibleFindingFilter === 'all'" @click="findingFilter = 'all'">
                  全部 {{ findings.length }}
                </button>
              </div>
            </div>
          </header>
          <div class="panel-scroll findings">
            <p v-if="!visibleFindings.length" class="panel-empty">{{ findings.length ? '目前没有待复核的规则' : '暂无话术判定' }}</p>
            <article v-for="finding in visibleFindings" :key="finding.rule_id" class="finding" :data-tone="findingTone(finding)">
              <div class="finding-heading">
                <div>
                  <span class="rule-kind">{{ finding.kind === 'required' ? '必须说' : '不能说' }}</span>
                  <h3>{{ finding.name }}</h3>
                </div>
                <el-tag :type="findingTone(finding)" size="small">{{ qualityStatus(showFindingResult(finding)) }}</el-tag>
              </div>
              <p v-if="finding.reason">{{ finding.reason }}</p>
              <div class="evidence">
                <template v-if="evidenceFor(finding).length">
                  <button v-for="item in evidenceFor(finding)" :key="item.id" type="button" class="evidence-link" :disabled="!audioReady"
                    :title="item.text" @click="listen(item.start_ms, item.id)">
                    <el-icon><Play24Regular /></el-icon>回听 {{ seconds(item.start_ms) }}
                  </button>
                </template>
                <button v-else-if="finding.end_ms > finding.start_ms && finding.result !== 'not_applicable'" type="button"
                  class="evidence-link" :disabled="!audioReady" @click="listen(finding.start_ms)">
                  <el-icon><Play24Regular /></el-icon>回听 {{ seconds(finding.start_ms) }}–{{ seconds(finding.end_ms) }}
                </button>
                <el-button v-if="['suspected', 'needs_review'].includes(finding.result) && reviewing !== finding.rule_id"
                  text type="primary" :disabled="rolesPending || writing || !!reviewing" @click="editReview(finding)">
                  {{ latestReviews.has(finding.rule_id) ? '修改复核' : '复核' }}
                </el-button>
              </div>
              <p v-if="latestReviews.get(finding.rule_id)" class="review-note">
                {{ latestReviews.get(finding.rule_id)?.reviewer }} · {{ qualityStatus(showFindingResult(finding)) }}
                <template v-if="latestReviews.get(finding.rule_id)?.note"><br>{{ latestReviews.get(finding.rule_id)?.note }}</template>
              </p>
              <form v-if="reviewing === finding.rule_id" class="review-form" @submit.prevent="saveReview(finding.rule_id)">
                <el-select v-model="reviewDecision" aria-label="复核结论">
                  <el-option label="确认违规" value="confirmed" />
                  <el-option label="驳回判定" value="dismissed" />
                  <el-option label="仍需复核" value="needs_review" />
                </el-select>
                <el-input v-model="reviewNote" aria-label="复核备注" placeholder="复核备注（选填）" type="textarea" maxlength="500" :rows="2" />
                <div>
                  <el-button text :disabled="writing" @click="reviewing = ''">取消</el-button>
                  <el-button type="primary" native-type="submit" :loading="writing" :disabled="rolesPending">保存复核</el-button>
                </div>
              </form>
            </article>
          </div>
          <p v-if="!detail.semantic_available" class="model-status">AI 质检尚未配置，可回听后人工复核。</p>
        </section>
      </div>
      <section v-else class="ui-card blank-state">
        <h2>{{ processing ? qualityQueueStatus(detail.call) : '暂无逐句转写' }}</h2>
        <p v-if="detail.call.queue?.reason">{{ detail.call.queue.reason }}</p>
        <p v-if="detail.call.queue?.next_at">{{ detail.call.queue.state === 'retry' ? '最早重试' : '下次检查' }} {{ billingDateTime(detail.call.queue.next_at) }}</p>
      </section>
    </template>

    <el-dialog v-model="semanticDialog" title="确认脱敏后提交" width="min(680px, 94vw)" @closed="semanticRows = []">
      <p>请删除姓名、病情和其他可识别客户的信息，保留话术原意。无法脱敏的整句请改成 [无法脱敏]，由人工复核。</p>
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
  </main>
</template>

<style scoped>
.quality-detail { display: grid; gap: 14px; }
.detail-nav, .record-nav, .detail-header, .header-actions, .panel-title, .transcript-actions { display: flex; align-items: center; }
.detail-nav, .detail-header, .panel-title { justify-content: space-between; gap: 12px; }
.back-link, .nav-link { display: inline-flex; align-items: center; gap: 6px; min-height: 34px; padding: 0 9px; border: 1px solid var(--ui-border); border-radius: 7px; background: var(--ui-surface); color: var(--ui-text); cursor: pointer; text-decoration: none; font: inherit; font-size: 13px; white-space: nowrap; }
.back-link:hover, .nav-link:hover { background: var(--ui-surface-muted); color: var(--ui-primary); }
.record-nav { gap: 8px; }
.record-index, .muted { color: var(--ui-text-muted); font-size: 12px; }
.detail-header { align-items: flex-start; padding: 2px 0 1px; }
.detail-header h1 { margin: 0 0 5px; color: var(--ui-text); font-size: clamp(22px, 2.7vw, 31px); font-weight: 650; line-height: 1.2; overflow-wrap: anywhere; font-variant-numeric: tabular-nums; }
.call-meta, .call-meta div { display: flex; flex-wrap: wrap; align-items: baseline; }
.call-meta { margin: 0; gap: 5px 16px; }
.call-meta div { gap: 4px; font-size: 13px; }
.call-meta dt { color: var(--ui-text-muted); }
.call-meta dd { margin: 0; color: var(--ui-text); font-variant-numeric: tabular-nums; }
.header-actions { flex-shrink: 0; flex-wrap: wrap; justify-content: flex-end; gap: 8px; padding-top: 2px; }
.sticky-player { position: sticky; top: 0; z-index: 4; }
.review-workspace { display: grid; grid-template-columns: minmax(0, 1.5fr) minmax(0, 1fr); align-items: start; gap: 14px; }
.workspace-panel { min-width: 0; overflow: hidden; }
.panel-header { padding: 12px 14px 10px; border-bottom: 1px solid var(--ui-border); }
.panel-title { flex-wrap: wrap; min-height: 29px; }
.panel-title h2, .blank-state h2 { margin: 0; color: var(--ui-text); font-size: 15px; font-weight: 650; }
.transcript-tools { margin-top: 9px; display: flex; align-items: center; flex-wrap: wrap; gap: 7px; }
.transcript-tools .el-input { flex: 1; min-width: 125px; }
.el-checkbox { margin-right: 0; }
.switcher { display: inline-flex; gap: 2px; padding: 2px; border-radius: 6px; background: var(--ui-surface-muted); }
.switcher button { border: 1px solid transparent; border-radius: 5px; padding: 3px 8px; background: transparent; color: var(--ui-text-muted); font: inherit; font-size: 12px; cursor: pointer; }
.switcher button[aria-pressed="true"] { border-color: var(--ui-border); background: var(--ui-surface); color: var(--ui-text); font-weight: 600; }
.panel-header .muted { margin: 7px 0 0; }
.panel-scroll { min-height: 160px; max-height: clamp(280px, calc(100dvh - 335px), 70dvh); overflow: auto; scrollbar-gutter: stable; }
.transcript { display: grid; align-content: start; gap: 5px; padding: 9px; }
.segment-row { display: flex; gap: 6px; align-items: start; min-width: 0; }
.segment { flex: 1; min-width: 0; display: grid; grid-template-columns: 48px minmax(0, 1fr) 16px; align-items: start; gap: 7px; padding: 8px 7px 8px 10px; border: 1px solid transparent; border-radius: 7px; color: var(--ui-text); text-align: left; background: transparent; font: inherit; cursor: pointer; }
.segment:hover:not(:disabled), .segment.selected { background: var(--ui-surface-muted); }
.segment.active { background: color-mix(in srgb, var(--ui-accent) 8%, var(--ui-surface)); border-color: color-mix(in srgb, var(--ui-accent) 37%, var(--ui-border)); box-shadow: inset 3px 0 var(--ui-accent); }
.segment:disabled { cursor: default; }
.segment time { font: 12px var(--ui-font-mono); color: var(--ui-text-muted); margin-top: 2px; }
.segment-content { display: grid; gap: 3px; font-size: 14px; line-height: 1.5; overflow-wrap: anywhere; }
.segment-content strong { width: fit-content; color: var(--ui-primary); font-size: 11px; font-weight: 650; }
.segment[data-speaker="remote"] .segment-content strong { color: var(--ui-success); }
.segment-content small { color: var(--ui-text-muted); }
.play-sentence { opacity: 0; align-self: center; color: var(--ui-primary); }
.segment:hover .play-sentence, .segment:focus-visible .play-sentence, .segment.active .play-sentence { opacity: 1; }
.speaker-select { width: 75px; padding: 4px; margin-top: 8px; border-radius: 5px; border: 1px solid var(--ui-border); background: var(--ui-surface); color: var(--ui-text); font-size: 12px; }
.findings { padding: 9px 12px; }
.finding { padding: 10px; border: 1px solid var(--ui-border); border-radius: 8px; margin-bottom: 8px; }
.finding[data-tone="danger"] { border-left: 3px solid var(--ui-danger); }
.finding[data-tone="warning"] { border-left: 3px solid var(--ui-warning); }
.finding-heading { display: flex; align-items: flex-start; justify-content: space-between; gap: 8px; }
.finding-heading h3 { margin: 1px 0; color: var(--ui-text); font-size: 14px; font-weight: 650; overflow-wrap: anywhere; }
.rule-kind, .finding p, .model-status, .blank-state p { font-size: 12px; color: var(--ui-text-muted); }
.finding p { margin: 6px 0; overflow-wrap: anywhere; }
.finding .review-note { border-radius: 4px; background: var(--ui-surface-muted); padding: 5px 7px; white-space: pre-wrap; }
.evidence { display: flex; flex-wrap: wrap; gap: 4px; align-items: center; }
.evidence-link { border: 1px solid var(--ui-border); border-radius: 5px; display: inline-flex; align-items: center; gap: 4px; min-height: 28px; padding: 0 6px; color: var(--ui-primary); background: var(--ui-surface); font: inherit; font-size: 12px; cursor: pointer; }
.evidence-link:hover:not(:disabled) { background: var(--ui-surface-muted); }
.evidence-link:disabled { color: var(--ui-text-muted); cursor: default; }
.review-form { display: grid; gap: 7px; margin-top: 8px; padding-top: 9px; border-top: 1px solid var(--ui-border); }
.review-form > div:last-child { display: flex; justify-content: flex-end; }
.panel-empty { margin: 0; padding: 24px 12px; text-align: center; font-size: 13px; color: var(--ui-text-muted); }
.model-status { padding: 9px 14px; margin: 0; border-top: 1px solid var(--ui-border); }
.detail-loading, .blank-state { padding: 20px; }
.semantic-editor { max-height: 52vh; overflow: auto; padding-inline-end: 8px; }
:where(button, select, a):focus-visible { outline: 2px solid var(--ui-accent); outline-offset: 1px; }
@media (max-width: 800px) {
  .review-workspace { grid-template-columns: minmax(0, 1fr); }
  .panel-scroll { max-height: 55dvh; }
  .detail-header { align-items: stretch; flex-direction: column; }
  .header-actions { justify-content: flex-start; }
}
@media (max-width: 420px) {
  .detail-nav, .record-nav { gap: 4px; }
  .back-link, .nav-link { padding-inline: 5px; font-size: 12px; }
  .record-index { font-size: 11px; }
  .panel-header { padding-inline: 9px; }
  .segment { grid-template-columns: 37px minmax(0, 1fr); }
  .play-sentence { display: none; }
}
</style>
