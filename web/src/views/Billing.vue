<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import ResourceEditorDrawer from '../components/resources/ResourceEditorDrawer.vue'
import PricingFields from '../components/billing/PricingFields.vue'
import UserPlanDrawer from '../components/billing/UserPlanDrawer.vue'
import { billingService, billingDateTime, billingToday, cny, newPricing, type BillingInvoice, type BillingPlan, type CardBillingInvoice, type SubscriptionStatement } from '../services/billing'
import { adminResourcesService } from '../services/admin-resources'
import { toAppError } from '../services/http'
import { shiftBillingDay } from '../utils/billingPeriod'
import { maskIdentifier } from '../utils/resourcePresentation'
import { formatDuration } from '../utils/phone'
import { useResourceDeletion } from '../composables/useResourceDeletion'
import type { ManagedUserResource } from '../types/admin-resources'

const tab = ref('plans')
const plans = ref<BillingPlan[]>([])
const invoices = ref<BillingInvoice[]>([])
const cardInvoices = ref<CardBillingInvoice[]>([])
const invoiceGroup = ref<'user' | 'card'>('user')
const displayedInvoices = computed(() => invoiceGroup.value === 'card' ? cardInvoices.value : invoices.value)
const connectedTotal = computed(() => displayedInvoices.value.reduce((sum, invoice) => sum + invoice.connected_seconds, 0))
const subscriptionRows = ref<SubscriptionStatement[]>([])
const users = ref<ManagedUserResource[]>([])
const month = ref(billingToday().slice(0, 7))
const filterUser = ref('')
const loading = ref(false)
const saving = ref(false)
const error = ref('')
const editOpen = ref(false)
const editingID = ref('')
const planName = ref('')
const enabled = ref(true)
const pricing = ref(newPricing())
const userOpen = ref(false)
const selectedUser = ref<ManagedUserResource | null>(null)
const selectedUserID = ref('')
const selectedSubscriptionID = ref('')
const { deletingID, confirmDeletion } = useResourceDeletion()
const eligibleUsers = computed(() => users.value.filter(user => user.role === 'member' && !user.disabled))
const eligibleUserByID = computed(() => new Map(eligibleUsers.value.map(user => [user.id, user])))
const activeUserCount = computed(() => new Set(subscriptionRows.value.filter(row => row.status === 'active').map(row => row.user_id)).size)
const subscriptionTotals = computed(() => subscriptionRows.value.reduce((totals, row) => ({
  monthly: totals.monthly + row.monthly_cents,
  usage: totals.usage + row.usage_cents
}), { monthly: 0, usage: 0 }))
const subscriptionStatus = {
  active: { label: '生效中', tone: 'success' },
  pending: { label: '待生效', tone: 'warning' },
  ended: { label: '已结束', tone: 'info' },
  cancelled: { label: '已取消', tone: 'info' }
} as const
let revision = 0

onMounted(() => void refresh())
watch([tab, month, filterUser, invoiceGroup], () => void refresh())

async function refresh() {
  const current = ++revision
  loading.value = true
  error.value = ''
  try {
    if (tab.value === 'plans') {
      const result = await billingService.plans()
      if (revision === current) plans.value = result
    } else if (tab.value === 'users') {
      subscriptionRows.value = []
      const [result, records] = await Promise.all([adminResourcesService.users(), billingService.subscriptionStatements(month.value)])
      if (revision === current) {
        users.value = result
        subscriptionRows.value = records
      }
    } else if (month.value) {
      if (invoiceGroup.value === 'card') {
        const result = await billingService.cardInvoices(month.value, filterUser.value)
        if (revision === current) cardInvoices.value = result
      } else {
        const result = await billingService.invoices(month.value, filterUser.value)
        if (revision === current) invoices.value = result
      }
    }
  } catch (err) {
    if (revision === current) error.value = toAppError(err).message
  } finally {
    if (revision === current) loading.value = false
  }
}

