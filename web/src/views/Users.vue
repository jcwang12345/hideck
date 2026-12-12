<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { MoreFilled, Search } from '@element-plus/icons-vue'
import EmptyState from '../components/EmptyState.vue'
import ErrorState from '../components/ErrorState.vue'
import ListSkeleton from '../components/ListSkeleton.vue'
import PageHeader from '../components/PageHeader.vue'
import RefreshButton from '../components/RefreshButton.vue'
import ResourceEditorDrawer from '../components/resources/ResourceEditorDrawer.vue'
import UserPlanDrawer from '../components/billing/UserPlanDrawer.vue'
import { useResourceCollection } from '../composables/useResourceCollection'
import { useResourceDeletion } from '../composables/useResourceDeletion'
import { adminResourcesService } from '../services/admin-resources'
import { enterpriseService } from '../services/enterprises'
import { toAppError } from '../services/http'
import { useAuthStore } from '../stores/auth'
import type { ManagedUserResource } from '../types/admin-resources'
import { passwordError, usernameError } from '../utils/resourceManagement'
import { displayDate } from '../utils/resourcePresentation'
import { departmentOptions } from '../utils/enterpriseDepartments'
import { t } from '../i18n'

const auth = useAuthStore()
const state = useResourceCollection(adminResourcesService.users)
const { deletingID, confirmDeletion } = useResourceDeletion()
const drawerOpen = ref(false)
const selectedUserID = ref('')
const busy = ref(false)
const pendingUserID = ref('')
const formError = ref('')
const enterprises = useResourceCollection(enterpriseService.list)
const enterpriseNames = computed(() => new Map(enterprises.items.value.map(row => [row.id, row.name])))
const draft = reactive({ username: '', nickname: '', password: '', role: 'member' as 'admin' | 'member', disabled: false, enterpriseID: '', departmentID: '', enterpriseRole: 'employee' as 'employee' | 'admin' })
const departmentsByEnterprise = computed(() => new Map(enterprises.items.value.map(row => [row.id, departmentOptions(row.departments)])))
const selectedDepartments = computed(() => departmentsByEnterprise.value.get(draft.enterpriseID) ?? [])
const departmentLabels = computed(() => new Map([...departmentsByEnterprise.value.values()].flat().map(row => [row.id, row.label])))
const planUser = ref<ManagedUserResource | null>(null)
const planOpen = ref(false)

function openUserPlan(user?: ManagedUserResource) {
  if (!user || user.role !== 'member' || user.disabled) return
  planUser.value = user
  planOpen.value = true
}

const search = ref('')
const roleFilter = ref('')
const statusFilter = ref('')
const hasFilters = computed(() => Boolean(search.value.trim() || roleFilter.value || statusFilter.value))
const visibleUsers = computed(() => {
  const query = search.value.trim().toLowerCase()
  return state.items.value.filter(user =>
    (!query || [user.username, user.nickname, user.display_name, user.id].some(value => value?.toLowerCase().includes(query))) &&
    (!roleFilter.value || user.role === roleFilter.value) &&
    (!statusFilter.value || (user.disabled ? 'disabled' : 'active') === statusFilter.value)
  )
})

function resetFilters() {
  search.value = ''
  roleFilter.value = ''
  statusFilter.value = ''
}

function roleLabel(user: ManagedUserResource) {
  if (user.enterprise_role === 'admin') return '企业管理员'
  if (user.enterprise_role === 'employee') return '企业员工'
  return t(user.role === 'admin' ? 'resources.common.administrator' : 'resources.common.member')
}

async function copyUserID(user: ManagedUserResource) {
  try {
    await navigator.clipboard.writeText(user.id)
    ElMessage.success('账号 ID 已复制')
  } catch {
    await ElMessageBox.alert(user.id, '账号 ID', { confirmButtonText: '关闭' })
  }
}

function handleUserAction(user: ManagedUserResource, command: string | number | object) {
  switch (command) {
    case 'edit': return openEdit(user)
    case 'password': return resetPassword(user)
    case 'sessions': return revokeSessions(user)
    case 'copy-id': return copyUserID(user)
    case 'delete': return deleteUser(user)
  }
}

