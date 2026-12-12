<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { ArrowDownload24Regular } from '@vicons/fluent'
import QrcodeVue from 'qrcode.vue'
import { t } from '../i18n'

const root = ref<HTMLElement | null>(null)
const button = ref<HTMLButtonElement | null>(null)
const downloadUrl = ref('')
const downloadPageUrl = new URL('./download.html', document.baseURI).href
const visible = ref(false)

function handlePointer(event: PointerEvent, show: boolean) {
  if (event.pointerType === 'mouse') visible.value = show
}

function closeOnOutsideClick(event: PointerEvent) {
  if (event.target instanceof Node && !root.value?.contains(event.target)) {
    visible.value = false
  }
}

function closeOnEscape(event: KeyboardEvent) {
  if (event.key !== 'Escape' || !visible.value) return
  if (root.value?.contains(document.activeElement)) button.value?.focus()
  visible.value = false
}

onMounted(async () => {
  document.addEventListener('pointerdown', closeOnOutsideClick)
  document.addEventListener('keydown', closeOnEscape)
  try {
    const response = await fetch('/api/app-releases/android/latest', { cache: 'no-store' })
    if (!response.ok) return
    const { release } = await response.json()
    if (typeof release?.download_url !== 'string' || !release.download_url) return
    const url = new URL(release.download_url, window.location.origin)
    if (url.protocol === 'https:' || url.origin === window.location.origin) {
      downloadUrl.value = url.href
    }
  } catch {
    // The login form remains available if the release lookup fails.
  }
})

onBeforeUnmount(() => {
  document.removeEventListener('pointerdown', closeOnOutsideClick)
  document.removeEventListener('keydown', closeOnEscape)
})
</script>

<template>
  <div
    v-if="downloadUrl"
    ref="root"
    class="app-download"
    @pointerenter="handlePointer($event, true)"
    @pointerleave="handlePointer($event, false)"
  >
    <button
      ref="button"
      type="button"
      :aria-expanded="visible"
      aria-controls="login-app-download-panel"
      @click="visible = true"
    >
      <ArrowDownload24Regular aria-hidden="true" />
      {{ t('login.downloadApp') }}
    </button>
    <div v-show="visible" id="login-app-download-panel" class="app-download-panel">
      <div class="app-download-card">
        <QrcodeVue :value="downloadPageUrl" :size="180" :margin="4" level="M" aria-hidden="true" />
        <strong>{{ t('login.scanToDownload') }}</strong>
        <a :href="downloadUrl" download>{{ t('login.downloadApk') }}</a>
      </div>
    </div>
  </div>
</template>

<style scoped>
.app-download {
  position: fixed;
  z-index: 5;
  right: max(16px, env(safe-area-inset-right));
  bottom: max(16px, env(safe-area-inset-bottom));
}

.app-download button {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 9px 12px;
  border: 1px solid #d5e1ee;
  border-radius: 8px;
  background: #fff;
  color: #123957;
  font-size: 13px;
  font-weight: 600;
  cursor: pointer;
}

.app-download button svg { width: 18px; height: 18px; }
.app-download button:hover { background: #eef6ff; }
.app-download button:focus-visible { outline: 2px solid #1268d9; outline-offset: 2px; }

.app-download-panel { position: absolute; right: 0; bottom: 100%; padding-bottom: 8px; }
.app-download-card {
  display: grid;
  gap: 6px;
  justify-items: center;
  width: 206px;
  padding: 10px 12px 14px;
  border: 1px solid #d5e1ee;
  border-radius: 12px;
  background: #fff;
  box-shadow: 0 10px 32px rgb(19 55 92 / 16%);
  color: #123957;
  font-size: 13px;
  white-space: nowrap;
}

.app-download-card a { color: #1268d9; text-decoration: underline; }
</style>