function edit(plan?: BillingPlan, copy = false) {
  editingID.value = copy ? '' : plan?.id || ''
  planName.value = plan ? plan.terms.name + (copy ? '（副本）' : '') : ''
  enabled.value = plan?.enabled ?? true
  pricing.value = plan ? { ...plan.terms.pricing } : newPricing()
  editOpen.value = true
}

async function savePlan() {
  if (!planName.value.trim()) {
    ElMessage.error('请填写套餐名称')
    return
  }
  saving.value = true
  try {
    await billingService.savePlan({ name: planName.value.trim(), pricing: pricing.value, enabled: enabled.value }, editingID.value)
    editOpen.value = false
    await refresh()
    ElMessage.success('套餐版本已保存')
  } catch (err) {
    ElMessage.error(toAppError(err).message)
  } finally {
    saving.value = false
  }
}

function openUser(userID: string, subscriptionID = '') {
  selectedUser.value = eligibleUserByID.value.get(userID) || null
  selectedSubscriptionID.value = subscriptionID
  userOpen.value = selectedUser.value != null
}

function deleteSubscription(row: SubscriptionStatement) {
  return confirmDeletion({
    id: row.id, title: '删除用户套餐',
    message: `删除 ${row.username} 的「${row.plan_name}」后，这条记录及号码绑定将移除，系统会重新计算应收费用。`,
    remove: id => billingService.deleteSubscription(row.user_id, id), refresh
  })
}

async function exportInvoices() {
  try {
    const group = invoiceGroup.value
    const file = await billingService.exportInvoices(month.value, filterUser.value, group)
    const url = URL.createObjectURL(file)
    const anchor = document.createElement('a')
    anchor.href = url
    anchor.download = `sky-card-${group === 'card' ? '按卡账单' : '用户账单'}-${month.value}.csv`
    anchor.click()
    setTimeout(() => URL.revokeObjectURL(url), 0)
  } catch (err) {
    ElMessage.error(toAppError(err).message)
  }
}
</script>