const userByID = computed(() => new Map(state.items.value.map(user => [user.id, user])))
const editingUser = computed(() => userByID.value.get(selectedUserID.value))

function displayName(user: ManagedUserResource | undefined) {
  return user?.nickname || user?.display_name || user?.username || user?.id || '未知用户'
}

function openCreate() {
  selectedUserID.value = ''
  Object.assign(draft, { username: '', nickname: '', password: '', role: 'member', disabled: false, enterpriseID: '', departmentID: '', enterpriseRole: 'employee' })
  formError.value = ''
  drawerOpen.value = true
}

function openEdit(user: ManagedUserResource | undefined) {
  if (!user) return
  selectedUserID.value = user.id
  Object.assign(draft, {
    username: user.username,
    nickname: user.nickname || '',
    password: '',
    role: user.role === 'admin' ? 'admin' : 'member',
    enterpriseID: user.enterprise_id || '',
    departmentID: user.department_id || '',
    enterpriseRole: user.enterprise_role || 'employee',
    disabled: user.disabled === true
  })
  formError.value = ''
  drawerOpen.value = true
}

function validateDraft() {
  const username = usernameError(draft.username)
  if (username) return username
  if (!['admin', 'member'].includes(draft.role)) return '请选择有效角色'
  if (!editingUser.value) return passwordError(draft.password, draft.username)
  return ''
}

async function saveUser() {
  if (!auth.isAdmin || busy.value) return
  formError.value = validateDraft()
  if (formError.value) return
  const existing = editingUser.value
  if (existing) {
    const disabling = existing.disabled !== true && draft.disabled
    const demoting = existing.role === 'admin' && draft.role === 'member'
    const current = auth.user?.id === existing.id
    const impact = [
      disabling ? '停用后该账号无法登录' : '',
      demoting ? '该账号将失去管理权限' : '',
      current && (disabling || demoting) ? '这是你当前使用的账号' : ''
    ].filter(Boolean).join('；')
    try {
      await ElMessageBox.confirm(
        `将更新「${displayName(existing)}」为${draft.role === 'admin' ? '管理员' : '普通用户'}、${draft.disabled ? '已停用' : '可登录'}。${impact ? `${impact}。` : ''}`,
        `更新用户：${displayName(existing)}`,
        { confirmButtonText: '确认更新', cancelButtonText: '取消', type: disabling || demoting ? 'warning' : 'info', closeOnClickModal: false }
      )
    } catch (error) {
      if (error !== 'cancel' && error !== 'close') ElMessage.error(toAppError(error).message)
      return
    }
  }
  busy.value = true
  formError.value = ''
  try {
    const enterprise = draft.role === 'member' ? draft.enterpriseID || '' : ''
    const membership = {
      enterprise_id: enterprise,
      enterprise_role: enterprise ? draft.enterpriseRole : '',
      department_id: enterprise ? draft.departmentID || '' : ''
    }
    if (existing) {
      await adminResourcesService.updateUser(existing.id, {
        username: draft.username.trim(), nickname: draft.nickname.trim(), role: draft.role, disabled: draft.disabled, ...membership
      })
    } else {
      await adminResourcesService.createUser({
        username: draft.username.trim(), nickname: draft.nickname.trim(), password: draft.password, role: draft.role, ...membership
      })
    }
    await state.load()
    drawerOpen.value = false
    ElMessage.success(existing ? '用户已更新' : '用户已创建')
  } catch (error) {
    formError.value = toAppError(error).message
    ElMessage.error(formError.value)
  } finally {
    busy.value = false
  }
}

async function resetPassword(user: ManagedUserResource | undefined) {
  if (!user || pendingUserID.value) return
  try {
    const { value } = await ElMessageBox.prompt(
      `输入「${displayName(user)}」的新密码。保存后旧密码失效，该用户需使用新密码登录。`,
      `重置密码：${displayName(user)}`,
      {
        confirmButtonText: '确认重置', cancelButtonText: '取消', type: 'warning',
        inputType: 'password', inputPlaceholder: '至少 8 位；少于 12 位时须包含两类字符',
        inputValidator: value => passwordError(String(value || ''), user.username) || true,
        closeOnClickModal: false
      }
    )
    pendingUserID.value = user.id
    await adminResourcesService.resetUserPassword(user.id, String(value || ''))
    ElMessage.success(`已重置 ${displayName(user)} 的密码`)
  } catch (error) {
    if (error !== 'cancel' && error !== 'close') ElMessage.error(toAppError(error).message)
  } finally {
    pendingUserID.value = ''
  }
}

