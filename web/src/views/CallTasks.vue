<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import PageHeader from '../components/PageHeader.vue'
import { billingToday } from '../services/billing'
import { callTasksService, enterpriseService, type CallTask } from '../services/enterprises'
import { toAppError } from '../services/http'
import { useAuthStore } from '../stores/auth'
import { displayDate } from '../utils/resourcePresentation'
import type { AuthUser } from '../types/admin-resources'

const auth = useAuthStore()
const date = ref(billingToday())
const user = ref('')
const status = ref('')
const people = ref<AuthUser[]>([])
const items = ref<CallTask[]>([])
const page = ref(0)
const more = ref(false)
const loading = ref(false)
const busy = ref(false)
const error = ref('')
const file = ref<File>()
const fileInput = ref<HTMLInputElement>()
const key = ref('')
let revision = 0

const sampleBody = JSON.stringify({ date: billingToday(), items: [{ external_id: 'task-001', phone: '+12025550123' }] }, null, 2)

async function load() {
  const request = ++revision
  loading.value = true
  error.value = ''
  try {
    const result = await callTasksService.list({ date: date.value, user_id: user.value, status: status.value, offset: page.value * 100 })
    if (request === revision) {
      items.value = result.items
      more.value = result.has_more
    }
  } catch (cause) {
    if (request === revision) error.value = toAppError(cause).message
  } finally {
    if (request === revision) loading.value = false
  }
}

async function importFile() {
  if (busy.value || !file.value) return
  busy.value = true
  try {
    const result = await callTasksService.importWorkbook(file.value, date.value, user.value)
    ElMessage.success(`已导入 ${result.created} 条，已有 ${result.existing} 条`)
    file.value = undefined
    if (fileInput.value) fileInput.value.value = ''
    page.value = 0
    await load()
  } catch (cause) {
    ElMessage.error(toAppError(cause).message)
  } finally {
    busy.value = false
  }
}

async function manageKey(rotate: boolean) {
  if (busy.value) return
  const target = user.value
  try {
    await ElMessageBox.confirm(rotate ? '生成新密钥将使此用户的旧导入密钥失效。' : '撤销后，第三方将无法继续使用此用户的导入密钥。', rotate ? '生成导入密钥' : '撤销导入密钥', { type: 'warning' })
  } catch {
    return
  }
  busy.value = true
  try {
    if (rotate) {
      const next = await callTasksService.rotateKey(target)
      if (target === user.value) key.value = next
    } else {
      await callTasksService.revokeKey(target)
      key.value = ''
      ElMessage.success('已撤销导入密钥')
    }
  } catch (cause) {
    ElMessage.error(toAppError(cause).message)
  } finally {
    busy.value = false
  }
}

onMounted(async () => {
  void load()
  if (auth.user?.enterprise_role !== 'admin') return
  try {
    people.value = (await enterpriseService.users()).filter(person => !person.disabled && person.id !== auth.user?.id)
  } catch (cause) {
    ElMessage.error(toAppError(cause).message)
  }
})
watch([date, user, status], () => { page.value = 0; items.value = []; void load() })
watch(user, () => { key.value = '' })

function setPage(index: number) {
  page.value = index
  void load()
}
</script>

<template>
  <main class="app-page">
    <PageHeader title="呼叫任务" subtitle="按日导入号码并查看呼叫进度。">
      <template #actions><el-button :loading="loading" @click="load">刷新</el-button></template>
    </PageHeader>
    <section class="ui-card panel" aria-label="查询和导入">
      <div class="controls">
        <label>任务日期 <input v-model="date" type="date" name="task-date" :disabled="busy"></label>
        <el-select v-if="auth.user?.enterprise_role === 'admin'" v-model="user" aria-label="分配给" :disabled="busy">
          <el-option label="本人" value="" />
          <el-option v-for="person in people" :key="person.id" :label="person.username" :value="person.id" />
        </el-select>
        <el-select v-model="status" aria-label="呼叫状态">
          <el-option label="全部状态" value="" />
          <el-option label="待呼叫" value="pending" />
          <el-option label="已呼叫" value="called" />
        </el-select>
      </div>
      <div class="controls import-controls">
        <label>Excel 文件 <input ref="fileInput" type="file" accept=".xlsx" :disabled="busy" @change="file = ($event.target as HTMLInputElement).files?.[0]"></label>
        <el-button type="primary" :disabled="!file || !date" :loading="busy" @click="importFile">导入 Excel</el-button>
      </div>
      <small>第一张工作表需要「标识」和「手机号」两列。单批最多 1000 条，手机号列建议设置为文本。</small>
    </section>
    <el-alert v-if="error" :title="error" type="error" :closable="false" />
    <section class="ui-card panel" aria-label="呼叫任务列表">
      <el-table :data="items" :empty-text="loading ? '正在加载' : '暂无任务'">
        <el-table-column prop="external_id" label="标识" min-width="110" />
        <el-table-column prop="phone" label="手机号" min-width="128" />
        <el-table-column label="状态" min-width="90">
          <template #default="{ row }"><el-tag :type="row.attempted_at ? 'success' : 'info'">{{ row.attempted_at ? '已呼叫' : '待呼叫' }}</el-tag></template>
        </el-table-column>
        <el-table-column label="首次呼叫时间" min-width="145">
          <template #default="{ row }">{{ row.attempted_at ? displayDate(row.attempted_at) : '—' }}</template>
        </el-table-column>
      </el-table>
      <div v-if="page || more" class="controls pagination">
        <el-button :disabled="!page || loading" @click="setPage(page - 1)">上一页</el-button>
        <span>第 {{ page + 1 }} 页</span>
        <el-button :disabled="!more || loading" @click="setPage(page + 1)">下一页</el-button>
      </div>
    </section>
    <details class="ui-card panel">
      <summary>第三方导入接口</summary>
      <p>密钥仅能给当前选择的用户导入任务。请在服务端保存密钥。</p>
      <div class="controls">
        <el-button :disabled="busy" @click="manageKey(true)">生成新密钥</el-button>
        <el-button :disabled="busy" @click="manageKey(false)">撤销密钥</el-button>
      </div>
      <label v-if="key" class="key">导入密钥仅展示一次 <input :value="key" readonly aria-label="导入密钥" @focus="($event.target as HTMLInputElement).select()"></label>
      <p><code>POST /api/integrations/call-tasks/import</code></p>
      <p><code>Authorization: Bearer &lt;导入密钥&gt;</code> · <code>Content-Type: application/json</code></p>
      <pre>{{ sampleBody }}</pre>
    </details>
  </main>
</template>

<style scoped>
.panel { padding: 16px; min-width: 0; margin-bottom: 12px; }
.controls { display: flex; gap: 12px; align-items: center; flex-wrap: wrap; }
.controls label { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
.controls input:not([type=file]), .key input { padding: 5px 8px; border: 1px solid var(--ui-border); border-radius: 6px; color: var(--ui-text); background: var(--ui-surface); }
.controls input[type=file] { max-width: 100%; }
.controls :deep(.el-select) { width: 150px; }
.import-controls { margin: 12px 0 6px; }
.pagination { justify-content: flex-end; margin-top: 12px; }
.key { display: grid; gap: 5px; width: min(100%, 460px); margin-top: 10px; }
summary { cursor: pointer; font-weight: 600; }
pre { overflow-x: auto; padding: 10px; background: var(--ui-surface-muted); }
</style>
