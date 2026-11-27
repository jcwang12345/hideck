<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ElMessage } from 'element-plus'
import PageHeader from '../components/PageHeader.vue'
import RefreshButton from '../components/RefreshButton.vue'
import { api } from '../stores/auth'
import { toAppError } from '../services/http'
import { displayDate } from '../utils/resourcePresentation'

type AndroidRelease = {
  id: string
  version_name: string
  version_code: number
  size: number
  sha256: string
  notes: string
  published_at: string
  download_url: string
}

const release = ref<AndroidRelease | null>(null)
const loading = ref(false)
const publishing = ref(false)
const progress = ref<number>()
const error = ref('')
const file = ref<File | null>(null)
const input = ref<HTMLInputElement>()
const notes = ref('')
const maxSize = 200 * 1024 * 1024
const sizeLabel = computed(() => release.value ? (release.value.size / 1024 / 1024).toFixed(1) + ' MB' : '')

async function load() {
  if (loading.value || publishing.value) return
  loading.value = true
  error.value = ''
  try {
    const { data } = await api.get<{ release: AndroidRelease | null }>('/app-releases/android/latest')
    release.value = data.release
  } catch (cause) {
    error.value = toAppError(cause).message
  } finally {
    loading.value = false
  }
}

function chooseFile(event: Event) {
  error.value = ''
  const field = event.target as HTMLInputElement
  const selected = field.files?.[0]
  file.value = null
  if (!selected) return
  if (!selected.name.toLowerCase().endsWith('.apk') || selected.size > maxSize || selected.size === 0) {
    field.value = ''
    error.value = '请选择 200 MB 以内的完整 APK'
    return
  }
  file.value = selected
}

async function publish() {
  if (!file.value || publishing.value || loading.value) return
  publishing.value = true
  progress.value = 0
  error.value = ''
  try {
    const { data } = await api.put<{ release: AndroidRelease }>('/admin/app-releases/android', file.value, {
      params: { notes: notes.value.trim() },
      headers: { 'Content-Type': 'application/vnd.android.package-archive' },
      timeout: 600000,
      onUploadProgress: ({ loaded, total }) => {
        if (total) progress.value = Math.min(100, Math.round(loaded / total * 100))
      }
    })
    release.value = data.release
    file.value = null
    if (input.value) input.value.value = ''
    notes.value = ''
    ElMessage.success('Android 版本已发布')
  } catch (cause) {
    error.value = toAppError(cause).message
  } finally {
    publishing.value = false
  }
}

onMounted(load)
</script>

<template>
  <main class="app-page app-releases">
    <PageHeader title="App 管理" subtitle="发布 sky-card 的 Android 安装包。App 启动时会检查这里的最新版本。">
      <template #actions><RefreshButton :loading="loading" :disabled="publishing" @click="load" /></template>
    </PageHeader>

    <div class="release-grid">
      <section class="ui-card release-panel">
        <h2>sky-card 最新版本</h2>
        <p v-if="loading && !release" role="status">正在读取版本…</p>
        <p v-else-if="!release">暂无已发布版本。</p>
        <template v-else>
          <div class="release-version"><strong>{{ release.version_name }}</strong><span>构建 {{ release.version_code }}</span></div>
          <p>{{ sizeLabel }} · {{ displayDate(release.published_at) }} 发布</p>
          <p v-if="release.notes" class="release-notes">{{ release.notes }}</p>
          <a class="el-button el-button--primary download-link" :href="release.download_url" download>下载 sky-card APK</a>
          <details class="checksum">
            <summary>文件校验值（SHA-256）</summary>
            <code>{{ release.sha256 }}</code>
          </details>
        </template>
      </section>

      <section class="ui-card release-panel">
        <h2>发布新版本</h2>
        <form class="release-form" @submit.prevent="publish">
          <label for="app-release-apk">Android 安装包</label>
          <input id="app-release-apk" ref="input" type="file" accept=".apk,application/vnd.android.package-archive" :disabled="publishing" @change="chooseFile" />
          <p>从 APK 自动读取版本。请使用同一签名密钥，并递增 Android 版本号。</p>
          <label for="app-release-notes">更新说明（可选）</label>
          <el-input id="app-release-notes" v-model="notes" type="textarea" :rows="4" maxlength="500" show-word-limit :disabled="publishing" />
          <el-progress v-if="publishing" :percentage="progress ?? 0" :format="(n) => n === 100 ? '正在校验' : n + '%'" />
          <p v-if="error" role="alert" class="release-error">{{ error }}</p>
          <el-button type="primary" native-type="submit" :disabled="!file || loading" :loading="publishing">上传并发布</el-button>
        </form>
      </section>
    </div>
  </main>
</template>

<style scoped>
.app-releases { max-width: 1200px; margin: 0 auto; }
.release-grid { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); gap: 16px; }
.release-panel { padding: 20px; }
.release-panel h2 { margin: 0 0 18px; font-size: 17px; color: var(--ui-text); }
.release-panel p { color: var(--ui-text-muted); margin: 8px 0; font-size: 13px; }
.release-version { display: flex; align-items: baseline; gap: 12px; }
.release-version strong { color: var(--ui-text); font-size: 32px; overflow-wrap: anywhere; }
.release-version span, .checksum { color: var(--ui-text-muted); font-size: 13px; }
.release-notes { white-space: pre-wrap; overflow-wrap: anywhere; }
.download-link { margin: 12px 0; }
.checksum code { display: block; margin-top: 8px; overflow-wrap: anywhere; }
.release-form { display: grid; gap: 10px; }
.release-form label { font-size: 13px; font-weight: 600; color: var(--ui-text); }
.release-form input { max-width: 100%; }
.release-form p { margin: 0 0 6px; }
.release-form .el-button { justify-self: start; }
.release-form .release-error { color: var(--ui-danger); }
@media (max-width: 720px) {
  .release-grid { grid-template-columns: minmax(0, 1fr); }
  .download-link, .release-form .el-button { min-height: 44px; }
}
</style>
