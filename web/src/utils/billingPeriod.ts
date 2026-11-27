import type { Pricing, Subscription } from '../services/billing'

const dayMs = 86_400_000

function parseDay(value?: string | null): Date | undefined {
  if (!value || !/^\d{4}-\d{2}-\d{2}$/.test(value) || value.startsWith('0000')) return
  const date = new Date(`${value}T00:00:00Z`)
  if (Number.isNaN(date.getTime()) || date.toISOString().slice(0, 10) !== value) return
  return date
}

export function shiftBillingDay(value: string | undefined, days: number) {
  const date = parseDay(value)
  if (!date) return ''
  date.setUTCDate(date.getUTCDate() + days)
  return date.getUTCFullYear() >= 1 && date.getUTCFullYear() <= 9999 ? date.toISOString().slice(0, 10) : ''
}

export function estimatePeriodFee(pricing: Pricing, lineCount: number, firstDay: string, lastDay: string, existing: Subscription[]) {
  const starts = parseDay(firstDay)
  const ends = parseDay(shiftBillingDay(lastDay, 1))
  if (!starts || !ends || starts >= ends || lineCount < 1) return null
  const monthly = pricing.monthly_cents * (pricing.monthly_basis === 'number' ? lineCount : 1)
  const firstMonth = new Date(starts)
  firstMonth.setUTCDate(1)
  let total = 0
  for (let month = firstMonth; month < ends;) {
    const next = new Date(month)
    next.setUTCMonth(next.getUTCMonth() + 1)
    if (pricing.prorate) {
      const days = (Math.min(+ends, +next) - Math.max(+starts, +month)) / dayMs
      const monthDays = (+next - +month) / dayMs
      total += Math.round(monthly * days / monthDays)
    } else {
      const monthDay = month.toISOString().slice(0, 10)
      const hasEarlierMonthlyFee = month < starts && existing.some(item =>
        !item.cancelled && !item.pricing.prorate && item.starts_on < firstDay &&
        (!item.ends_on || (item.ends_on > monthDay && item.ends_on > item.starts_on))
      )
      if (!hasEarlierMonthlyFee) total += monthly
    }
    month = next
  }
  return total
}
