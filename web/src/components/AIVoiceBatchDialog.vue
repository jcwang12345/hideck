<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { aiVoice, type ManualVoiceBatch, type VoiceBatch } from '../services/ai-voice'
import { adminResourcesService } from '../services/admin-resources'
import { billingToday } from '../services/billing'
import type { Enterprise } from '../services/enterprises'
import { toAppError } from '../services/http'
import type { ManagedUserResource } from '../types/admin-resources'

const props = defineProps<{ enterprises: Enterprise[] }>()
const emit = defineEmits<{ created: [batch: VoiceBatch] }>()
const open = defineModel<boolean>({ required: true })

const maxRecipients = 100
const e164 = /^\+[1-9][0-9]{7,14}$/
const form = reactive({
  date: '', enterprise: '', user: '', organization: '', callback: '', contactAuthorized: false, courseName: '', classTime: '',
  scene: 'appointment' as ManualVoiceBatch['items'][number]['scene']
})
const errorText = ref('')
const saving = ref(false)
const allUsers = ref<ManagedUserResource[]>([])
const usersLoading = ref(false)
const usersError = ref('')
const users = computed(() => allUsers.value.filter(user => user.enterprise_id === form.enterprise && !user.disabled))
let externalID = ''
let nextRecipientID = 0

function newRecipient() {
  return { id: ++nextRecipientID, phone: '', name: '', healthCondition: '' }
}

const recipients = ref([newRecipient()])

function reset() {
  externalID = `manual-${crypto.randomUUID()}`
  Object.assign(form, {
    date: billingToday(), enterprise: '', user: '', organization: '', callback: '', contactAuthorized: false,
    courseName: '', classTime: '', scene: 'appointment'
  })
  recipients.value = [newRecipient()]
  errorText.value = ''
  if (props.enterprises.length === 1) selectEnterprise(props.enterprises[0].id)
  void loadUsers()
}

async function loadUsers() {
  usersLoading.value = true
  usersError.value = ''
  try {
    allUsers.value = await adminResourcesService.users()
  } catch (error) {
    usersError.value = toAppError(error).message
  } finally {
    usersLoading.value = false
  }
}

function selectEnterprise(id: string) {
  form.enterprise = id
  form.user = ''
  form.organization = props.enterprises.find(enterprise => enterprise.id === id)?.name.slice(0, 60) || ''
}

function dialable(value: string) {
  return value.replace(/[\s().-]/g, '')
}

