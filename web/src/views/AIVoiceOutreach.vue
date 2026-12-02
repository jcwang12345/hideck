<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import PageHeader from '../components/PageHeader.vue'
import { aiVoice, type VoiceBatch, type VoiceRecipient, type VoiceSchedule } from '../services/ai-voice'
import { adminResourcesService } from '../services/admin-resources'
import { billingDateTime } from '../services/billing'
import { enterpriseService, type Enterprise } from '../services/enterprises'
import { toAppError } from '../services/http'
import type { NumberPoolResource } from '../types/admin-resources'

const batches = ref<VoiceBatch[]>([])
const enterprises = ref<Enterprise[]>([])
const pools = ref<NumberPoolResource[]>([])
const selected = ref('')
const detail = ref<{ batch: VoiceBatch; items: VoiceRecipient[] }>()
const available = ref(false)
const loading = ref(false)
const saving = ref(false)
const errorText = ref('')
const integrationOpen = ref(false)
const integrationKey = ref('')
const integration = ref({ enterprise: '', organization: '', callback: '' })
const previewURL = ref('')
const previewID = ref('')
const schedule = ref<VoiceSchedule>({
  pool_id: '', time_zone: 'Asia/Shanghai', from: '09:00', until: '18:00', retry_limit: 0, parallelism: 1
})
const items = computed(() => detail.value?.items || [])
const reviewing = computed(() => items.value.filter(row => row.status === 'review').length)
const preparing = computed(() => items.value.some(row => row.status === 'preparing' || row.status === 'generating'))
const batch = computed(() => detail.value?.batch)
const mayApprove = computed(() => !batch.value?.approved_at && !batch.value?.stopped_at && reviewing.value > 0 && !preparing.value)
let interval: ReturnType<typeof setInterval> | undefined
let detailRequest = 0
let previewRequest = 0
let pageActive = true

const stateNames: Record<string, string> = {
  preparing: '待生成', generating: '生成和质检中', review: '待审核', queued: '待拨打', dialing: '拨打或播报中',
  played: '已播完', failed: '未完成', stopped: '已停呼', canceled: '已取消'
}
const reasons: Record<string, string> = {
  generation_failed: '话术生成失败', script_rejected: '话术未通过 AI 质检', synthesis_failed: '音频合成失败',
  playback_failed: '播报失败', hung_up_during_playback: '接通后提前挂断', busy: '忙线', declined: '拒接',
  no_answer: '未接', line_wait: '等待可用线路或拨打时段', dial_failed: '拨号失败', opted_out: '客户要求停呼',
  batch_stopped: '批次已停止', review_rejected: '审核已排除', interrupted_review: '任务中断，需核对通话记录'
}

async function refresh(silent = false) {
  if (loading.value) return
  loading.value = true
  if (!silent) errorText.value = ''
  try {
    const result = await aiVoice.list()
    batches.value = result.batches || []
    available.value = result.ai_available
    if (selected.value) await loadDetail(selected.value)
  } catch (error) {
    if (!silent) errorText.value = toAppError(error).message
  } finally {
    loading.value = false
  }
}

async function loadDetail(id: string) {
  const request = ++detailRequest
  try {
    const data = await aiVoice.get(id)
    if (pageActive && request === detailRequest && selected.value === id) detail.value = data
  } catch (error) {
    if (pageActive && request === detailRequest) errorText.value = toAppError(error).message
  }
}

