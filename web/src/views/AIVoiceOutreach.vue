<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import AIVoiceBatchDialog from '../components/AIVoiceBatchDialog.vue'
import PageHeader from '../components/PageHeader.vue'
import { t } from '../i18n'
import { aiVoice, type VoiceBatch, type VoiceRecipient } from '../services/ai-voice'
import { billingDateTime } from '../services/billing'
import { enterpriseService, type Enterprise } from '../services/enterprises'
import { toAppError } from '../services/http'

const batches = ref<VoiceBatch[]>([])
const enterprises = ref<Enterprise[]>([])
const selected = ref('')
const detail = ref<{ batch: VoiceBatch; items: VoiceRecipient[] }>()
const available = ref<boolean>()
const loading = ref(false)
const saving = ref(false)
const listError = ref('')
const detailError = ref('')
const optionsError = ref('')
const errorText = computed(() => listError.value || detailError.value || optionsError.value)
const createOpen = ref(false)
const integrationOpen = ref(false)
const integrationKey = ref('')
const integration = ref({ enterprise: '', organization: '', callback: '' })
const previewURL = ref('')
const previewID = ref('')
const scriptEditor = ref<VoiceRecipient>()
const scriptEditorOpen = ref(false)
const scriptText = ref('')
const startLocal = ref('')
const items = computed(() => detail.value?.items || [])
const reviewing = computed(() => items.value.filter(row => row.status === 'review').length)
const awaitingAudio = computed(() => items.value.some(row => ['draft', 'preparing', 'generating'].includes(row.status)))
const batch = computed(() => detail.value?.batch)

function batchDate(row: VoiceBatch) {
  return row.batch_date || billingDateTime(row.created_at).slice(0, 10)
}

function localStartTime(value?: string) {
  return value ? billingDateTime(value).slice(0, 16).replace(' ', 'T') : ''
}

function batchLabel(row: VoiceBatch) {
  return [batchDate(row), row.title, row.username || row.organization, billingDateTime(row.created_at).slice(11)]
    .filter(Boolean).join(' · ')
}
const editable = computed(() => !!batch.value && !batch.value.approved_at && !batch.value.stopped_at)
const mayApprove = computed(() => editable.value && reviewing.value > 0 && !awaitingAudio.value)
const mayGenerate = computed(() => editable.value && items.value.some(row => row.status === 'draft' ||
  (row.status === 'failed' && ['generation_failed', 'synthesis_failed'].includes(row.reason || ''))))
let interval: ReturnType<typeof setInterval> | undefined
let listRequest = 0
let detailRequest = 0
let previewRequest = 0
let pageActive = true

const stateNames: Record<string, string> = {
  draft: '待生成', preparing: '等待生成', generating: '生成和质检中', review: '待审核', queued: '待拨打', dialing: '拨打或播报中',
  played: '已播完', failed: '未完成', stopped: '已停呼', canceled: '已取消'
}
const reasons: Record<string, string> = {
  generation_failed: '话术生成失败', script_rejected: '话术未通过 AI 质检', synthesis_failed: '音频合成失败',
  playback_failed: '播报失败', hung_up_during_playback: '接通后提前挂断', busy: '忙线', declined: '拒接',
  no_answer: '未接', line_wait: '等待同地区空闲卡', destination_country_unknown: '无法确认被叫号码国家或地区', dial_failed: '拨号失败', opted_out: '客户要求停呼',
  batch_stopped: '批次已停止', review_rejected: '审核已排除', interrupted_review: '任务中断，需核对通话记录'
}

async function refresh(silent = false) {
  if (loading.value) return
  const request = ++listRequest
  loading.value = true
  try {
    const result = await aiVoice.list()
    if (!pageActive || request !== listRequest) return
    batches.value = result.batches || []
    available.value = result.ai_available
    listError.value = ''
    if (selected.value) {
      await loadDetail(selected.value)
    } else if (batches.value.length) {
      await selectBatch(batches.value[0].id)
    }
  } catch (error) {
    if (pageActive && request === listRequest && (!silent || available.value === undefined)) {
      listError.value = `读取外呼批次失败。 ${toAppError(error).message}`
    }
  } finally {
    if (request === listRequest) loading.value = false
  }
}

async function reloadPage() {
  await Promise.all([refresh(), loadOptions()])
}

