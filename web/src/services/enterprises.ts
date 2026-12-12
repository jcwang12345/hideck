import axios from 'axios'
import { api } from '../stores/auth'
import type { AuthUser } from '../types/admin-resources'

export type EnterpriseDepartment = { id: string; enterprise_id: string; parent_id: string; name: string }
export type Enterprise = { id: string; name: string; departments: EnterpriseDepartment[] }
export type EnterpriseInvoice = {
  user_id: string
  username: string
  usage_cents: number
  calls: number
  connected_seconds: number
  billed_seconds: number
  call_times?: Array<{ started_at?: string; connected_seconds: number; source_number?: string; peer?: string }>
}
export type EnterpriseCallDirection = '' | 'outbound' | 'inbound'
export type EnterpriseActivityFilter = {
  from: string
  to: string
  direction: EnterpriseCallDirection
  duration_gt_10?: boolean
  department_id?: string
}
export type EnterpriseDownloadKind = 'call-records' | 'recordings'
type EnterpriseEmployeeCall = {
  call_id: string
  direction: 'outbound' | 'inbound'
  peer: string
  source_number: string
  status: string
  outcome_kind: string
  answered: boolean
  started_at: string
  duration_seconds: number
}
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
export type EnterpriseEmployeeActivity = EnterpriseActivity & {
  user_id: string
  username: string
  enterprise_role: 'admin' | 'employee'
  department_id?: string
  disabled: boolean
}
type EnterpriseAnswerStats = Pick<EnterpriseActivity, 'calls' | 'answered'>
export type EnterpriseDashboardDay = EnterpriseAnswerStats & { date: string }
export type EnterpriseDashboard = {
  quality_enabled: boolean
  employees: EnterpriseEmployeeActivity[]
  departments?: EnterpriseDepartment[]
  trend?: {
    daily: EnterpriseDashboardDay[]
    previous: EnterpriseAnswerStats
  }
}
export type CallTask = {
  id: string
  external_id: string
  phone: string
  attempted_at?: string
}

export const enterpriseService = {
  async dashboard(params: EnterpriseActivityFilter) {
    return (await api.get<EnterpriseDashboard>('/enterprise/dashboard', { params })).data
  },
  async employeeCallRecords(userID: string, params: EnterpriseActivityFilter & { offset: number }) {
    return (await api.get<{ call_records: EnterpriseEmployeeCall[]; has_more: boolean }>(
      `/enterprise/users/${encodeURIComponent(userID)}/call-records`, { params }
    )).data
  },
  async download(kind: EnterpriseDownloadKind, params: EnterpriseActivityFilter & { user_id?: string[] }) {
    try {
      const response = await api.get<Blob>(`/enterprise/${kind}/export`, {
        params,
        paramsSerializer: { indexes: null },
        responseType: 'blob'
      })
      const expectedType = kind === 'recordings' ? 'application/zip' : 'text/csv'
      if (response.data.type.split(';')[0] !== expectedType) throw new Error('下载响应格式有误，请刷新后重试')
      return response.data
    } catch (err) {
      const response = axios.isAxiosError(err) ? err.response : undefined
      const data: unknown = response?.data
      if (response && data instanceof Blob && data.type.includes('json')) {
        response.data = await data.text().then(value => JSON.parse(value)).catch(() => undefined)
      }
      throw err
    }
  },
  async list() {
    const { data } = await api.get<{ enterprises: Pick<Enterprise, 'id' | 'name'>[]; departments?: EnterpriseDepartment[] }>('/admin/enterprises')
    const departments = new Map<string, EnterpriseDepartment[]>()
    for (const row of data.departments ?? []) {
      if (!departments.has(row.enterprise_id)) departments.set(row.enterprise_id, [])
      departments.get(row.enterprise_id)?.push(row)
    }
    return data.enterprises.map(row => ({ ...row, departments: departments.get(row.id) ?? [] }))
  },
  async save(name: string, id?: string) {
    if (id) await api.patch(`/admin/enterprises/${encodeURIComponent(id)}`, { name })
    else await api.post('/admin/enterprises', { name })
  },
  async remove(id: string) {
    await api.delete(`/admin/enterprises/${encodeURIComponent(id)}`)
  },
  async saveDepartment(enterpriseID: string, input: { name: string; parent_id: string }, id?: string) {
    const url = `/admin/enterprises/${encodeURIComponent(enterpriseID)}/departments`
    if (id) await api.patch(`${url}/${encodeURIComponent(id)}`, input)
    else await api.post(url, input)
  },
  async removeDepartment(enterpriseID: string, id: string) {
    await api.delete(`/admin/enterprises/${encodeURIComponent(enterpriseID)}/departments/${encodeURIComponent(id)}`)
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