async function revokeSessions(user: ManagedUserResource | undefined) {
  if (!user || pendingUserID.value) return
  try {
    await ElMessageBox.confirm(
      `将撤销「${displayName(user)}」的全部登录会话，该用户需要重新登录。`,
      `撤销会话：${displayName(user)}`,
      { confirmButtonText: '确认撤销', cancelButtonText: '取消', type: 'warning', closeOnClickModal: false }
    )
    pendingUserID.value = user.id
    await adminResourcesService.revokeUserSessions(user.id)
    ElMessage.success(`已撤销 ${displayName(user)} 的登录会话`)
  } catch (error) {
    if (error !== 'cancel' && error !== 'close') ElMessage.error(toAppError(error).message)
  } finally {
    pendingUserID.value = ''
  }
}

function deleteUser(user: ManagedUserResource | undefined) {
  if (!auth.isAdmin || !user || auth.user?.id === user.id || pendingUserID.value) return
  return confirmDeletion({
    id: user.id,
    title: '删除用户',
    message: `删除「${displayName(user)}」会结束全部登录会话并终止套餐号码绑定。已产生的通话记录会保留。`,
    remove: adminResourcesService.deleteUser,
    refresh: state.load
  })
}
</script>

<template>
  <main class="app-page user-management">
    <PageHeader :title="t('resources.users.title')" subtitle="管理账号、查看套餐和处理登录安全。">
      <template #actions>
        <el-button v-if="auth.isAdmin" type="primary" @click="openCreate">新建用户</el-button>
        <RefreshButton :loading="state.loading.value" @click="state.load" />
      </template>
    </PageHeader>

    <ErrorState
      v-if="state.error.value"
      class="users-error"
      :message="state.error.value.message"
      :status-code="state.error.value.status"
      :last-success-at="state.lastOkAt.value"
      @retry="state.load"
    />

    <section class="users-panel ui-card" aria-label="用户列表">
      <div class="users-toolbar">
        <div class="user-filters">
          <el-input v-model="search" clearable :prefix-icon="Search" aria-label="搜索用户" placeholder="搜索用户名、昵称或账号 ID" />
          <el-select v-model="roleFilter" aria-label="按角色筛选" placeholder="全部角色">
            <el-option value="" label="全部角色" />
            <el-option value="admin" label="管理员" />
            <el-option value="member" label="普通用户" />
          </el-select>
          <el-select v-model="statusFilter" aria-label="按状态筛选" placeholder="全部状态">
            <el-option value="" label="全部状态" />
            <el-option value="active" label="可登录" />
            <el-option value="disabled" label="已停用" />
          </el-select>
        </div>
        <span class="users-count" aria-live="polite">
          {{ hasFilters ? `显示 ${visibleUsers.length} / ${state.items.value.length} 个用户` : t('resources.users.count', { count: state.items.value.length }) }}
        </span>
      </div>

      <ListSkeleton v-if="state.loading.value && !state.items.value.length" :rows="4" />
      <div v-else-if="!visibleUsers.length" class="users-empty">
        <EmptyState
          compact
          :title="hasFilters ? '没有匹配的用户' : t('resources.users.empty')"
          :subtitle="hasFilters ? '可清空搜索或调整筛选条件。' : t('resources.users.emptyHint')"
        />
        <el-button v-if="hasFilters" text type="primary" @click="resetFilters">重置筛选</el-button>
      </div>
      <table v-else class="users-table" role="table" aria-label="用户管理">
        <colgroup>
          <col class="col-account" />
          <col class="col-role" />
          <col class="col-status" />
          <col class="col-plan" />
          <col class="col-incoming" />
          <col class="col-login" />
          <col v-if="auth.isAdmin" class="col-actions" />
        </colgroup>
        <thead>
          <tr role="row">
            <th scope="col">用户</th>
            <th scope="col">角色</th>
            <th scope="col">状态</th>
            <th scope="col">套餐</th>
            <th scope="col">接听号码</th>
            <th scope="col">最近登录</th>
            <th v-if="auth.isAdmin" scope="col" class="actions-heading">操作</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="user in visibleUsers" :key="user.id" role="row">
            <td class="user-identity" role="cell">
              <strong :title="displayName(user)">{{ displayName(user) }}</strong>
              <small v-if="displayName(user) !== user.username">@{{ user.username }}</small>
              <small v-if="auth.user?.id === user.id" class="current-account">当前账号</small>
            </td>
            <td class="user-role" role="cell">
              {{ roleLabel(user) }}
              <small v-if="user.enterprise_id" class="enterprise-name">{{ enterpriseNames.get(user.enterprise_id) || user.enterprise_id }}</small>
              <small v-if="user.department_id" class="enterprise-name">{{ departmentLabels.get(user.department_id) }}</small>
            </td>
            <td class="user-status" role="cell">
              <span class="account-status" :class="{ 'is-disabled': user.disabled }">{{ user.disabled ? '已停用' : '可登录' }}</span>
            </td>
            <td class="user-plan" role="cell" data-label="套餐">
              <template v-if="user.plan">
                <strong :title="user.plan.name">{{ user.plan.name }}</strong>
                <small>{{ user.plan.pending ? `${user.plan.starts_on} 生效` : `已绑定 ${user.plan.number_count} 个号码` }}</small>
              </template>
              <span v-else>{{ user.role === 'admin' ? '—' : '未开通' }}</span>
            </td>
            <td class="user-incoming" role="cell" data-label="接听号码">
              <ul
                v-if="user.plan?.incoming_numbers?.length"
                class="incoming-numbers"
                :class="{ 'has-scroll': user.plan.incoming_numbers.length > 4 }"
                :tabindex="user.plan.incoming_numbers.length > 4 ? 0 : undefined"
                :aria-label="`${displayName(user)}的接听号码`"
              >
                <li v-for="number in user.plan.incoming_numbers" :key="number">{{ number }}</li>
              </ul>
              <span v-else>—</span>
            </td>
            <td class="user-login" role="cell" data-label="最近登录">
              <time v-if="user.last_login_at" :datetime="user.last_login_at">{{ displayDate(user.last_login_at) }}</time>
              <span v-else>暂无记录</span>
            </td>
            <td v-if="auth.isAdmin" class="user-actions" role="cell">
              <div class="user-action-group">
                <el-button v-if="user.role === 'member'" plain type="primary" :disabled="user.disabled" @click="openUserPlan(user)">套餐设置</el-button>
                <el-button v-else plain @click="openEdit(user)">编辑</el-button>
                <el-dropdown trigger="click" placement="bottom-end" @command="(command) => handleUserAction(user, command)">
                  <el-button
                    :icon="MoreFilled"
                    :aria-label="`${displayName(user)} 的更多操作`"
                    :loading="pendingUserID === user.id || deletingID === user.id"
                    class="user-more"
                  />
                  <template #dropdown>
                    <el-dropdown-menu>
                      <el-dropdown-item v-if="user.role === 'member'" command="edit">编辑用户</el-dropdown-item>
                      <el-dropdown-item command="password">重置密码</el-dropdown-item>
                      <el-dropdown-item command="sessions">撤销会话</el-dropdown-item>
                      <el-dropdown-item command="copy-id">复制账号 ID</el-dropdown-item>
                      <el-dropdown-item v-if="auth.user?.id !== user.id" command="delete" divided class="user-delete-item">删除用户</el-dropdown-item>
                    </el-dropdown-menu>
                  </template>
                </el-dropdown>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </section>
  </main>

  <ResourceEditorDrawer
    v-if="auth.isAdmin"
    v-model="drawerOpen"
    :title="editingUser ? `编辑用户 · ${displayName(editingUser)}` : '新建用户'"
    :subtitle="editingUser ? '角色或停用状态变更会立即影响该账号的下次请求。' : '创建普通用户后，可在套餐设置中为其绑定主叫号码。'"
    :busy="busy"
  >
    <p v-if="formError" class="resource-form-error" role="alert">{{ formError }}</p>
    <el-form class="resource-editor-form" label-position="top">
      <el-form-item label="用户名" required>
        <el-input v-model="draft.username" maxlength="64" autocomplete="off" />
      </el-form-item>
      <el-form-item label="昵称">
        <el-input v-model="draft.nickname" maxlength="32" placeholder="选填" autocomplete="off" />
      </el-form-item>
      <el-form-item v-if="!editingUser" label="初始密码" required>
        <el-input v-model="draft.password" type="password" show-password autocomplete="new-password" />
        <p class="resource-form-hint">至少 8 位；少于 12 位时须包含至少两类字符，且不能与用户名相同。</p>
      </el-form-item>
      <el-form-item label="角色" required>
        <el-radio-group v-model="draft.role">
          <el-radio-button value="member">普通用户</el-radio-button>
          <el-radio-button value="admin">管理员</el-radio-button>
        </el-radio-group>
      </el-form-item>
      <el-form-item v-if="draft.role === 'member'" label="所属企业">
        <el-select v-model="draft.enterpriseID" placeholder="不归属企业" clearable :loading="enterprises.loading.value" @change="draft.departmentID = ''">
          <el-option v-for="enterprise in enterprises.items.value" :key="enterprise.id" :label="enterprise.name" :value="enterprise.id" />
        </el-select>
      </el-form-item>
      <el-form-item v-if="draft.role === 'member' && draft.enterpriseID" label="所属部门">
        <el-select v-model="draft.departmentID" aria-label="所属部门" :placeholder="selectedDepartments.length ? '未分配部门' : '该企业暂无部门'" clearable filterable :disabled="!selectedDepartments.length">
          <el-option v-for="department in selectedDepartments" :key="department.id" :label="department.label" :value="department.id" />
        </el-select>
      </el-form-item>
      <el-form-item v-if="draft.role === 'member' && draft.enterpriseID" label="企业角色">
        <el-radio-group v-model="draft.enterpriseRole">
          <el-radio-button value="employee">企业员工</el-radio-button>
          <el-radio-button value="admin">企业管理员</el-radio-button>
        </el-radio-group>
      </el-form-item>
      <el-form-item v-if="editingUser" label="账号状态">
        <el-radio-group v-model="draft.disabled">
          <el-radio-button :value="false">可登录</el-radio-button>
          <el-radio-button :value="true">已停用</el-radio-button>
        </el-radio-group>
      </el-form-item>
    </el-form>

    <section v-if="editingUser" class="resource-editor-section">
      <header><div><strong>账号安全操作</strong><p>密码不会在界面中显示或回显。</p></div></header>
      <div class="user-security-actions">
        <el-button :loading="pendingUserID === editingUser.id" @click="resetPassword(editingUser)">重置密码</el-button>
        <el-button type="danger" plain :loading="pendingUserID === editingUser.id" @click="revokeSessions(editingUser)">撤销全部会话</el-button>
      </div>
    </section>
    <template #actions>
      <el-button type="primary" :loading="busy" @click="saveUser">保存用户</el-button>
    </template>
  </ResourceEditorDrawer>
  <UserPlanDrawer v-if="auth.isAdmin" v-model="planOpen" :user="planUser" @changed="state.load" />