function selectBatch(id: string) {
  clearPreview()
  detail.value = undefined
  selected.value = id
  void loadDetail(id)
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
  if (saving.value || !mayApprove.value || !schedule.value.pool_id) return
  const settings = { ...schedule.value }
  try {
    await ElMessageBox.confirm(`确认这 ${reviewing.value} 条话术和音频已审核。任务将根据所选时段自动拨打。`, '批准外呼批次', { type: 'warning' })
  } catch { return }
  await save(async () => { await aiVoice.approve(id, settings); await loadDetail(id) })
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
  await Promise.all([
    refresh(),
    enterpriseService.list().then(data => { enterprises.value = data }),
    adminResourcesService.numberPools().then(data => { pools.value = data.filter(pool => pool.enabled && pool.member_count) })
  ]).catch(error => { errorText.value = toAppError(error).message })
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
    <PageHeader title="AI 语音外呼" subtitle="审核第三方导入的批次，安排拨打并查看实际播报结果。">
      <template #actions>
        <el-button @click="$router.push('/automatic-tasks')">返回自动任务</el-button>
        <el-button type="primary" @click="integrationOpen = true">企业接入</el-button>
      </template>
    </PageHeader>

    <el-alert v-if="errorText" type="error" :title="errorText" show-icon :closable="false" />
    <el-alert v-if="!available && !loading" type="warning" title="DeepSeek 尚未配置，已导入的批次等待生成。" :closable="false" />

    <section class="batch-picker">
      <el-select :model-value="selected" filterable placeholder="选择外呼批次" @change="selectBatch">
        <el-option v-for="row in batches" :key="row.id" :value="row.id" :label="`${row.external_id} · ${row.organization}`" />
      </el-select>
      <el-button :loading="loading" @click="refresh()">刷新</el-button>
    </section>

    <el-empty v-if="!batches.length && !loading" description="第三方提交批次后会显示在这里。" />
    <section v-if="batch" class="batch-details">
      <div class="batch-heading">
        <div>
          <h2>{{ batch.external_id }}</h2>
          <p>{{ batch.organization }} · {{ billingDateTime(batch.created_at) }} · {{ items.length }} 条</p>
        </div>
        <el-button v-if="!batch.stopped_at && items.some(item => ['preparing','generating','review','queued','dialing'].includes(item.status))"
          type="danger" plain :loading="saving" @click="stop">停止批次</el-button>
      </div>
      <el-form v-if="mayApprove" class="schedule" label-position="top" :model="schedule">
        <el-form-item label="号码池">
          <el-select v-model="schedule.pool_id" filterable placeholder="请选择">
            <el-option v-for="pool in pools" :key="pool.id" :label="pool.name || pool.id || ''" :value="pool.id || ''" />
          </el-select>
        </el-form-item>
        <el-form-item label="拨打时区"><el-input v-model="schedule.time_zone" placeholder="Asia/Shanghai" /></el-form-item>
        <el-form-item label="允许拨打时段">
          <div class="time-range">
            <el-input v-model="schedule.from" aria-label="开始时间" type="time" />
            <span>至</span>
            <el-input v-model="schedule.until" aria-label="结束时间" type="time" />
          </div>
        </el-form-item>
        <el-form-item label="并发"><el-input-number v-model="schedule.parallelism" :min="1" :max="2" /></el-form-item>
        <el-form-item label="未接或忙线重试"><el-input-number v-model="schedule.retry_limit" :min="0" :max="1" /></el-form-item>
        <el-button type="primary" :disabled="!schedule.pool_id" :loading="saving" @click="approve">批准并安排 {{ reviewing }} 条外呼</el-button>
      </el-form>
      <p v-else-if="batch.approved_at">{{ batch.time_zone }} {{ batch.from }}–{{ batch.until }} · {{ batch.stopped_at ? '已停止' : '已批准' }}</p>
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
              <span>{{ row.script || '—' }}</span>
              <audio v-if="previewID === row.id && previewURL" :src="previewURL" controls preload="metadata" />
            </template>
          </el-table-column>
          <el-table-column label="操作" width="130">
            <template #default="{ row }">
              <el-button v-if="['review','queued'].includes(row.status)" link @click="preview(row)">试听</el-button>
              <el-button v-if="row.status === 'review'" link type="danger" :disabled="saving" @click="reject(row)">排除</el-button>
              <span v-if="row.attempts > 0">{{ row.attempts }} 次</span>
            </template>
          </el-table-column>
        </el-table>
      </div>
    </section>

    <el-dialog v-model="integrationOpen" title="企业接入" width="min(520px, 94vw)" @closed="integrationKey = ''">
      <p>批量导入接口 <code>POST /api/integrations/ai-voice/batches</code></p>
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
h2 { margin: 0; font-size: 18px; }
p, small { color: var(--ui-text-muted); }
small, audio { display: block; }
audio { margin-block: 8px; max-width: 100%; }
.schedule { display: flex; align-items: end; flex-wrap: wrap; gap: 12px; margin: 14px 0; }
.schedule .el-form-item { margin: 0; }
.schedule .el-select, .schedule .el-input { min-width: 126px; }
.time-range { display: flex; gap: 6px; align-items: center; }
.time-range .el-input { min-width: 96px; }
.table-scroll { overflow: auto; }
.table-scroll .el-table { min-width: 790px; }
@media (max-width: 620px) {
  .batch-details { padding: 12px; }
  .schedule { align-items: start; }
  .schedule > * { flex-basis: 100%; }
}
</style>
