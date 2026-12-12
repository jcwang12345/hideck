<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import PageHeader from '../components/PageHeader.vue'
import { enterpriseService, type Enterprise, type EnterpriseInvoice } from '../services/enterprises'
import { billingDateTime, billingToday, cny } from '../services/billing'
import { toAppError } from '../services/http'
import { useAuthStore } from '../stores/auth'
import { formatDuration } from '../utils/phone'
import { departmentOptions, departmentTree, type DepartmentNode } from '../utils/enterpriseDepartments'
import type { AuthUser } from '../types/admin-resources'

const auth = useAuthStore()
const enterprises = ref<Enterprise[]>([])
const users = ref<AuthUser[]>([])
const invoices = ref<EnterpriseInvoice[]>([])
const month = ref(billingToday().slice(0, 7))
const user = ref('')
type OrganizationRow = {
  id: string
  name: string
  enterpriseID: string
  parentID: string
  kind: 'enterprise' | 'department'
  children: OrganizationRow[]
}
const editing = ref<Pick<OrganizationRow, 'id' | 'kind' | 'enterpriseID'> | null>(null)
const editingOpen = ref(false)
const saving = ref(false)
const name = ref('')
const parentID = ref('')
const error = ref('')
const loading = ref(false)
let revision = 0

function departmentRow(row: DepartmentNode): OrganizationRow {
  return {
    id: row.id, name: row.name, enterpriseID: row.enterprise_id, parentID: row.parent_id,
    kind: 'department', children: row.children.map(departmentRow)
  }
}

const organization = computed<OrganizationRow[]>(() => enterprises.value.map(row => ({
  id: row.id, name: row.name, enterpriseID: row.id, parentID: '',
  kind: 'enterprise', children: departmentTree(row.departments).map(departmentRow)
})))
const parentOptions = computed(() => {
  const node = editing.value
  if (node?.kind !== 'department') return []
  const enterprise = enterprises.value.find(row => row.id === node.enterpriseID)
  return departmentOptions(enterprise?.departments ?? []).filter(row => row.id !== node.id && !row.ancestorIDs.includes(node.id))
})
const editorTitle = computed(() => {
  const node = editing.value
  if (node?.kind === 'department') return node.id ? '编辑部门' : '添加部门'
  return node ? '编辑企业' : '新建企业'
})

