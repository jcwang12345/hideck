<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import ResourceEditorDrawer from '../resources/ResourceEditorDrawer.vue'
import PricingFields from './PricingFields.vue'
import { adminResourcesService } from '../../services/admin-resources'
import { billingService, billingToday, cny, newPricing, type BillingPlan, type Subscription } from '../../services/billing'
import { estimatePeriodFee, shiftBillingDay } from '../../utils/billingPeriod'
import { useResourceDeletion } from '../../composables/useResourceDeletion'
import { toAppError } from '../../services/http'
import type { ManagedUserResource, NumberPoolResource } from '../../types/admin-resources'

const open = defineModel<boolean>({ required: true })
const props = defineProps<{ user: ManagedUserResource | null; initialSubscriptionId?: string }>()
const emit = defineEmits<{ changed: [] }>()
const plans = ref<BillingPlan[]>([])
const pools = ref<NumberPoolResource[]>([])
const subscriptions = ref<Subscription[]>([])
const loading = ref(false)
const busy = ref(false)
const error = ref('')
const selectedPlan = ref('')
const poolIDs = ref<string[]>([])
const lineIDs = ref<string[]>([])
const incomingIDs = ref<string[]>([])
const startsOn = ref('')
const lastDay = ref('')
const editing = ref<Subscription | null>(null)
const formHeading = ref<HTMLElement | null>(null)
const expiryOpen = ref(false)
const expiryItem = ref<Subscription | null>(null)
const expiryDay = ref('')
const expiryError = ref('')
const incomingOpen = ref(false)
const incomingItem = ref<Subscription | null>(null)
const incomingEditIDs = ref<string[]>([])
const incomingError = ref('')
const custom = ref(false)
const customName = ref('')
const customPricing = ref(newPricing())
const countryRouting = ref(false)
let generation = 0
const { deletingID, confirmDeletion } = useResourceDeletion()

const availablePlans = computed(() => plans.value.filter(plan => plan.enabled))
const availablePools = computed(() => pools.value.filter(pool => pool.enabled !== false && pool.id))
const options = computed(() => availablePools.value.flatMap(pool => {
  if (!pool.id || !poolIDs.value.includes(pool.id)) return []
  return (pool.members || []).flatMap(member => {
    if (!member.enabled || !member.number?.e164 || !member.profile?.id) return []
    if (['disabled', 'suspended'].includes(member.number.status || '')) return []
    return [{
      key: pool.id + '/' + member.phone_number_id, pool_id: pool.id!, number_id: member.phone_number_id,
      label: `${member.number.e164} · ${pool.name || '号码池'}${member.number.label ? ' · ' + member.number.label : ''}`
    }]
  })
}))
const selectedLines = computed(() => options.value.filter(item => lineIDs.value.includes(item.key)))
const terms = computed(() => custom.value ? customPricing.value : selectedPlan.value
  ? availablePlans.value.find(plan => plan.id === selectedPlan.value)?.terms.pricing
  : editing.value?.pricing)
const estimatedFee = computed(() => terms.value
  ? estimatePeriodFee(terms.value, selectedLines.value.length, startsOn.value, lastDay.value, subscriptions.value.filter(item => item.id !== editing.value?.id))
  : null)
const replacement = computed(() => startsOn.value && subscriptions.value.some(item =>
  item.id !== editing.value?.id && !item.cancelled && item.starts_on < startsOn.value && (!item.ends_on || item.ends_on > startsOn.value)))

function calendarDay(date: Date) {
  const month = String(date.getMonth() + 1).padStart(2, '0')
  const day = String(date.getDate()).padStart(2, '0')
  return `${date.getFullYear()}-${month}-${day}`
}

function unavailableStart(date: Date) {
  const day = calendarDay(date)
  return day !== editing.value?.starts_on && day < billingToday()
}

function unavailableLastDay(date: Date) {
  const day = calendarDay(date)
  return (!editing.value && day < billingToday()) || (!!startsOn.value && day < startsOn.value)
}

watch(options, choices => {
  const available = new Set(choices.map(choice => choice.key))
  lineIDs.value = lineIDs.value.filter(key => available.has(key))
})
watch(selectedLines, lines => {
  const numbers = new Set(lines.map(line => line.number_id))
  incomingIDs.value = incomingIDs.value.filter(id => numbers.has(id))
})
watch(() => [open.value, props.user?.id, props.initialSubscriptionId] as const, ([visible, userID]) => {
  const version = ++generation
  expiryOpen.value = false
  incomingOpen.value = false
  if (visible && userID) void load(userID, version)
})

