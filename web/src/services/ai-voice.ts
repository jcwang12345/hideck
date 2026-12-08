import { api } from '../stores/auth'

export type VoiceSchedule = { starts_at: string }

export type VoiceBatch = {
  id: string
  external_id: string
  batch_date: string
  title?: string
  enterprise_id: string
  user_id?: string
  username?: string
  created_by?: string
  organization: string
  starts_at?: string
  approved_at?: string
  stopped_at?: string
  created_at: string
}

export type ManualVoiceBatch = {
  external_id: string
  enterprise_id: string
  user_id?: string
  batch_date: string
  contact_authorized: boolean
  organization: string
  callback: string
  items: {
    external_id: string
    phone: string
    name: string
    health_condition?: string
    scene: 'appointment' | 'follow_up' | 'service' | 'class_reminder'
    course_name?: string
    class_starts_at?: string
  }[]
}

export type VoiceRecipient = {
  id: string
  masked_phone: string
  external_id: string
  status: string
  course_name?: string
  class_starts_at?: string
  script?: string
  script_body?: string
  reason?: string
  answered: boolean
  attempts: number
}

const root = '/admin/ai-voice'
const batchPath = (id: string) => `${root}/batches/${encodeURIComponent(id)}`

export const aiVoice = {
  async create(input: ManualVoiceBatch) {
    return (await api.post<{ batch: VoiceBatch }>(`${root}/batches`, input)).data.batch
  },
  async list() {
    return (await api.get<{ batches: VoiceBatch[]; ai_available: boolean }>(`${root}/batches`)).data
  },
  async get(id: string) {
    return (await api.get<{ batch: VoiceBatch; items: VoiceRecipient[] }>(batchPath(id))).data
  },
  async approve(id: string, schedule: VoiceSchedule) {
    await api.post(`${batchPath(id)}/approve`, schedule)
  },
  async generate(id: string) {
    await api.post(`${batchPath(id)}/generate`)
  },
  async editScript(id: string, recipient: string, text: string) {
    await api.put(`${batchPath(id)}/script/${encodeURIComponent(recipient)}`, { text })
  },
  async stop(id: string) {
    await api.post(`${batchPath(id)}/stop`)
  },
  async reject(id: string, item: string) {
    await api.post(`${batchPath(id)}/reject/${encodeURIComponent(item)}`)
  },
  async preview(id: string, item: string) {
    return (await api.get<Blob>(`${batchPath(id)}/audio/${encodeURIComponent(item)}`, { responseType: 'blob' })).data
  },
  async configure(enterprise: string, organization: string, callback: string) {
    const { data } = await api.put<{ key: string }>(`${root}/integrations/${encodeURIComponent(enterprise)}`, { organization, callback })
    return data.key
  }
}