<template>
  <main class="billing-page">
    <header>
      <h1>套餐管理</h1>
      <p>配置资费、为用户绑定主叫号码，并按月核对通话费用。</p>
    </header>
    <el-tabs v-model="tab">
      <el-tab-pane name="plans" label="套餐目录">
        <div class="page-actions">
          <el-button type="primary" @click="edit()">新建套餐</el-button>
          <el-button :loading="loading" @click="refresh">刷新</el-button>
        </div>
        <el-table :data="plans" v-loading="loading" row-key="id">
          <el-table-column label="套餐" min-width="125">
            <template #default="{ row }">{{ row.terms.name }} · v{{ row.version }}</template>
          </el-table-column>
          <el-table-column label="月费" min-width="135">
            <template #default="{ row }">{{ cny(row.terms.pricing.monthly_cents) }}/账号</template>
          </el-table-column>
          <el-table-column label="通话费" min-width="118">
            <template #default="{ row }">{{ cny(row.terms.pricing.minute_cents) }}/分钟</template>
          </el-table-column>
          <el-table-column label="状态" width="82">
            <template #default="{ row }"><el-tag :type="row.enabled ? 'success' : 'info'">{{ row.enabled ? '启用' : '停用' }}</el-tag></template>
          </el-table-column>
          <el-table-column label="操作" width="170">
            <template #default="{ row }">
              <el-button text type="primary" @click="edit(row)">编辑</el-button>
              <el-button text @click="edit(row, true)">复制</el-button>
            </template>
          </el-table-column>
        </el-table>
      </el-tab-pane>
      <el-tab-pane name="users" label="用户套餐">
        <div class="page-actions subscription-actions">
          <div>
            <el-select v-model="selectedUserID" filterable placeholder="选择用户" class="user-picker" aria-label="选择要配置套餐的用户">
              <el-option v-for="user in eligibleUsers" :key="user.id" :value="user.id" :label="user.username" />
            </el-select>
            <el-button type="primary" :disabled="!eligibleUserByID.has(selectedUserID)" @click="openUser(selectedUserID)">配置套餐与号码</el-button>
          </div>
          <div>
            <el-date-picker v-model="month" type="month" value-format="YYYY-MM" :clearable="false" aria-label="套餐账期" />
            <el-button :loading="loading" @click="refresh">刷新</el-button>
          </div>
        </div>
        <section v-loading="loading" class="subscription-records" aria-label="用户套餐记录">
          <template v-if="!error">
            <dl class="subscription-summary" v-if="!loading">
              <div><dt>当前生效用户</dt><dd>{{ activeUserCount }} 人</dd></div>
              <div><dt>套餐记录</dt><dd>{{ subscriptionRows.length }} 条</dd></div>
              <div><dt>账期月费</dt><dd>{{ cny(subscriptionTotals.monthly) }}</dd></div>
              <div><dt>账期通话费</dt><dd>{{ cny(subscriptionTotals.usage) }}</dd></div>
            </dl>
            <table v-if="subscriptionRows.length" class="subscription-table" role="table" aria-label="用户套餐资费">
              <thead role="rowgroup">
                <tr role="row">
                  <th scope="col">用户</th><th scope="col">套餐</th><th scope="col">状态</th>
                  <th scope="col">起止日期</th><th scope="col">套餐资费</th><th scope="col">账期费用</th><th scope="col">操作</th>
                </tr>
              </thead>
              <tbody role="rowgroup">
                <tr v-for="row in subscriptionRows" :key="row.id" role="row">
                  <td data-label="用户" role="cell"><strong>{{ row.username }}</strong></td>
                  <td data-label="套餐" role="cell">
                    <strong>{{ row.plan_name }}</strong>
                    <small>绑定 {{ row.lines?.length ?? 0 }} 个号码</small>
                  </td>
                  <td data-label="状态" role="cell"><el-tag :type="subscriptionStatus[row.status].tone" size="small">{{ subscriptionStatus[row.status].label }}</el-tag></td>
                  <td data-label="起止日期" role="cell">
                    <span>{{ row.starts_on }} 生效</span>
                    <small v-if="row.ends_on && row.status !== 'cancelled'">{{ shiftBillingDay(row.ends_on, -1) }} 最后有效</small>
                  </td>
                  <td data-label="套餐资费" role="cell">
                    <span>{{ cny(row.pricing.monthly_cents) }}/账号/月</span>
                    <small>{{ cny(row.pricing.minute_cents) }}/分钟</small>
                  </td>
                  <td data-label="账期费用" role="cell"><span>月费 {{ cny(row.monthly_cents) }}</span><small>通话 {{ cny(row.usage_cents) }}</small></td>
                  <td data-label="操作" role="cell">
                    <div class="subscription-actions-row">
                      <el-button v-if="!row.has_usage && row.status !== 'cancelled' && eligibleUserByID.has(row.user_id)" text type="primary" :disabled="!!deletingID" @click="openUser(row.user_id, row.id)">编辑</el-button>
                      <el-button v-if="!row.has_usage" text type="danger" :loading="deletingID === row.id" :disabled="!!deletingID" @click="deleteSubscription(row)">删除</el-button>
                      <el-button v-if="row.has_usage && eligibleUserByID.has(row.user_id)" text type="primary" @click="openUser(row.user_id)">套餐设置</el-button>
                    </div>
                    <small v-if="row.has_usage">已有通话记录</small>
                  </td>
                </tr>
              </tbody>
            </table>
            <p v-else-if="!loading" class="subscription-empty">暂无用户套餐记录</p>
          </template>
        </section>
      </el-tab-pane>
      <el-tab-pane name="invoices" label="月度账单">
        <div class="page-actions">
          <el-radio-group v-model="invoiceGroup" aria-label="账单统计方式">
            <el-radio-button value="user">按用户</el-radio-button>
            <el-radio-button value="card">按卡</el-radio-button>
          </el-radio-group>
          <el-date-picker v-model="month" type="month" value-format="YYYY-MM" :clearable="false" />
          <el-select v-model="filterUser" clearable filterable placeholder="全部用户" class="user-picker" @visible-change="(open: boolean) => {
            if (open && !users.length) void adminResourcesService.users().then(value => { users = value }).catch(err => { error = toAppError(err).message })
          }">
            <el-option v-for="user in users" :key="user.id" :value="user.id" :label="user.username" />
          </el-select>
          <el-button :loading="loading" @click="refresh">刷新</el-button>
          <el-button :disabled="loading || !month || !displayedInvoices.length" @click="exportInvoices">导出账单</el-button>
          <p v-if="!loading && !error && displayedInvoices.length" class="invoice-duration">
            接通时长合计 <strong>{{ formatDuration(connectedTotal) }}</strong>
          </p>
        </div>
        <el-table :key="invoiceGroup" :data="displayedInvoices" v-loading="loading" :row-key="invoiceGroup === 'card' ? 'key' : 'user_id'">
          <el-table-column type="expand">
            <template #default="{ row }">
              <section class="invoice-detail">
                <template v-if="row.fees.length">
                  <strong>账号月费明细</strong>
                  <p v-for="(fee, index) in row.fees" :key="index">
                    <template v-if="invoiceGroup === 'card'">{{ fee.username }} · </template>
                    {{ fee.plan_name }} · {{ fee.starts_on }} 至 {{ fee.ends_on }}（结束日不计） · {{ cny(fee.fee_cents) }}
                  </p>
                </template>
                <strong>通话明细</strong>
                <el-table :data="row.calls" size="small" row-key="call_id" empty-text="暂无计费通话">
                  <el-table-column label="开始时间（北京时间）" min-width="169">
                    <template #default="{ row: call }">{{ billingDateTime(call.started_at) }}</template>
                  </el-table-column>
                  <el-table-column v-if="invoiceGroup === 'card'" prop="username" label="用户" min-width="100" />
                  <el-table-column prop="plan_name" label="套餐" min-width="120" />
                  <el-table-column prop="source_number" label="主叫" min-width="130" />
                  <el-table-column prop="peer" label="被叫" min-width="130" />
                  <el-table-column prop="call_id" label="通话标识" min-width="160" show-overflow-tooltip />
                  <el-table-column label="接通时长" min-width="96">
                    <template #default="{ row: call }">{{ formatDuration(call.connected_seconds) }}</template>
                  </el-table-column>
                  <el-table-column prop="billed_seconds" label="计费秒数" width="92" />
                  <el-table-column label="费用" width="100"><template #default="{ row: call }">{{ cny(call.charge_cents) }}</template></el-table-column>
                </el-table>
              </section>
            </template>
          </el-table-column>
          <el-table-column v-if="invoiceGroup === 'card'" label="卡 / 设备" min-width="170">
            <template #default="{ row }">
              <div v-if="row.card_id">
                <strong>{{ row.device_id || '卡 ' + maskIdentifier(row.card_id) }}</strong>
                <div v-if="row.device_id">卡 {{ maskIdentifier(row.card_id) }}</div>
              </div>
              <span v-else>{{ row.key === 'user-fee' ? '账号月费' : '卡归属待确认' }}</span>
            </template>
          </el-table-column>
          <el-table-column v-else prop="username" label="用户" min-width="120" />
          <template v-if="invoiceGroup === 'card'">
            <el-table-column label="主叫号码" min-width="160">
              <template #default="{ row }">{{ row.numbers.join('、') || '—' }}</template>
            </el-table-column>
            <el-table-column prop="call_count" label="外呼记录" min-width="90" />
          </template>
          <el-table-column label="接通时长" min-width="96">
            <template #default="{ row }">{{ formatDuration(row.connected_seconds) }}</template>
          </el-table-column>
          <el-table-column v-if="invoiceGroup === 'card'" prop="billed_seconds" label="计费秒数" min-width="90" />
          <el-table-column label="账号月费" min-width="110">
            <template #default="{ row }">{{ invoiceGroup === 'card' && row.key !== 'user-fee' ? '—' : cny(row.monthly_cents) }}</template>
          </el-table-column>
          <el-table-column label="通话费" min-width="110"><template #default="{ row }">{{ cny(row.usage_cents) }}</template></el-table-column>
          <el-table-column label="合计" min-width="110"><template #default="{ row }">{{ cny(row.total_cents) }}</template></el-table-column>
        </el-table>
      </el-tab-pane>
    </el-tabs>
    <p v-if="error" class="resource-form-error" role="alert">{{ error }}</p>
  </main>
  <ResourceEditorDrawer
    v-model="editOpen" :busy="saving" :title="editingID ? '编辑套餐' : '新建套餐'"
    subtitle="保存后生成新的价格版本。已开通用户可在指定日期切换价格。"
  >
    <el-form label-position="top" class="resource-editor-form">
      <el-form-item label="套餐名称" required><el-input v-model="planName" maxlength="128" /></el-form-item>
      <PricingFields v-model="pricing" />
      <el-form-item label="允许新开通"><el-switch v-model="enabled" /></el-form-item>
    </el-form>
    <template #actions><el-button type="primary" :loading="saving" @click="savePlan">保存套餐</el-button></template>
  </ResourceEditorDrawer>
  <UserPlanDrawer v-model="userOpen" :user="selectedUser" :initial-subscription-id="selectedSubscriptionID" @changed="refresh" />