async function load(userID: string, version: number) {
  loading.value = true
  error.value = ''
  subscriptions.value = []
  editing.value = null
  selectedPlan.value = ''
  poolIDs.value = []
  lineIDs.value = []
  incomingIDs.value = []
  startsOn.value = ''
  lastDay.value = ''
  custom.value = false
  customName.value = ''
  customPricing.value = newPricing()
  try {
    const [loadedPlans, loadedPools, settings] = await Promise.all([
      billingService.plans(), adminResourcesService.numberPools(), billingService.userSettings(userID)
    ])
    if (generation !== version) return
    plans.value = loadedPlans
    pools.value = loadedPools
    subscriptions.value = settings.subscriptions
    countryRouting.value = settings.country_routing === true
    resetForm()
    const target = settings.subscriptions.find(item => item.id === props.initialSubscriptionId)
    if (target) beginEdit(target)
  } catch (err) {
    if (generation === version) error.value = toAppError(err).message
  } finally {
    if (generation === version) loading.value = false
  }
}

async function updateCountryRouting(enabled: boolean) {
  const userID = props.user?.id
  if (!userID || busy.value || deletingID.value) return
  const version = generation
  busy.value = true
  error.value = ''
  try {
    await billingService.setCountryRouting(userID, enabled)
    if (generation !== version) return
    countryRouting.value = enabled
    ElMessage.success('外呼选线规则已保存')
  } catch (err) {
    if (generation === version) error.value = toAppError(err).message
  } finally {
    busy.value = false
  }
}

function resetForm(item?: Subscription) {
  const current = item ?? subscriptions.value.find(row => status(row) === '生效中')
  editing.value = item ?? null
  error.value = ''
  startsOn.value = item?.starts_on ?? ''
  lastDay.value = shiftBillingDay(item?.ends_on, -1)
  custom.value = false
  customName.value = current?.plan_name ?? ''
  customPricing.value = current ? { ...current.pricing } : newPricing()
  selectedPlan.value = item ? '' : availablePlans.value.find(plan => plan.id === current?.plan_id)?.id ?? availablePlans.value[0]?.id ?? ''
  poolIDs.value = [...new Set(current?.lines.map(line => line.pool_id))]
  lineIDs.value = current?.lines.map(line => line.pool_id + '/' + line.number_id) ?? []
  incomingIDs.value = item?.lines.filter(line => !line.outbound_only).map(line => line.number_id) ?? []
}

function beginEdit(item: Subscription) {
  if (item.has_usage || status(item) === '已取消') return
  resetForm(item)
  void nextTick(() => formHeading.value?.scrollIntoView({ block: 'nearest' }))
}

function deleteRecord(item: Subscription) {
  const userID = props.user?.id
  if (!userID || item.has_usage || busy.value) return
  return confirmDeletion({
    id: item.id, title: '删除用户套餐',
    message: `删除「${item.plan_name}」后，这条套餐及号码绑定将移除，系统会重新计算应收费用。`,
    remove: id => billingService.deleteSubscription(userID, id),
    refresh: async () => {
      emit('changed')
      subscriptions.value = await billingService.subscriptions(userID)
      if (editing.value?.id === item.id) resetForm()
    }
  })
}

function preferUniqueLine(keys: string[]) {
  const seen = new Set<string>()
  lineIDs.value = [...keys].reverse().filter(key => {
    const id = options.value.find(option => option.key === key)?.number_id
    if (!id || seen.has(id)) return false
    seen.add(id)
    return true
  }).reverse()
}

function status(item: Subscription, today = billingToday()) {
  if (item.cancelled || (item.ends_on && item.ends_on <= item.starts_on)) return '已取消'
  if (item.ends_on && item.ends_on <= today) return '已结束'
  return item.starts_on > today ? '待生效' : '生效中'
}

