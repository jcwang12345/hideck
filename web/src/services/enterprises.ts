import { api } from '../stores/auth'
import type { AuthUser } from '../types/admin-resources'

export type Enterprise = { id: string; name: string }
export type EnterpriseInvoice = {
  user_id: string
  username: string
  monthly_cents: number
  usage_cents: number
  total_cents: number
  calls: number
  connected_seconds: number
  billed_seconds: number
  call_times?: Array<{ started_at?: string; connected_seconds: number }>
}
export type EnterpriseCallDirection = '' | 'outbound' | 'inbound'
export type EnterpriseActivity = {
  tasks: number
  tasks_dialed: number
  calls: number
  answered: number
  unanswered: number
  connected_seconds: number
  quality_calls: number
  quality_ready: number
  quality_pending: number
  quality_confirmed: number
}
export type EnterpriseDashboard = {
  quality_enabled: boolean
  employees: Array<EnterpriseActivity & {
    user_id: string
    username: string
    enterprise_role: 'admin' | 'employee'
    disabled: boolean
  }>
}
export type CallTask = {
  id: string
  external_id: string
  phone: string
  attempted_at?: string
}

export const enterpriseService = {
  async dashboard(params: { from: string; to: string; direction: EnterpriseCallDirection }) {
    return (await api.get<EnterpriseDashboard>('/enterprise/dashboard', { params })).data
  },
  async list() {
    return (await api.get<{ enterprises: Enterprise[] }>('/admin/enterprises')).data.enterprises
  },
  async save(name: string, id?: string) {
    if (id) await api.patch(`/admin/enterprises/${encodeURIComponent(id)}`, { name })
    else await api.post('/admin/enterprises', { name })
  },
  async remove(id: string) {
    await api.delete(`/admin/enterprises/${encodeURIComponent(id)}`)
  },
  async users() {
    return (await api.get<{ users: AuthUser[] }>('/enterprise/users')).data.users
  },
  async invoices(month: string, user_id: string) {
    return (await api.get<{ invoices: EnterpriseInvoice[] }>('/enterprise/billing', { params: { month, user_id, include_call_times: '1' } })).data.invoices
  }
}

export const callTasksService = {
  async list(params: { date: string; user_id: string; status: string; offset: number }) {
    return (await api.get<{ items: CallTask[]; has_more: boolean }>('/call-tasks', { params })).data
  },
  async importWorkbook(file: File, date: string, user: string) {
    const form = new FormData()
    form.append('file', file)
    form.append('date', date)
    if (user) form.append('user_id', user)
    return (await api.post<{ created: number; existing: number }>('/call-tasks/import', form)).data
  },
  async rotateKey(user_id: string) {
    return (await api.post<{ key: string }>('/call-tasks/import-key', {}, { params: { user_id } })).data.key
  },
  async revokeKey(user_id: string) {
    await api.delete('/call-tasks/import-key', { params: { user_id } })
  }
}