</template>

<style scoped>
.billing-page { width: 100%; max-width: 1250px; margin: 0 auto; }
.billing-page h1 { margin: 0 0 6px; font-size: 25px; color: var(--ui-text); }
.billing-page header p { margin: 0 0 16px; color: var(--ui-text-muted); }
.page-actions { display: flex; flex-wrap: wrap; gap: 9px; margin: 0 0 12px; }
.page-actions .el-button { margin: 0; }
.user-picker { width: 190px; max-width: 100%; }
.subscription-actions { justify-content: space-between; }
.subscription-actions > div { display: flex; flex-wrap: wrap; gap: 9px; }
.subscription-records { min-height: 100px; }
.subscription-summary { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 1px; margin: 0 0 12px; overflow: hidden; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-lg); background: var(--ui-border); }
.subscription-summary > div { padding: 11px 13px; background: var(--ui-surface); }
.subscription-summary dt, .subscription-table small { color: var(--ui-text-muted); font-size: 12px; }
.subscription-summary dd { margin: 4px 0 0; font-size: 17px; font-weight: 650; font-variant-numeric: tabular-nums; }
.subscription-table { width: 100%; border-spacing: 0; border-collapse: separate; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-lg); background: var(--ui-surface); font-size: 13px; }
.subscription-table th, .subscription-table td { padding: 11px 12px; text-align: left; overflow-wrap: anywhere; }
.subscription-table th { color: var(--ui-text-muted); font-weight: 600; }
.subscription-table td { border-top: 1px solid var(--ui-border); }
.subscription-table small { display: block; margin-top: 3px; }
.subscription-table :deep(.el-button) { padding-left: 0; padding-right: 0; }
.subscription-actions-row { display: flex; gap: 9px; flex-wrap: wrap; }
.subscription-actions-row .el-button { margin: 0; }
.subscription-empty { margin: 0; padding: 24px; color: var(--ui-text-muted); text-align: center; }
.invoice-detail { padding: 12px; }
.invoice-detail p { margin: 6px 0 12px; }
.invoice-duration { display: flex; align-items: center; gap: 6px; margin: 0; padding: 0 4px; color: var(--ui-text-muted); font-size: var(--ui-font-body-sm); }
.invoice-duration strong { color: var(--ui-text); font-variant-numeric: tabular-nums; }

@media (max-width: 680px) {
  .subscription-summary { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .subscription-table, .subscription-table tbody { display: block; background: transparent; border: 0; }
  .subscription-table thead { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); }
  .subscription-table tbody tr { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 11px 9px; padding: 13px; margin-bottom: 8px; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-lg); background: var(--ui-surface); }
  .subscription-table td { display: block; min-width: 0; padding: 0; border: 0; }
  .subscription-table td::before { display: block; margin-bottom: 3px; color: var(--ui-text-muted); font-size: 12px; content: attr(data-label); }
  .subscription-table td:last-child { grid-column: 1 / -1; }
  .subscription-table td:last-child::before { display: none; }
}
</style>