const totals = computed(() => invoices.value.reduce(
  (total, row) => ({
    usage: total.usage + row.usage_cents,
    count: total.count + row.calls,
    connected: total.connected + row.connected_seconds
  }), { usage: 0, count: 0, connected: 0 }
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

function edit(row: OrganizationRow | null) {
  editing.value = row
  name.value = row?.name ?? ''
  parentID.value = row?.parentID ?? ''
  editingOpen.value = true
}

function addDepartment(parent: OrganizationRow) {
  editing.value = { id: '', kind: 'department', enterpriseID: parent.enterpriseID }
  name.value = ''
  parentID.value = parent.kind === 'department' ? parent.id : ''
  editingOpen.value = true
}

async function save() {
  if (saving.value || !name.value.trim()) return
  saving.value = true
  try {
    const node = editing.value
    if (node?.kind === 'department') {
      await enterpriseService.saveDepartment(node.enterpriseID, { name: name.value.trim(), parent_id: parentID.value }, node.id)
    } else {
      await enterpriseService.save(name.value.trim(), node?.id)
    }
    editingOpen.value = false
    await load()
  } catch (cause) {
    ElMessage.error(toAppError(cause).message)
  } finally {
    saving.value = false
  }
}

async function remove(row: OrganizationRow) {
  const label = row.kind === 'enterprise' ? '企业' : '部门'
  try {
    await ElMessageBox.confirm(`确定删除「${row.name}」？`, `删除${label}`, { type: 'warning' })
  } catch {
    return
  }
  try {
    if (row.kind === 'department') await enterpriseService.removeDepartment(row.enterpriseID, row.id)
    else await enterpriseService.remove(row.id)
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
    <PageHeader :title="auth.isAdmin ? '企业管理' : '企业账单'" :subtitle="auth.isAdmin ? '维护企业和部门，在用户管理中分配员工归属。' : '按当前企业成员汇总每月账单。'">
      <template #actions>
        <el-button :loading="loading" @click="load">刷新</el-button>
        <el-button v-if="auth.isAdmin" type="primary" @click="edit(null)">新建企业</el-button>
      </template>
    </PageHeader>
    <el-alert v-if="error" :title="error" type="error" :closable="false" />
    <section v-if="auth.isAdmin" class="ui-card panel" aria-label="企业和部门">
      <el-table :data="organization" row-key="id" :indent="22" default-expand-all empty-text="暂无企业">
        <el-table-column label="企业 / 部门" min-width="185">
          <template #default="{ row }">
            <span :class="{ 'organization-root': row.kind === 'enterprise' }">{{ row.name }}</span>
          </template>
        </el-table-column>
        <el-table-column label="操作" width="220">
          <template #default="{ row }">
            <el-button link type="primary" @click="addDepartment(row)">{{ row.kind === 'enterprise' ? '添加部门' : '添加子部门' }}</el-button>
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
        <div><dt>通话费</dt><dd>{{ cny(totals.usage) }}</dd></div>
        <div><dt>计费通话</dt><dd>{{ totals.count }}</dd></div>
        <div><dt>接通时长</dt><dd>{{ formatDuration(totals.connected) }}</dd></div>
      </dl>
      <el-table :data="invoices" :empty-text="loading ? '正在加载' : '该账期暂无账单'">
        <el-table-column type="expand">
          <template #default="{ row }">
            <section class="call-times" aria-label="通话明细">
              <el-table :data="row.call_times ?? []" size="small" empty-text="该成员暂无通话明细">
                <el-table-column label="开始时间（北京时间）" min-width="169">
                  <template #default="{ row: call }">{{ billingDateTime(call.started_at) }}</template>
                </el-table-column>
                <el-table-column label="主叫号码" min-width="128">
                  <template #default="{ row: call }">{{ call.source_number || '—' }}</template>
                </el-table-column>
                <el-table-column label="被叫号码" min-width="128">
                  <template #default="{ row: call }">{{ call.peer || '—' }}</template>
                </el-table-column>
                <el-table-column label="接通时长" min-width="96">
                  <template #default="{ row: call }">{{ formatDuration(call.connected_seconds) }}</template>
                </el-table-column>
              </el-table>
            </section>
          </template>
        </el-table-column>
        <el-table-column prop="username" label="成员" min-width="100" />
        <el-table-column label="通话费" min-width="90"><template #default="{ row }">{{ cny(row.usage_cents) }}</template></el-table-column>
        <el-table-column prop="calls" label="计费通话" min-width="85" />
        <el-table-column label="接通时长" min-width="96">
          <template #default="{ row }">{{ formatDuration(row.connected_seconds) }}</template>
        </el-table-column>
        <el-table-column prop="billed_seconds" label="计费秒数" min-width="85" />
      </el-table>
    </section>
    <el-dialog v-if="auth.isAdmin" v-model="editingOpen" :title="editorTitle" width="min(460px, 94vw)">
      <el-form label-position="top" @submit.prevent="save">
        <el-form-item :label="editing?.kind === 'department' ? '部门名称' : '企业名称'" required><el-input v-model="name" maxlength="120" /></el-form-item>
        <el-form-item v-if="editing?.kind === 'department'" label="上级部门">
          <el-select v-model="parentID" :empty-values="[null, undefined]" aria-label="上级部门" filterable>
            <el-option label="直接隶属企业" value="" />
            <el-option v-for="department in parentOptions" :key="department.id" :label="department.label" :value="department.id" />
          </el-select>
        </el-form-item>
        <el-button type="primary" native-type="submit" :disabled="!name.trim()" :loading="saving">保存</el-button>
      </el-form>
    </el-dialog>
  </main>
</template>

<style scoped>
.panel { padding: 16px; min-width: 0; margin-top: 12px; }
.organization-root { font-weight: 650; color: var(--ui-text); }
.filters { display: flex; gap: 12px; align-items: center; flex-wrap: wrap; }
.filters input { color: var(--ui-text); border: 1px solid var(--ui-border); border-radius: 6px; min-height: 32px; padding: 3px 8px; background: var(--ui-surface); }
.filters :deep(.el-select) { width: 180px; }
.totals { display: grid; grid-template-columns: repeat(auto-fit, minmax(110px, 1fr)); gap: 12px; margin: 18px 0; }
.totals div { padding: 12px; border-radius: var(--ui-radius-md); background: var(--ui-surface-muted); }
.totals dt { color: var(--ui-text-muted); font-size: var(--ui-font-body-sm); }
.totals dd { margin: 4px 0 0; font-weight: 650; }
.call-times { padding: 8px 16px; }
</style>
