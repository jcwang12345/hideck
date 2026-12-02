<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { systemService, type OutboundCallLimitSettings } from '../../services/system'
import { t } from '../../i18n'

const saved = ref<OutboundCallLimitSettings>()
const perDay = ref<number>()
const saving = ref(false)
const canSave = computed(() => {
  const value = perDay.value
  return saved.value != null && value != null && Number.isInteger(value) &&
    value >= 1 && value <= 100000 && value !== saved.value.per_day && !saving.value
})

onMounted(async () => {
  const result = await systemService.getOutboundCallLimit()
  if (!result.ok) {
    ElMessage.error(result.error.message || t('settings.outboundCallLimit.loadError'))
    return
  }
  saved.value = result.data
  perDay.value = result.data.per_day || undefined
})

async function save() {
  const value = perDay.value
  if (!canSave.value || value == null) return
  saving.value = true
  const result = await systemService.saveOutboundCallLimit(value)
  saving.value = false
  if (!result.ok) {
    ElMessage.error(result.error.message || t('settings.outboundCallLimit.saveError'))
    return
  }
  saved.value = result.data
  perDay.value = result.data.per_day
  ElMessage.success(t('settings.outboundCallLimit.saved'))
}
</script>

<template>
  <form class="flex flex-col gap-3 border-t border-[var(--ui-border)] pt-4 sm:flex-row sm:items-center sm:justify-between sm:gap-4" @submit.prevent="save">
    <div class="min-w-0">
      <label for="outbound-call-limit" class="text-sm font-bold text-[var(--ui-text)]">
        {{ t('settings.outboundCallLimit.label') }}
      </label>
      <p v-if="saved" class="text-xs text-[var(--ui-muted)]">
        {{ t('settings.outboundCallLimit.hint', { timezone: saved.timezone }) }}
      </p>
    </div>
    <div class="flex flex-wrap items-center gap-2 sm:shrink-0">
      <el-input-number
        id="outbound-call-limit"
        v-model="perDay"
        :min="1"
        :max="100000"
        :value-on-clear="null"
        :placeholder="saved?.per_day === 0 ? t('settings.outboundCallLimit.unset') : ''"
        :disabled="!saved || saving"
      />
      <el-button type="primary" native-type="submit" :loading="saving" :disabled="!canSave">
        {{ t('settings.outboundCallLimit.save') }}
      </el-button>
    </div>
  </form>
</template>