async function save() {
  if (busy.value || deletingID.value) return
  if (!props.user || !terms.value || selectedLines.value.length === 0 || (custom.value && !customName.value.trim())) {
    error.value = '请选择套餐或填写专属套餐，并绑定主叫号码'
    return
  }
  const endsOn = shiftBillingDay(lastDay.value, 1)
  const legacyOpenEnd = editing.value && !editing.value.ends_on && !lastDay.value
  if (!shiftBillingDay(startsOn.value, 0) || (!legacyOpenEnd && (estimatedFee.value === null || !endsOn)) ||
    (startsOn.value !== editing.value?.starts_on && startsOn.value < billingToday())) {
    error.value = '请选择有效的生效日期和结束日期'
    return
  }
  busy.value = true
  error.value = ''
  try {
    const input = {
      plan_id: selectedPlan.value || undefined,
      name: custom.value ? customName.value.trim() : undefined,
      pricing: custom.value ? { ...customPricing.value } : undefined,
      starts_on: startsOn.value,
      ends_on: endsOn,
      lines: selectedLines.value.map(({ pool_id, number_id }) => ({ pool_id, number_id })),
      incoming_number_ids: selectedLines.value.filter(line => incomingIDs.value.includes(line.number_id)).map(line => line.number_id)
    }
    if (editing.value) await billingService.updateSubscription(props.user.id, editing.value.id, input)
    else await billingService.assign(props.user.id, input)
    ElMessage.success(editing.value ? '套餐修改已保存' : '套餐及号码绑定已保存')
    emit('changed')
    open.value = false
  } catch (err) {
    error.value = toAppError(err).message
  } finally {
    busy.value = false
  }
}

function selectIncoming(item: Subscription) {
  incomingItem.value = item
  incomingEditIDs.value = item.lines.filter(line => !line.outbound_only).map(line => line.number_id)
  incomingError.value = ''
  incomingOpen.value = true
}

async function saveIncoming() {
  const userID = props.user?.id
  const item = incomingItem.value
  if (!userID || !item || busy.value || deletingID.value) return
  const version = generation
  busy.value = true
  incomingError.value = ''
  try {
    const saved = await billingService.setIncomingNumbers(userID, item.id, incomingEditIDs.value)
    if (generation !== version) return
    subscriptions.value = subscriptions.value.map(row => row.id === saved.id ? saved : row)
    if (editing.value?.id === saved.id) {
      const selected = new Set(saved.lines.filter(line => !line.outbound_only).map(line => line.number_id))
      incomingIDs.value = selectedLines.value.filter(line => selected.has(line.number_id)).map(line => line.number_id)
    }
    incomingOpen.value = false
    ElMessage.success('接听号码已保存')
    emit('changed')
  } catch (err) {
    if (generation === version) incomingError.value = toAppError(err).message
  } finally {
    busy.value = false
  }
}

function selectExpiry(item: Subscription) {
  expiryItem.value = item
  expiryDay.value = shiftBillingDay(item.ends_on, -1)
  expiryError.value = ''
  expiryOpen.value = true
}

function unavailableExpiry(date: Date) {
  const day = calendarDay(date)
  const item = expiryItem.value
  return day < billingToday() || !!item && (day < item.starts_on || (!!item.ends_on && day >= item.ends_on))
}

async function saveExpiry() {
  const item = expiryItem.value
  const userID = props.user?.id
  if (!item || !userID || busy.value) return
  const end = shiftBillingDay(expiryDay.value, 1)
  if (!end || expiryDay.value < billingToday() || expiryDay.value < item.starts_on || (item.ends_on && end > item.ends_on)) {
    expiryError.value = '请选择现有有效期内的结束日期'
    return
  }
  busy.value = true
  expiryError.value = ''
  try {
    await billingService.end(userID, item.id, end)
    subscriptions.value = await billingService.subscriptions(userID)
    expiryOpen.value = false
    emit('changed')
    ElMessage.success('套餐结束日期已保存')
  } catch (err) {
    expiryError.value = toAppError(err).message
  } finally {
    busy.value = false
  }
}

