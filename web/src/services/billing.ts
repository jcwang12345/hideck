import { api } from '../stores/auth'

export type Pricing = {
  monthly_basis: 'user' | 'number'
  monthly_cents: number
  minute_cents: number
  rounding: 'seconds' | 'ceil_minute'
  exclusive: boolean
  prorate: boolean
}

export type BillingPlan = {
  id: string
  enabled: boolean
  version: number
  terms: { name: string; pricing: Pricing }
}

export type BillingLine = { pool_id: string; number_id: string; number?: string; label?: string }

export type Subscription = {
  id: string
  user_id: string
  plan_name: string
  plan_id?: string
  plan_version?: number
  pricing: Pricing
  starts_on: string
  ends_on?: string
  cancelled?: boolean
  has_usage?: boolean
  lines: BillingLine[]
}

type SubscriptionInput = { plan_id?: string; name?: string; pricing?: Pricing; starts_on: string; ends_on: string; lines: BillingLine[] }

export type SubscriptionStatement = Subscription & {
  username: string
  status: 'active' | 'pending' | 'ended' | 'cancelled'
  monthly_cents: number
  usage_cents: number
}

export type CallBilling = {
  plan_name: string
  source_number: string
  peer: string
  call_id: string
  connected_seconds: number
  billed_seconds: number
  charge_cents: number
  ended_at?: string
}

type InvoiceFee = { plan_name: string; starts_on: string; ends_on: string; quantity: number; fee_cents: number }

export type BillingInvoice = {
  month: string
  user_id: string
  username: string
  monthly_cents: number
  usage_cents: number
  total_cents: number
  fees: InvoiceFee[]
  calls: CallBilling[]
}

export const newPricing = (): Pricing => ({
  monthly_basis: 'user', monthly_cents: 0, minute_cents: 0, rounding: 'seconds', exclusive: false, prorate: true
})

export function cny(cents: number) {
  return new Intl.NumberFormat('zh-CN', { style: 'currency', currency: 'CNY' }).format(cents / 100)
}

export function billingToday() {
  const parts = new Intl.DateTimeFormat('en', { timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit' })
    .formatToParts(new Date())
  return ['year', 'month', 'day'].map(part => parts.find(value => value.type === part)?.value).join('-')
}

const enc = encodeURIComponent

export const billingService = {
  async plans() {
    return (await api.get<{ plans: BillingPlan[] }>('/billing/plans')).data.plans
  },
  async savePlan(input: { name: string; pricing: Pricing; enabled: boolean }, id = '') {
    const response = id
      ? await api.patch<{ plan: BillingPlan }>(`/billing/plans/${enc(id)}`, input)
      : await api.post<{ plan: BillingPlan }>('/billing/plans', input)
    return response.data.plan
  },
  async subscriptions(userID: string) {
    return (await api.get<{ subscriptions: Subscription[] }>(`/billing/users/${enc(userID)}`)).data.subscriptions
  },
  async subscriptionStatements(month: string) {
    return (await api.get<{ subscriptions: SubscriptionStatement[] }>('/billing/subscriptions', { params: { month } })).data.subscriptions
  },
  async assign(userID: string, input: SubscriptionInput) {
    await api.post(`/billing/users/${enc(userID)}`, input)
  },
  async updateSubscription(userID: string, subscription: string, input: SubscriptionInput) {
    await api.patch(`/billing/users/${enc(userID)}/subscriptions/${enc(subscription)}`, input)
  },
  async deleteSubscription(userID: string, subscription: string) {
    await api.delete(`/billing/users/${enc(userID)}/subscriptions/${enc(subscription)}`)
  },
  async end(userID: string, subscription: string, endsOn: string) {
    await api.post(`/billing/users/${enc(userID)}/subscriptions/${enc(subscription)}/end`, { ends_on: endsOn })
  },
  async invoices(month: string, userID = '') {
    return (await api.get<{ invoices: BillingInvoice[] }>('/billing/invoices', { params: { month, user_id: userID || undefined } })).data.invoices
  },
  async exportInvoices(month: string, userID = '') {
    return (await api.get<Blob>('/billing/invoices', {
      params: { month, user_id: userID || undefined, format: 'csv' }, responseType: 'blob'
    })).data
  }
}
