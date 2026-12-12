<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { locale, t } from '../i18n'
import { loadTurnstile } from '../utils/turnstile'

const props = defineProps<{ siteKey: string }>()
const token = defineModel<string>({ required: true })
const container = ref<HTMLElement>()
const loading = ref(true)
const failed = ref(false)
let turnstile: Awaited<ReturnType<typeof loadTurnstile>> | undefined
let widget: string | undefined
let disposed = false

function clearToken() {
  token.value = ''
}

function markFailed() {
  clearToken()
  failed.value = true
}

async function render() {
  loading.value = true
  failed.value = false
  try {
    turnstile = await loadTurnstile()
    if (disposed || !container.value) return
    widget = turnstile.render(container.value, {
      sitekey: props.siteKey,
      action: 'login',
      appearance: 'always',
      theme: 'auto',
      size: container.value.clientWidth < 300 ? 'compact' : 'normal',
      language: locale.value,
      retry: 'never',
      'refresh-expired': 'auto',
      'response-field': false,
      callback(value) {
        failed.value = false
        token.value = value
      },
      'expired-callback': clearToken,
      'error-callback': markFailed,
      'timeout-callback': markFailed
    })
  } catch {
    if (!disposed) markFailed()
  } finally {
    if (!disposed) loading.value = false
  }
}

function reset() {
  clearToken()
  failed.value = false
  if (widget === undefined) {
    void render()
    return
  }
  turnstile?.reset(widget)
}

onMounted(render)
onBeforeUnmount(() => {
  disposed = true
  if (widget !== undefined) turnstile?.remove(widget)
})

defineExpose({ reset })
</script>

<template>
  <div class="login-turnstile">
    <div ref="container" />
    <p v-if="loading" role="status">{{ t('login.turnstileLoading') }}</p>
    <div v-else-if="failed" class="turnstile-error" role="alert">
      <span>{{ t('login.turnstileLoadFailed') }}</span>
      <button type="button" @click="reset">{{ t('login.turnstileRetry') }}</button>
    </div>
  </div>
</template>

<style scoped>
.login-turnstile { max-width: 300px; margin-top: 6px; }
.login-turnstile p { margin: 0; color: var(--ui-text-muted); font-size: 13px; }
.turnstile-error { color: var(--ui-text-muted); font-size: 13px; }
.turnstile-error button { color: var(--ui-primary); text-decoration: underline; margin-inline-start: 6px; }
</style>
