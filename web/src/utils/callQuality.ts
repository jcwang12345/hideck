import type { Finding, QualityCall, Review } from '../services/call-quality'

const statuses: Record<string, string> = {
  unprocessed: '待转写', queued: '等待处理', processing: '转写中', ready: '已完成', failed: '转写失败',
  waiting_terminal: '等待终端领取', paused: '已暂停', scheduled: '等待调度', retry: '等待重试', waiting_review: '等待质检',
  suspected: '疑似违规', pass: '通过', not_applicable: '不适用', needs_review: '待复核',
  confirmed: '确认违规', dismissed: '已驳回'
}

export const speakerLabels: Record<string, string> = { agent: '我', remote: '客户' }

export function qualityStatus(status: string) {
  return statuses[status] || '未知状态'
}

export function qualityQueueStatus(call: QualityCall) {
  return qualityStatus(call.queue?.state || call.status)
}

export function qualityDirection(direction: string) {
  return direction === 'inbound' ? '来电' : direction === 'outbound' ? '外呼' : ''
}

export function needsQualityReview(finding: Finding, review?: Review) {
  return ['suspected', 'needs_review'].includes(finding.result) && (!review || review.decision === 'needs_review')
}