</template>

<style scoped>
.user-management { width: 100%; max-width: 1500px; margin: 0 auto; }
.enterprise-name { display: block; color: var(--ui-text-muted); overflow-wrap: anywhere; }
.users-error { margin-bottom: 14px; }
.users-panel { overflow: hidden; background: var(--ui-surface); }
.users-toolbar { display: flex; align-items: center; justify-content: space-between; gap: 14px; padding: 14px 18px; border-bottom: 1px solid var(--ui-border); }
.user-filters { display: grid; grid-template-columns: minmax(190px, 270px) repeat(2, minmax(104px, 122px)); align-items: center; gap: 8px; }
.users-count { white-space: nowrap; color: var(--ui-text-muted); font-size: 13px; }
.users-table { width: 100%; table-layout: fixed; border-collapse: collapse; text-align: left; font-size: 13px; }
.col-account { width: 17%; }
.col-role { width: 10%; }
.col-status { width: 9%; }
.col-plan { width: 15%; }
.col-incoming { width: 18%; }
.col-login { width: 15%; }
.users-table th { padding: 11px 16px; background: var(--ui-surface-muted); color: var(--ui-text-muted); font-weight: 600; white-space: nowrap; }
.users-table td { height: 63px; box-sizing: border-box; padding: 10px 16px; border-top: 1px solid var(--ui-border-muted); color: var(--ui-text-muted); }
.users-table th:first-child, .users-table td:first-child { padding-left: 18px; }
.users-table th:last-child, .users-table td:last-child { padding-right: 18px; }
.user-identity, .user-plan { overflow: hidden; }
.user-identity strong, .user-plan strong { display: block; overflow: hidden; color: var(--ui-text); text-overflow: ellipsis; white-space: nowrap; }
.user-identity strong { font-size: 14px; font-weight: 650; }
.user-identity small, .user-plan small { display: block; margin-top: 3px; font-size: 12px; }
.incoming-numbers { margin: 0; padding: 0; list-style: none; color: var(--ui-text); font-variant-numeric: tabular-nums; line-height: 1.5; }
.incoming-numbers.has-scroll { max-height: 6em; overflow: auto; }
.user-identity .current-account { color: var(--ui-primary); }
.account-status { display: inline-flex; align-items: center; gap: 6px; padding: 4px 8px; border-radius: var(--ui-radius-pill); color: var(--ui-success); background: var(--ui-success-surface); white-space: nowrap; }
.account-status::before { content: ''; width: 5px; height: 5px; border-radius: 100%; background: currentColor; }
.account-status.is-disabled { color: var(--ui-danger); background: var(--ui-danger-surface); }
.actions-heading { text-align: right; }
.user-action-group { display: flex; justify-content: flex-end; align-items: center; gap: 7px; }
.user-action-group .el-button { min-height: 35px; margin: 0; }
.user-action-group .user-more { width: 36px; padding: 0; }
:global(.user-delete-item) { color: var(--ui-danger); }
.users-empty { padding-bottom: 12px; text-align: center; }
.user-security-actions { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.user-security-actions .el-button { min-height: 44px; margin: 0; }

@media (max-width: 1190px) {
  .users-table th, .users-table td { padding-left: 12px; padding-right: 12px; }
}
@media (max-width: 1060px) {
  .users-table, .users-table tbody { display: block; }
  .users-table colgroup { display: none; }
  .users-table thead { position: absolute; width: 1px; height: 1px; padding: 0; overflow: hidden; clip-path: inset(50%); }
  .users-table tr { display: grid; grid-template-columns: minmax(0, 1fr) minmax(148px, 1fr); gap: 10px 12px; padding: 12px 14px; border-bottom: 1px solid var(--ui-border-muted); }
  .users-table tr:last-child { border-bottom: 0; }
  .users-table td, .users-table td:first-child, .users-table td:last-child { height: auto; padding: 0; border: 0; }
  .user-identity { grid-column: 1; grid-row: 1; align-self: center; }
  .user-actions { grid-column: 2; grid-row: 1; }
  .user-role { grid-column: 1; grid-row: 2; align-self: center; }
  .user-status { grid-column: 2; grid-row: 2; }
  .user-plan { grid-column: 1; grid-row: 3; }
  .user-login { grid-column: 2; grid-row: 3; }
  .user-incoming { grid-column: 1 / -1; grid-row: 4; }
  .users-table td[data-label]::before { content: attr(data-label); display: block; margin-bottom: 4px; color: var(--ui-text-muted); font-size: 12px; font-weight: 600; }
  .user-action-group .el-button { min-height: 44px; }
  .user-action-group .user-more { width: 44px; }
}
@media (max-width: 640px) {
  .users-toolbar { flex-direction: column; align-items: stretch; gap: 8px; padding: 11px 14px; }
  .user-filters { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .user-filters > :first-child { grid-column: 1 / -1; }
}
@media (max-width: 480px) {
  .user-security-actions { grid-template-columns: 1fr; }
}
</style>