async function end(item: Subscription) {
  if (!props.user || busy.value) return
  const userID = props.user.id
  try {
    await ElMessageBox.confirm(`确定结束「${item.plan_name}」的授权？若套餐尚未生效，将取消该次开通。`, '结束套餐', {
      confirmButtonText: '确认结束', cancelButtonText: '取消', type: 'warning'
    })
    busy.value = true
    await billingService.end(userID, item.id, billingToday())
    subscriptions.value = await billingService.subscriptions(userID)
    emit('changed')
    ElMessage.success('已更新套餐状态')
  } catch (err) {
    if (err !== 'cancel' && err !== 'close') error.value = toAppError(err).message
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <ResourceEditorDrawer
    v-model="open" :busy="busy" :title="`套餐设置 · ${user?.username || ''}`"
    subtitle="从号码池绑定拨号号码，再勾选该用户可以接听的号码。"
  >
    <p v-if="error" class="resource-form-error" role="alert">{{ error }}</p>
    <p v-if="loading" role="status">正在读取套餐和号码池…</p>
    <template v-else>
      <section class="resource-editor-section">
        <el-switch :model-value="countryRouting" :disabled="busy || !!deletingID" @update:model-value="value => updateCountryRouting(value === true)">
          <template #active-action><span aria-hidden="true">开</span></template>
          <template #inactive-action><span aria-hidden="true">关</span></template>
        </el-switch>
        <span> 按被叫国家自动选线</span>
        <p class="resource-form-hint">开启后，仅使用本账号套餐中已绑定的同国家或地区号码。此设置即时生效。</p>
      </section>
      <section v-if="subscriptions.length" class="resource-editor-section">
        <strong>套餐记录</strong>
        <div v-for="item in subscriptions" :key="item.id" class="binding-history">
          <div>
            <strong>{{ item.plan_name }} · {{ status(item) }}</strong>
            <p>{{ item.starts_on }}{{ item.ends_on && status(item) !== '已取消' ? ` 至 ${shiftBillingDay(item.ends_on, -1)}` : ' 起' }}</p>
            <p>拨号 · {{ item.lines.map(line => line.number).join('、') }}</p>
            <p>接听 · {{ item.lines.filter(line => !line.outbound_only).map(line => line.number).join('、') || '未授权' }}</p>
          </div>
          <div class="binding-actions">
            <el-button v-if="!item.has_usage && status(item) !== '已取消'" text type="primary" :disabled="busy || !!deletingID" @click="beginEdit(item)">编辑</el-button>
            <el-button v-if="!item.has_usage" text type="danger" :disabled="busy || !!deletingID" @click="deleteRecord(item)">删除</el-button>
            <template v-if="['生效中', '待生效'].includes(status(item))">
              <el-button text type="primary" :disabled="busy || !!deletingID" @click="selectIncoming(item)">设置接听号码</el-button>
              <el-button text type="primary" :disabled="busy || !!deletingID" @click="selectExpiry(item)">{{ item.ends_on ? '提前到期' : '设置结束日' }}</el-button>
              <el-button text type="danger" :disabled="busy || !!deletingID" @click="end(item)">{{ status(item) === '待生效' ? '取消开通' : '立即结束' }}</el-button>
            </template>
          </div>
        </div>
      </section>
      <el-form label-position="top" class="resource-editor-form">
        <div v-if="editing" ref="formHeading" class="billing-edit-heading">
          <strong>编辑套餐 · {{ editing.plan_name }}</strong>
          <el-button text :disabled="busy || !!deletingID" @click="resetForm()">返回新增</el-button>
        </div>
        <el-form-item label="目录套餐">
          <el-select v-model="selectedPlan" clearable :placeholder="editing ? '保留原套餐资费' : '选择一个套餐'">
            <el-option v-for="plan in availablePlans" :key="plan.id" :value="plan.id" :label="plan.terms.name" />
          </el-select>
        </el-form-item>
        <el-form-item label="该用户专属定价">
          <el-switch v-model="custom" />
        </el-form-item>
        <template v-if="custom">
          <el-form-item label="专属套餐名称" required><el-input v-model="customName" maxlength="128" /></el-form-item>
          <PricingFields v-model="customPricing" />
        </template>
        <el-form-item label="号码池" required>
          <el-select v-model="poolIDs" multiple filterable placeholder="选择号码池">
            <el-option v-for="pool in availablePools" :key="pool.id" :value="pool.id!" :label="pool.name || ''" />
          </el-select>
        </el-form-item>
        <el-form-item label="拨号号码" required>
          <el-select :model-value="lineIDs" multiple filterable placeholder="手动勾选主叫号码" @update:model-value="preferUniqueLine">
            <el-option v-for="line in options" :key="line.key" :value="line.key" :label="line.label" />
          </el-select>
        </el-form-item>
        <el-form-item label="接听号码">
          <el-select v-model="incomingIDs" multiple filterable :disabled="!selectedLines.length" placeholder="从已绑定的拨号号码中选择">
            <el-option v-for="line in selectedLines" :key="line.number_id" :value="line.number_id" :label="line.label" />
          </el-select>
          <p class="resource-form-hint">留空时，该套餐只授权拨号。</p>
        </el-form-item>
        <div class="period-fields">
          <el-form-item label="生效日期" required>
            <el-date-picker v-model="startsOn" type="date" value-format="YYYY-MM-DD" placeholder="选择生效日期" :disabled-date="unavailableStart" />
          </el-form-item>
          <el-form-item label="结束日期" :required="!editing || !!editing.ends_on">
            <el-date-picker v-model="lastDay" type="date" value-format="YYYY-MM-DD" placeholder="选择结束日期" :disabled-date="unavailableLastDay" />
          </el-form-item>
        </div>
        <p class="resource-form-hint period-hint">按北京时间计算，结束日期当天有效，次日 00:00 到期。</p>
        <div v-if="terms" class="billing-preview" aria-live="polite">
          <template v-if="estimatedFee !== null">所选期间预计账号月费 {{ cny(estimatedFee) }}</template>
          <template v-else>{{ editing && !editing.ends_on && !lastDay ? '当前未设置到期日' : '选择日期和号码后显示期间费用' }}</template>
          <small>通话费 {{ cny(terms.minute_cents) }}/分钟{{ terms.prorate ? ' · 月费按有效天数折算' : ' · 按覆盖的账期计收月费' }}</small>
          <small v-if="replacement">原套餐会在新套餐生效时结束。</small>
        </div>
      </el-form>
    </template>
    <template #actions>
      <el-button type="primary" :disabled="loading || !!deletingID" :loading="busy" @click="save">{{ editing ? '保存修改' : '保存套餐与号码' }}</el-button>
    </template>
  </ResourceEditorDrawer>
  <el-dialog v-model="incomingOpen" append-to-body width="min(410px, calc(100vw - 32px))" title="设置接听号码">
    <el-form label-position="top">
      <el-form-item label="接听号码">
        <el-select v-model="incomingEditIDs" multiple filterable placeholder="从该套餐的拨号号码中选择">
          <el-option v-for="line in incomingItem?.lines" :key="line.number_id" :value="line.number_id" :label="line.number || line.number_id" />
        </el-select>
        <p class="resource-form-hint">留空时，该套餐只授权拨号。</p>
      </el-form-item>
      <p v-if="incomingError" class="resource-form-error" role="alert">{{ incomingError }}</p>
    </el-form>
    <template #footer>
      <el-button :disabled="busy" @click="incomingOpen = false">取消</el-button>
      <el-button type="primary" :loading="busy" @click="saveIncoming">保存</el-button>
    </template>
  </el-dialog>
  <el-dialog v-model="expiryOpen" append-to-body width="min(410px, calc(100vw - 32px))" title="设置套餐结束日期">
    <el-form label-position="top">
      <el-form-item label="结束日期（当天有效）" required>
        <el-date-picker v-model="expiryDay" type="date" value-format="YYYY-MM-DD" :disabled-date="unavailableExpiry" placeholder="选择结束日期" />
      </el-form-item>
      <p v-if="expiryError" class="resource-form-error" role="alert">{{ expiryError }}</p>
    </el-form>
    <template #footer>
      <el-button :disabled="busy" @click="expiryOpen = false">取消</el-button>
      <el-button type="primary" :loading="busy" @click="saveExpiry">保存结束日期</el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.binding-history { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; font-size: 13px; overflow-wrap: anywhere; }
.binding-history p { margin: 4px 0; color: var(--ui-text-muted); }
.binding-actions { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 4px; }
.binding-actions .el-button { margin: 0; }
.billing-edit-heading { display: flex; align-items: center; justify-content: space-between; gap: 10px; }
.period-fields { display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); gap: 12px; }
.period-fields .el-form-item { margin-bottom: 0; }
.period-fields :deep(.el-date-editor) { width: 100%; }
.period-hint { margin: 0; }
.billing-preview { margin: 0; padding: 12px; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-md); }
.billing-preview small { display: block; margin-top: 4px; color: var(--ui-text-muted); }
</style>
