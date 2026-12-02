import { api } from '../stores/auth'

export type VoiceSchedule = {
  pool_id: string
  time_zone: string
  from: string
  until: string
  retry_limit: number
  parallelism: number
}

export type VoiceBatch = VoiceSchedule & {
  id: string
  external_id: string
  enterprise_id: string
  organization: string
  approved_at?: string
  stopped_at?: string
  created_at: string
}

export type VoiceRecipient = {
  id: string
  masked_phone: string
  external_id: string
  status: string
  script?: string
  reason?: string
  answered: boolean
  attempts: number
}

const root = '/admin/ai-voice'
const batchPath = (id: string) => `${root}/batches/${encodeURIComponent(id)}`

export const aiVoice = {
  async list() {
    return (await api.get<{ batches: VoiceBatch[]; ai_available: boolean }>(`${root}/batches`)).data
  },
  async get(id: string) {
    return (await api.get<{ batch: VoiceBatch; items: VoiceRecipient[] }>(batchPath(id))).data
  },
  async approve(id: string, schedule: VoiceSchedule) {
    await api.post(`${batchPath(id)}/approve`, schedule)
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