async function loadOptions() {
  try {
    const result = await enterpriseService.list()
    if (!pageActive) return
    enterprises.value = result
    optionsError.value = ''
  } catch (error) {
    if (pageActive) optionsError.value = `读取企业列表失败。 ${toAppError(error).message}`
  }
}

async function loadDetail(id: string) {
  const request = ++detailRequest
  try {
    const data = await aiVoice.get(id)
    if (pageActive && request === detailRequest && selected.value === id) {
      detail.value = data
      detailError.value = ''
    }
  } catch (error) {
    if (pageActive && request === detailRequest) detailError.value = toAppError(error).message
  }
}

async function selectBatch(id: string) {
  clearPreview()
  detailError.value = ''
  detail.value = undefined
  selected.value = id
  startLocal.value = ''
  await loadDetail(id)
  if (selected.value === id && batch.value?.starts_at) {
    startLocal.value = localStartTime(batch.value.starts_at)
  }
}

function onBatchCreated(row: VoiceBatch) {
  // Discard a list response that began before the batch was created.
  ++listRequest
  loading.value = false
  batches.value = [row, ...batches.value.filter(batch => batch.id !== row.id)].slice(0, 100)
  listError.value = ''
  void selectBatch(row.id)
  ElMessage.success('外呼批次已创建，可以提前生成音频')
}

function clearPreview() {
  ++previewRequest
  if (previewURL.value) URL.revokeObjectURL(previewURL.value)
  previewURL.value = ''
  previewID.value = ''
}

async function preview(item: VoiceRecipient) {
  const id = selected.value
  if (!id) return
  clearPreview()
  const request = previewRequest
  try {
    const blob = await aiVoice.preview(id, item.id)
    if (!pageActive || request !== previewRequest || selected.value !== id) return
    previewID.value = item.id
    previewURL.value = URL.createObjectURL(blob)
  } catch (error) {
    ElMessage.error(toAppError(error).message)
  }
}

async function approve() {
  const id = selected.value
  if (saving.value || !mayApprove.value || !startLocal.value) return
  const importedStart = batch.value?.starts_at
  const settings = { starts_at: importedStart && localStartTime(importedStart) === startLocal.value
    ? importedStart
    : `${startLocal.value}:00+08:00` }
  const timing = `计划从 ${startLocal.value.replace('T', ' ')}（北京时间）开始拨打。`
  try {
    await ElMessageBox.confirm(`确认这 ${reviewing.value} 条话术和音频已审核。${timing}`, '批准外呼批次', { type: 'warning' })
  } catch { return }
  await save(async () => { await aiVoice.approve(id, settings); await loadDetail(id) })
}

async function generate() {
  const id = selected.value
  if (saving.value || !mayGenerate.value) return
  await save(async () => {
    await aiVoice.generate(id)
    await loadDetail(id)
    ElMessage.success('已安排生成话术和音频')
  })
}

function canEditScript(row: VoiceRecipient) {
  return editable.value && (['draft', 'review'].includes(row.status) ||
    (row.status === 'failed' && ['generation_failed', 'synthesis_failed', 'script_rejected'].includes(row.reason || '')))
}

function openScriptEditor(row: VoiceRecipient) {
  scriptEditor.value = row
  scriptText.value = row.script_body || ''
  scriptEditorOpen.value = true
}

async function saveScript() {
  const id = selected.value
  const row = scriptEditor.value
  if (saving.value || !id || !row) return
  await save(async () => {
    await aiVoice.editScript(id, row.id, scriptText.value.trim())
    if (previewID.value === row.id) clearPreview()
    scriptEditorOpen.value = false
    await loadDetail(id)
    ElMessage.success('话术已更新，将重新生成音频')
  })
}

async function stop() {
  const id = selected.value
  if (!id || saving.value) return
  try {
    await ElMessageBox.confirm('停止批次后，队列中的号码将取消。已拨出的通话会正常结束。', '停止批次', { type: 'warning' })
  } catch { return }
  await save(async () => { await aiVoice.stop(id); await loadDetail(id) })
}

async function reject(item: VoiceRecipient) {
  const id = selected.value
  if (!id || saving.value) return
  await save(async () => {
    await aiVoice.reject(id, item.id)
    if (previewID.value === item.id) clearPreview()
    await loadDetail(id)
  })
}

