<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import PageHeader from '../components/PageHeader.vue'
import { enterpriseService, type Enterprise, type EnterpriseInvoice } from '../services/enterprises'
import { billingDateTime, billingToday, cny } from '../services/billing'
import { toAppError } from '../services/http'
import { useAuthStore } from '../stores/auth'
import { formatDuration } from '../utils/phone'
import type { AuthUser } from '../types/admin-resources'

const auth = useAuthStore()
const enterprises = ref<Enterprise[]>([])
const users = ref<AuthUser[]>([])
const invoices = ref<EnterpriseInvoice[]>([])
const month = ref(billingToday().slice(0, 7))
const user = ref('')
const editing = ref<Enterprise | null>(null)
const editingOpen = ref(false)
const saving = ref(false)
const name = ref('')
const error = ref('')
const loading = ref(false)
let revision = 0

const totals = computed(() => invoices.value.reduce(
  (total, row) => ({
    monthly: total.monthly + row.monthly_cents,
    usage: total.usage + row.usage_cents,
    count: total.count + row.calls,
    connected: total.connected + row.connected_seconds,
    amount: total.amount + row.total_cents
  }), { monthly: 0, usage: 0, count: 0, connected: 0, amount: 0 }
))

async function load() {
  const request = ++revision
  loading.value = true
  error.value = ''
  try {
    if (auth.isAdmin) {
      const rows = await enterpriseService.list()
      if (request === revision) enterprises.value = rows
    } else {
      const [people, rows] = await Promise.all([
        enterpriseService.users(), enterpriseService.invoices(month.value, user.value)
      ])
      if (request === revision) {
        users.value = people
        invoices.value = rows
      }
    }
  } catch (cause) {
    if (request === revision) error.value = toAppError(cause).message
  } finally {
    if (request === revision) loading.value = false
  }
}

function edit(row: Enterprise | null) {
  editing.value = row
  name.value = row?.name ?? ''
  editingOpen.value = true
}

async function save() {
  if (saving.value || !name.value.trim()) return
  saving.value = true
  try {
    await enterpriseService.save(name.value.trim(), editing.value?.id)
    editingOpen.value = false
    await load()
  } catch (cause) {
    ElMessage.error(toAppError(cause).message)
  } finally {
    saving.value = false
  }
}

async function remove(row: Enterprise) {
  try {
    await ElMessageBox.confirm(`确定删除「${row.name}」？`, '删除企业', { type: 'warning' })
  } catch {
    return
  }
  try {
    await enterpriseService.remove(row.id)
    await load()
  } catch (cause) {
    ElMessage.error(toAppError(cause).message)
  }
}

onMounted(load)
watch([month, user], () => { invoices.value = []; void load() })
</script>

<template>
  <main class="app-page">
    <PageHeader :title="auth.isAdmin ? '企业管理' : '企业账单'" :subtitle="auth.isAdmin ? '创建企业后，在用户管理中设置企业归属和角色。' : '按当前企业成员汇总每月账单。'">
      <template #actions>
        <el-button :loading="loading" @click="load">刷新</el-button>
        <el-button v-if="auth.isAdmin" type="primary" @click="edit(null)">新建企业</el-button>
      </template>
    </PageHeader>
    <el-alert v-if="error" :title="error" type="error" :closable="false" />
    <section v-if="auth.isAdmin" class="ui-card panel" aria-label="企业列表">
      <el-table :data="enterprises" empty-text="暂无企业">
        <el-table-column prop="name" label="企业名称" min-width="160" />
        <el-table-column label="操作" width="150">
          <template #default="{ row }">
            <el-button link type="primary" @click="edit(row)">编辑</el-button>
            <el-button link type="danger" @click="remove(row)">删除</el-button>
          </template>
        </el-table-column>
      </el-table>
    </section>
    <section v-else class="ui-card panel" aria-label="企业月度账单">
      <div class="filters">
        <label>账期 <input v-model="month" type="month" name="month"></label>
        <el-select v-model="user" aria-label="员工" placeholder="全部成员" clearable>
          <el-option v-for="person in users" :key="person.id" :label="person.username" :value="person.id" />
        </el-select>
      </div>
      <dl class="totals">
        <div><dt>月费</dt><dd>{{ cny(totals.monthly) }}</dd></div>
        <div><dt>通话费</dt><dd>{{ cny(totals.usage) }}</dd></div>
        <div><dt>计费通话</dt><dd>{{ totals.count }}</dd></div>
        <div><dt>接通时长合计</dt><dd>{{ formatDuration(totals.connected) }}</dd></div>
        <div><dt>合计</dt><dd>{{ cny(totals.amount) }}</dd></div>
      </dl>
      <el-table :data="invoices" :empty-text="loading ? '正在加载' : '该账期暂无账单'">
        <el-table-column type="expand">
          <template #default="{ row }">
            <section class="call-times" aria-label="通话明细">
              <el-table :data="row.call_times ?? []" size="small" empty-text="该成员暂无通话明细">
                <el-table-column label="开始时间（北京时间）" min-width="169">
                  <template #default="{ row: call }">{{ billingDateTime(call.started_at) }}</template>
                </el-table-column>
                <el-table-column label="接通时长" min-width="96">
                  <template #default="{ row: call }">{{ formatDuration(call.connected_seconds) }}</template>
                </el-table-column>
              </el-table>
            </section>
          </template>
        </el-table-column>
        <el-table-column prop="username" label="成员" min-width="100" />
        <el-table-column label="月费" min-width="90"><template #default="{ row }">{{ cny(row.monthly_cents) }}</template></el-table-column>
        <el-table-column label="通话费" min-width="90"><template #default="{ row }">{{ cny(row.usage_cents) }}</template></el-table-column>
        <el-table-column prop="calls" label="计费通话" min-width="85" />
        <el-table-column label="接通时长" min-width="96">
          <template #default="{ row }">{{ formatDuration(row.connected_seconds) }}</template>
        </el-table-column>
        <el-table-column prop="billed_seconds" label="计费秒数" min-width="85" />
        <el-table-column label="合计" min-width="90"><template #default="{ row }">{{ cny(row.total_cents) }}</template></el-table-column>
      </el-table>
    </section>
    <el-dialog v-if="auth.isAdmin" v-model="editingOpen" :title="editing ? '编辑企业' : '新建企业'" width="min(460px, 94vw)">
      <el-form label-position="top" @submit.prevent="save">
        <el-form-item label="企业名称" required><el-input v-model="name" maxlength="120" /></el-form-item>
        <el-button type="primary" native-type="submit" :disabled="!name.trim()" :loading="saving">保存企业</el-button>
      </el-form>
    </el-dialog>
  </main>
</template>

<style scoped>
.panel { padding: 16px; min-width: 0; margin-top: 12px; }
.filters { display: flex; gap: 12px; align-items: center; flex-wrap: wrap; }
.filters input { color: var(--ui-text); border: 1px solid var(--ui-border); border-radius: 6px; min-height: 32px; padding: 3px 8px; background: var(--ui-surface); }
.filters :deep(.el-select) { width: 180px; }
.totals { display: grid; grid-template-columns: repeat(auto-fit, minmax(110px, 1fr)); gap: 12px; margin: 18px 0; }
.totals div { padding: 12px; border-radius: var(--ui-radius-md); background: var(--ui-surface-muted); }
.totals dt { color: var(--ui-text-muted); font-size: var(--ui-font-body-sm); }
.totals dd { margin: 4px 0 0; font-weight: 650; }
.call-times { padding: 8px 16px; }
</style>
