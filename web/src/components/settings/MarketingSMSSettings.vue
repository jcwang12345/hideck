<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { systemService } from '../../services/system'
import { suggestUsRecipientTimezone } from '../../utils/usRecipientTimezone'

const initial = ref<{ start: string; end: string }>()
const start = ref('')
const end = ref('')
const saving = ref(false)
const validWindow = computed(() => start.value >= '08:00' && end.value <= '21:00' && start.value < end.value)
const recipient = reactive({
  phone: '', user_id: '', region: '', timezone: '', region_start: '08:00', region_end: '21:00', consent_ref: ''
})
const savingRecipient = ref(false)
const timezoneSuggestion = computed(() => suggestUsRecipientTimezone(recipient.phone))
const areaStateMismatch = computed(() => {
  const state = recipient.region.trim().toUpperCase()
  const assignedState = timezoneSuggestion.value?.state
  return Boolean(assignedState && /^[A-Z]{2}$/.test(state) && assignedState !== state)
})
const autoTimezone = computed(() => areaStateMismatch.value ? '' : timezoneSuggestion.value?.recommendedTimezone ?? '')
const timezoneHint = computed(() => {
  const suggestion = timezoneSuggestion.value
  if (!suggestion) return '输入完整的美国号码后，系统会推荐时区。'
  if (areaStateMismatch.value) return `区号登记州为 ${suggestion.state}，与填写的州不同，请填写收件人实际时区。`
  if (!suggestion.timezones.length) return '该区号无可靠推荐，请填写收件人实际时区。'
  if (autoTimezone.value) return `已按区号 ${suggestion.areaCode} 推荐。若收件人所在地不同，可直接修改。`
  return `区号 ${suggestion.areaCode} 涉及多个时区，请选择或填写收件人实际时区。`
})

watch([() => timezoneSuggestion.value?.phone, autoTimezone], ([phone, suggested], [previousPhone, previousSuggestion]) => {
  if (phone !== previousPhone || !recipient.timezone || recipient.timezone === previousSuggestion) {
    recipient.timezone = suggested
  }
})

onMounted(async () => {
  const result = await systemService.getMarketingSMSWindow()
  if (!result.ok) {
    ElMessage.error(result.error.message)
    return
  }
  initial.value = result.data
  start.value = result.data.start
  end.value = result.data.end
})

async function saveWindow() {
  if (!validWindow.value || saving.value) return
  saving.value = true
  try {
    const result = await systemService.saveMarketingSMSWindow(start.value, end.value)
    if (!result.ok) {
      ElMessage.error(result.error.message)
      return
    }
    initial.value = result.data
    ElMessage.success(`策略已生效，已更新 ${result.data.rescheduled} 条待发短信`)
  } finally {
    saving.value = false
  }
}

async function saveRecipient(optOut: boolean) {
  if (!recipient.phone.trim() || savingRecipient.value) return
  savingRecipient.value = true
  try {
    const result = await systemService.saveMarketingSMSRecipient({ ...recipient, opt_out: optOut })
    if (!result.ok) {
      ElMessage.error(result.error.message)
      return
    }
    ElMessage.success(optOut ? '已登记退订' : '已保存收件人规则')
  } finally {
    savingRecipient.value = false
  }
}
</script>

<template>
  <section class="space-y-4 border-b border-[var(--ui-border)] bg-[var(--ui-surface)] p-5 sm:p-6" aria-labelledby="marketing-sms-heading">
    <div>
      <h2 id="marketing-sms-heading" class="text-lg font-bold text-[var(--ui-text)]">短信发送策略</h2>
      <p class="text-xs text-[var(--ui-muted)]">营销短信按收件人当地时间和适用地区规则发送。结束时间起停止发送。</p>
    </div>
    <form class="flex flex-wrap items-end gap-3" @submit.prevent="saveWindow">
      <label class="grid gap-1 text-sm">允许发送起始时间
        <input v-model="start" class="rounded-md border border-[var(--ui-border)] bg-transparent px-2 py-1" type="time" min="08:00" max="20:59" required :disabled="!initial || saving">
      </label>
      <label class="grid gap-1 text-sm">允许发送结束时间
        <input v-model="end" class="rounded-md border border-[var(--ui-border)] bg-transparent px-2 py-1" type="time" min="08:01" max="21:00" required :disabled="!initial || saving">
      </label>
      <el-button type="primary" native-type="submit" :loading="saving" :disabled="!initial || !validWindow || (initial.start === start && initial.end === end)">
        保存
      </el-button>
      <p v-if="initial && !validWindow" class="self-center text-xs text-red-600">请输入 08:00–21:00 内的有效时段。</p>
    </form>
    <details class="rounded-md border border-[var(--ui-border)] p-3">
      <summary class="cursor-pointer text-sm font-medium">登记营销收件人或退订</summary>
      <form class="mt-3 grid max-w-2xl grid-cols-1 gap-3 sm:grid-cols-2" @submit.prevent="saveRecipient(false)">
        <label class="grid gap-1 text-sm">收件号码 <el-input v-model="recipient.phone" placeholder="+12025550100" /></label>
        <label class="grid gap-1 text-sm">发送用户 ID <el-input v-model="recipient.user_id" placeholder="留空时使用当前管理账号的发送范围" /></label>
        <label class="grid gap-1 text-sm">收件人州代码 <el-input v-model="recipient.region" maxlength="2" placeholder="例如 NY" /></label>
        <div class="grid gap-1 text-sm">
          <label for="marketing-recipient-timezone">收件人实际时区</label>
          <el-input id="marketing-recipient-timezone" v-model="recipient.timezone" placeholder="例如 America/New_York" aria-describedby="marketing-recipient-timezone-hint" />
          <p id="marketing-recipient-timezone-hint" class="text-xs text-[var(--ui-muted)]" aria-live="polite">{{ timezoneHint }}</p>
          <div v-if="!areaStateMismatch && (timezoneSuggestion?.timezones.length ?? 0) > 1" class="flex flex-wrap gap-1">
            <button
              v-for="zone in timezoneSuggestion?.timezones"
              :key="zone"
              type="button"
              :aria-pressed="recipient.timezone === zone"
              class="rounded border border-[var(--ui-border)] px-2 py-1 text-left text-xs aria-pressed:bg-[var(--ui-selected)]"
              @click="recipient.timezone = zone"
            >
              {{ zone }}
            </button>
          </div>
        </div>
        <label class="grid gap-1 text-sm">地区允许开始 <input v-model="recipient.region_start" class="rounded-md border border-[var(--ui-border)] bg-transparent px-2 py-1" type="time" required></label>
        <label class="grid gap-1 text-sm">地区允许结束 <input v-model="recipient.region_end" class="rounded-md border border-[var(--ui-border)] bg-transparent px-2 py-1" type="time" required></label>
        <label class="grid gap-1 text-sm sm:col-span-2">授权及名单核验记录编号 <el-input v-model="recipient.consent_ref" /></label>
        <div class="flex gap-2 sm:col-span-2">
          <el-button type="primary" native-type="submit" :loading="savingRecipient" :disabled="!recipient.phone || !recipient.region || !recipient.timezone || !recipient.consent_ref">保存规则</el-button>
          <el-button native-type="button" :disabled="!recipient.phone || savingRecipient" @click="saveRecipient(true)">登记退订</el-button>
        </div>
      </form>
    </details>
  </section>
</template>