async function createKey() {
  if (!integration.value.enterprise || saving.value) return
  try {
    await ElMessageBox.confirm('生成新密钥后，该企业原有的 AI 语音外呼密钥会失效。', '生成企业接入密钥', { type: 'warning' })
  } catch { return }
  await save(async () => {
    const { enterprise, organization, callback } = integration.value
    integrationKey.value = await aiVoice.configure(enterprise, organization, callback)
  })
}

async function save(action: () => Promise<void>) {
  saving.value = true
  try { await action() } catch (error) {
    ElMessage.error(toAppError(error).message)
  } finally {
    saving.value = false
  }
}

onMounted(async () => {
  await reloadPage()
  if (pageActive) interval = setInterval(() => void refresh(true), 5000)
})
onUnmounted(() => {
  pageActive = false
  clearPreview()
  if (interval !== undefined) clearInterval(interval)
})
</script>

<template>
  <div class="ai-voice-page">
    <PageHeader :title="t('nav.aiVoice')" subtitle="创建外呼批次、审核播报话术并安排拨打。">
      <template #actions>
        <el-button @click="integrationOpen = true">企业接入</el-button>
        <el-button type="primary" @click="createOpen = true">新建外呼批次</el-button>
      </template>
    </PageHeader>

    <el-alert v-if="errorText" type="error" :title="errorText" show-icon :closable="false" />
    <el-alert v-if="available === false" type="warning" title="DeepSeek 尚未配置，已提交的批次等待生成。" :closable="false" />

    <section class="batch-picker">
      <el-select :model-value="selected" filterable placeholder="选择外呼日期" @change="selectBatch">
        <el-option v-for="row in batches" :key="row.id" :value="row.id"
          :label="batchLabel(row)" />
      </el-select>
      <el-button :loading="loading" @click="reloadPage()">刷新</el-button>
    </section>

    <el-empty v-if="available !== undefined && !batches.length && !loading && !listError" description="创建或导入的批次会显示在这里。" />
    <p v-if="selected && !batch && !detailError" role="status">正在读取批次明细…</p>
    <section v-if="batch" class="batch-details">
      <div class="batch-heading">
        <div>
          <h2>{{ batchDate(batch) }}</h2>
          <p v-if="batch.title">{{ batch.title }}</p>
          <p>{{ batch.organization }} · 归属用户 {{ batch.username || '未指定' }} · {{ billingDateTime(batch.created_at) }} · {{ items.length }} 条</p>
        </div>
        <div class="batch-actions">
          <el-button v-if="mayGenerate" type="primary" plain :loading="saving" @click="generate">提前生成话术和音频</el-button>
          <el-button v-if="!batch.stopped_at && items.some(item => ['draft','preparing','generating','review','queued','dialing'].includes(item.status))"
            type="danger" plain :loading="saving" @click="stop">停止批次</el-button>
        </div>
      </div>
      <el-form v-if="editable" class="schedule" label-position="top">
        <el-form-item label="开始时间（北京时间）" required>
          <el-date-picker v-model="startLocal" type="datetime" format="YYYY-MM-DD HH:mm" value-format="YYYY-MM-DDTHH:mm"
            placeholder="选择外呼开始时间" />
        </el-form-item>
        <el-button type="primary" :disabled="!mayApprove || !startLocal" :loading="saving" @click="approve">
          批准并安排拨打
        </el-button>
      </el-form>
      <p v-else-if="batch.approved_at">
        <template v-if="batch.starts_at">计划开始 {{ billingDateTime(batch.starts_at) }}（北京时间） · </template>
        {{ batch.stopped_at ? '已停止' : '已批准' }}
      </p>
      <div class="table-scroll">
        <el-table :data="items" row-key="id">
          <el-table-column label="客户编号" prop="external_id" min-width="135" />
          <el-table-column label="手机号" prop="masked_phone" width="105" />
          <el-table-column label="状态" width="155">
            <template #default="{ row }">
              <strong>{{ stateNames[row.status] || row.status }}</strong>
              <small v-if="row.reason">{{ reasons[row.reason] || row.reason }}</small>
            </template>
          </el-table-column>
          <el-table-column label="话术" min-width="300">
            <template #default="{ row }">
              <small v-if="row.course_name && row.class_starts_at">
                {{ row.course_name }} · {{ billingDateTime(row.class_starts_at) }}（北京时间）
              </small>
              <span>{{ row.script || '—' }}</span>
              <audio v-if="previewID === row.id && previewURL" :src="previewURL" controls preload="metadata" />
            </template>
          </el-table-column>
          <el-table-column label="操作" min-width="170">
            <template #default="{ row }">
              <el-button v-if="['review','queued'].includes(row.status)" link @click="preview(row)">试听</el-button>
              <el-button v-if="canEditScript(row)" link type="primary" :disabled="saving" @click="openScriptEditor(row)">修改话术</el-button>
              <el-button v-if="editable && row.status === 'review'" link type="danger" :disabled="saving" @click="reject(row)">排除</el-button>
              <span v-if="row.attempts > 0">{{ row.attempts }} 次</span>
            </template>
          </el-table-column>
        </el-table>
      </div>
    </section>

    <AIVoiceBatchDialog v-model="createOpen" :enterprises="enterprises" @created="onBatchCreated" />

    <el-dialog v-model="scriptEditorOpen" title="修改播报话术" width="min(560px, 94vw)">
      <el-form label-position="top" @submit.prevent="saveScript">
        <el-form-item label="播报正文">
          <el-input v-model="scriptText" type="textarea" :rows="5" maxlength="180" show-word-limit :disabled="saving" />
        </el-form-item>
      </el-form>
      <p>机构名称、自动语音提示和官方回拨号码会自动加入播报。</p>
      <template #footer>
        <el-button :disabled="saving" @click="scriptEditorOpen = false">取消</el-button>
        <el-button type="primary" :loading="saving" :disabled="!scriptText.trim()" @click="saveScript">保存并重新生成音频</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="integrationOpen" title="企业接入" width="min(520px, 94vw)" @closed="integrationKey = ''">
      <p>批量导入接口 <code>POST /api/integrations/ai-voice/batches</code></p>
      <p>用 <code>batch_date</code> 指定外呼日期，格式为 <code>YYYY-MM-DD</code>。</p>
      <p>提交 <code>user_id</code> 可将批次关联到该企业的用户。</p>
      <p>上课提醒的收件人使用 <code>scene: class_reminder</code>，并填写 <code>course_name</code> 和带时区的 <code>class_starts_at</code>。</p>
      <el-form label-position="top">
        <el-form-item label="企业">
          <el-select v-model="integration.enterprise" placeholder="选择企业">
            <el-option v-for="row in enterprises" :key="row.id" :value="row.id" :label="row.name" />
          </el-select>
        </el-form-item>
        <el-form-item label="播报的机构名称"><el-input v-model="integration.organization" maxlength="60" /></el-form-item>
        <el-form-item label="官方回拨号码"><el-input v-model="integration.callback" placeholder="+ 国际区号和号码" /></el-form-item>
      </el-form>
      <el-form-item v-if="integrationKey" label="接入密钥（仅显示一次）"><el-input :model-value="integrationKey" readonly /></el-form-item>
      <template #footer>
        <el-button @click="integrationOpen = false">关闭</el-button>
        <el-button type="primary" :loading="saving" :disabled="!integration.enterprise || !integration.organization || !integration.callback" @click="createKey">生成密钥</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.ai-voice-page { max-width: 1440px; margin-inline: auto; padding: 20px 2px; }
.batch-picker { display: flex; align-items: center; gap: 12px; margin-block: 16px; }
.batch-picker .el-select { width: min(420px, 100%); }
.batch-details { border: 1px solid var(--ui-border); border-radius: var(--ui-radius-lg); padding: 16px; }
.batch-heading { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
.batch-actions { display: flex; gap: 8px; flex-wrap: wrap; }
.batch-actions .el-button + .el-button { margin-left: 0; }
h2 { margin: 0; font-size: 18px; }
p, small { color: var(--ui-text-muted); }
small, audio { display: block; }
audio { margin-block: 8px; max-width: 100%; }
.schedule { display: flex; align-items: end; flex-wrap: wrap; gap: 12px; margin: 14px 0; }
.schedule .el-form-item { margin: 0; }
.table-scroll { overflow: auto; }
.table-scroll .el-table { min-width: 790px; }
@media (max-width: 620px) {
  .batch-details { padding: 12px; }
  .schedule { align-items: start; }
  .schedule > * { flex-basis: 100%; }
}
</style>