async function submit() {
  if (saving.value) return
  const callback = dialable(form.callback)
  if (!form.date || !form.enterprise || !form.organization.trim()) {
    errorText.value = '请填写外呼日期、所属企业和播报机构名称'
    return
  }
  if (!e164.test(callback)) {
    errorText.value = '请填写带国际区号的官方回拨号码'
    return
  }
  if (!form.contactAuthorized) {
    errorText.value = '请确认所有收件人已同意接收自动语音提醒'
    return
  }
  const isClass = form.scene === 'class_reminder'
  const courseName = form.courseName.trim()
  if (isClass && (!courseName || !form.classTime)) {
    errorText.value = '请填写课程名称和上课时间'
    return
  }
  const classDetails = isClass ? { course_name: courseName, class_starts_at: `${form.classTime}:00+08:00` } : {}
  const phones = new Set<string>()
  const items: ManualVoiceBatch['items'] = []
  for (const [index, recipient] of recipients.value.entries()) {
    const phone = dialable(recipient.phone)
    if (!e164.test(phone) || phones.has(phone)) {
      errorText.value = `第 ${index + 1} 位收件人的号码格式有误或重复，请填写带国际区号的手机号`
      return
    }
    phones.add(phone)
    items.push({
      external_id: `recipient-${recipient.id}`, phone, name: recipient.name.trim(),
      health_condition: recipient.healthCondition.trim() || undefined,
      scene: form.scene, ...classDetails
    })
  }
  errorText.value = ''
  saving.value = true
  try {
    const batch = await aiVoice.create({
      external_id: externalID, enterprise_id: form.enterprise, batch_date: form.date,
      contact_authorized: form.contactAuthorized, organization: form.organization.trim(),
      user_id: form.user || undefined, callback, items
    })
    emit('created', batch)
    open.value = false
  } catch (error) {
    errorText.value = toAppError(error).message
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <el-dialog v-model="open" title="新建外呼批次" width="min(760px, 94vw)" destroy-on-close
    :close-on-click-modal="!saving" :close-on-press-escape="!saving" :show-close="!saving" @open="reset">
    <el-alert v-if="errorText" class="form-error" type="error" :title="errorText" show-icon :closable="false" />
    <el-form label-position="top" :disabled="saving" @submit.prevent="submit">
      <div class="batch-fields">
        <el-form-item label="外呼日期" required>
          <el-date-picker v-model="form.date" type="date" value-format="YYYY-MM-DD" placeholder="选择外呼日期" />
        </el-form-item>
        <el-form-item label="所属企业" required>
          <el-select :model-value="form.enterprise" filterable placeholder="选择企业" @change="selectEnterprise">
            <el-option v-for="row in props.enterprises" :key="row.id" :value="row.id" :label="row.name" />
          </el-select>
        </el-form-item>
        <el-form-item label="归属用户">
          <el-select v-model="form.user" :disabled="!form.enterprise" :loading="usersLoading"
            clearable filterable placeholder="默认归属当前管理员">
            <el-option v-for="user in users" :key="user.id" :value="user.id" :label="user.username" />
          </el-select>
          <span v-if="usersError" role="status">读取用户失败。 {{ usersError }} <el-button link type="primary" @click="loadUsers">重试</el-button></span>
        </el-form-item>
        <el-form-item label="播报机构名称" required><el-input v-model="form.organization" maxlength="60" /></el-form-item>
        <el-form-item label="官方回拨号码" required><el-input v-model="form.callback" placeholder="+ 国际区号和号码" type="tel" /></el-form-item>
        <el-form-item label="提醒类型" required>
          <el-select v-model="form.scene">
            <el-option label="预约提醒" value="appointment" />
            <el-option label="回访提醒" value="follow_up" />
            <el-option label="服务提醒" value="service" />
            <el-option label="上课提醒" value="class_reminder" />
          </el-select>
        </el-form-item>
        <template v-if="form.scene === 'class_reminder'">
          <el-form-item label="课程名称" required><el-input v-model="form.courseName" maxlength="60" /></el-form-item>
          <el-form-item label="上课时间（北京时间）" required>
            <el-date-picker v-model="form.classTime" type="datetime" format="YYYY-MM-DD HH:mm"
              value-format="YYYY-MM-DDTHH:mm" placeholder="选择上课日期和时间" />
          </el-form-item>
        </template>
      </div>

      <fieldset v-for="(recipient, index) in recipients" :key="recipient.id" class="recipient-fields">
        <legend>收件人 {{ index + 1 }}</legend>
        <div class="recipient-contact">
          <el-form-item label="手机号" required><el-input v-model="recipient.phone" placeholder="+ 国际区号和号码" type="tel" /></el-form-item>
          <el-form-item label="姓名（选填）"><el-input v-model="recipient.name" maxlength="80" /></el-form-item>
          <el-button v-if="recipients.length > 1" type="danger" link :aria-label="`移除收件人 ${index + 1}`" @click="recipients.splice(index, 1)">移除</el-button>
        </div>
        <el-form-item label="客户病情（选填）">
          <el-input v-model="recipient.healthCondition" maxlength="1000" />
          <span class="field-hint">填写后会发给 DeepSeek 作为生成话术的参考。请仅填写病情信息。</span>
        </el-form-item>
      </fieldset>

      <el-button :disabled="recipients.length >= maxRecipients" @click="recipients.push(newRecipient())">添加收件人</el-button>
      <el-form-item class="contact-confirmation">
        <el-checkbox v-model="form.contactAuthorized">我确认所有收件人已同意接收自动语音提醒</el-checkbox>
      </el-form-item>
    </el-form>

    <template #footer>
      <el-button :disabled="saving" @click="open = false">取消</el-button>
      <el-button type="primary" :loading="saving" @click="submit">创建批次</el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.form-error { margin-bottom: 16px; }
.batch-fields, .recipient-contact { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); align-items: end; gap: 0 16px; }
.recipient-contact:has(.el-button) { grid-template-columns: repeat(2, minmax(0, 1fr)) auto; }
.recipient-contact > .el-button { align-self: end; margin-bottom: 18px; }
.recipient-fields { border: 1px solid var(--ui-border); border-radius: var(--ui-radius-lg); padding: 12px 12px 0; margin: 0 0 12px; min-width: 0; }
.contact-confirmation { margin: 12px 0 0; }
.field-hint { color: var(--ui-muted); font-size: 12px; }
.el-select, .el-date-editor { width: 100%; }
@media (max-width: 560px) {
  .batch-fields, .recipient-contact, .recipient-contact:has(.el-button) { grid-template-columns: minmax(0, 1fr); }
  .recipient-contact > .el-button { justify-self: start; }
}
</style>
