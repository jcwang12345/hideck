import assert from 'node:assert/strict'
import test from 'node:test'
import { estimatePeriodFee, shiftBillingDay } from '../src/utils/billingPeriod'
import type { Pricing, Subscription } from '../src/services/billing'

const pricing: Pricing = {
  monthly_basis: 'user', monthly_cents: 30_000, minute_cents: 60, rounding: 'seconds', prorate: true
}

test('the selected last day is included in the package period', () => {
  assert.equal(shiftBillingDay('2026-11-30', 1), '2026-12-01')
  assert.equal(shiftBillingDay('2026-12-01', -1), '2026-11-30')
  assert.equal(shiftBillingDay('2026-02-30', 1), '')
  assert.equal(estimatePeriodFee(pricing, 1, '2026-11-26', '2026-11-30', []), 5_000)
  assert.equal(estimatePeriodFee(pricing, 8, '2026-11-26', '2026-11-30', []), 5_000)
  assert.equal(estimatePeriodFee(pricing, 1, '2026-11-26', '2026-11-26', []), 1_000)
  assert.equal(estimatePeriodFee(pricing, 1, '2026-11-26', '2026-11-25', []), null)
  assert.equal(estimatePeriodFee(pricing, 1, '2024-02-29', '2024-03-01', []), 2_002)
})

test('non-prorated monthly fees only apply once per user in a calendar month', () => {
  const fullRate: Pricing = { ...pricing, monthly_basis: 'number', prorate: false }
  const prior: Subscription = {
    id: 'old', user_id: 'member', plan_name: '按号包月', pricing: fullRate, starts_on: '2026-11-01', lines: []
  }
  assert.equal(estimatePeriodFee(fullRate, 2, '2026-11-26', '2026-12-02', []), 60_000)
  assert.equal(estimatePeriodFee(fullRate, 2, '2026-11-26', '2026-12-02', [prior]), 30_000)
})
