import assert from 'node:assert/strict'
import { test } from 'node:test'
import { suggestUsRecipientTimezone } from '../src/utils/usRecipientTimezone'

test('recognized single-zone areas suggest the local IANA timezone', () => {
  assert.deepEqual(suggestUsRecipientTimezone('+1 (212) 555-0100'), {
    phone: '+12125550100',
    areaCode: '212',
    state: 'NY',
    timezones: ['America/New_York'],
    recommendedTimezone: 'America/New_York'
  })
  assert.equal(suggestUsRecipientTimezone('001 213 555 0100')?.recommendedTimezone, 'America/Los_Angeles')
  assert.equal(suggestUsRecipientTimezone('689-555-0100')?.recommendedTimezone, 'America/New_York')
  assert.equal(suggestUsRecipientTimezone('602-555-0100')?.recommendedTimezone, 'America/Phoenix')
})

test('cross-zone area codes and daylight-saving exceptions need a choice', () => {
  for (const number of ['+12705550100', '+14485550100']) {
    const result = suggestUsRecipientTimezone(number)
    assert.deepEqual(result?.timezones, ['America/New_York', 'America/Chicago'])
    assert.equal(result?.recommendedTimezone, '')
  }
  const northernArizona = suggestUsRecipientTimezone('+19285550100')
  assert.deepEqual(northernArizona?.timezones, ['America/Phoenix', 'America/Denver'])
  assert.equal(northernArizona?.recommendedTimezone, '')
})

test('Canadian, toll-free, unknown, and incomplete numbers do not auto-fill', () => {
  for (const phone of ['+14165550100', '+18005550100', '+12005550100']) {
    assert.equal(suggestUsRecipientTimezone(phone)?.recommendedTimezone, '')
  }
  assert.equal(suggestUsRecipientTimezone('+442079460958'), null)
  assert.equal(suggestUsRecipientTimezone('+1212'), null)
})
