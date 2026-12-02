import { api } from '../stores/auth'

export type QualityCall = {
  id: string
  username: string
  peer: string
  source_number: string
  direction: string
  started_at: string
  duration_seconds: number
  status: string
  suspected: number
  needs_review: number
}
export type Segment = { id: number; start_ms: number; end_ms: number; role: string; text: string; zh?: string }
export type Finding = {
  rule_id: string; rule_version: number; name: string; kind: 'required' | 'forbidden'; result: string
  start_ms: number; end_ms: number; segment_ids?: number[]; reason: string
}
export type Review = { rule_id: string; decision: string; note?: string; reviewer: string; created_at: string }
export type Rule = {
  id?: string; version?: number; name: string; kind: 'required' | 'forbidden'; direction: string
  window_seconds: number; phrases: string[]; exclusions: string[]; enabled: boolean; semantic?: boolean
}
export type QualityEnterprise = { id: string; name: string; enabled: boolean }
export type QualityDetail = {
  call: QualityCall
  job: { status: string; audio_mode: string; failure?: string; segments?: Segment[]; findings?: Finding[] }
  reviews: Review[]
  semantic_available: boolean
}

const path = (id: string) => `/call-quality/calls/${encodeURIComponent(id)}`
export const callQuality = {
  async list(params: Record<string, string | number | undefined>) {
    return (await api.get<{ calls: QualityCall[]; total: number; transcriber_available: boolean }>('/call-quality/calls', { params })).data
  },
  async details(id: string) {
    return (await api.get<QualityDetail>(path(id))).data
  },
  async audio(id: string, signal: AbortSignal) {
    return (await api.get<Blob>(`${path(id)}/audio`, { responseType: 'blob', signal })).data
  },
  async queue(id: string) { await api.post(`${path(id)}/queue`) },
  async queueSemantic(id: string, rows: Record<number, string>) {
    await api.post(`${path(id)}/semantic`, { rows, confirmed: true })
  },
  async review(id: string, rule_id: string, decision: string, note: string) {
    await api.post(`${path(id)}/reviews`, { rule_id, decision, note })
  },
  async rules() { return (await api.get<{ rules: Rule[]; semantic_available: boolean }>('/call-quality/rules')).data },
  async save(rule: Rule) { await api.put('/call-quality/rules', rule) },
  async enterprises() { return (await api.get<{ enterprises: QualityEnterprise[] }>('/call-quality/enterprises')).data.enterprises },
  async grant(id: string, enabled: boolean) { await api.put(`/call-quality/enterprises/${encodeURIComponent(id)}`, { enabled }) }
}
