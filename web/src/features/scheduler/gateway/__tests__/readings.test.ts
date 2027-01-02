/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { expect, it } from 'vitest'

import type { Reading } from '../../quality/monitor-data'
import { boundReading, accountStatus, accountMatches } from '../readings'
import type { Row } from '../types'

const fp = '2026-12-30T02:00:00Z'
const dual = '2026-12-30T02:05:00Z'
const until = '2026-12-30T02:50:00Z'
const row: Reading = {
  channel_id: 42,
  name: 'Channel',
  actual_model: 'A',
  status: 'ok',
  mode: 'normal',
  policy_version: 'pelican-final-v2',
  alert: false,
  active: false,
  in_monitoring_window: true,
  score: 0,
  valid_until: until,
  rate: 0.12,
  rate_valid_until: dual,
  rate_change: { from: 0.2, to: 0.12, observed_at: fp },
  fingerprint: 'pass',
  fingerprint_at: fp,
  fingerprint_probe_id: 'old',
  pelican: 'alert',
  pelican_at: dual,
  probe_id: 'new',
  next_fingerprint_at: null,
  next_pelican_at: null,
}
it('keeps a valid final zero but excludes fingerprint, rate change and detail id from before the link', () => {
  const result = boundReading(row, Date.parse(dual), Date.parse(dual))
  expect(result).toMatchObject({
    score: 0,
    fingerprint: null,
    fingerprint_at: null,
    fingerprint_probe_id: null,
    probe_id: 'new',
    rate_change: null,
    rate: null,
  })
  expect(row.fingerprint_probe_id).toBe('old')
  const change = { from: 0.12, to: 0.14, observed_at: until }
  expect(
    boundReading(
      { ...row, rate_change: change },
      Date.parse(fp),
      Date.parse(dual)
    ).rate_change
  ).toBeNull()
  expect(
    boundReading(
      { ...row, rate_change: change },
      Date.parse(fp),
      Date.parse(until)
    ).rate_change
  ).toEqual(change)
  expect(
    boundReading(
      { ...row, policy_version: 'pelican80-fp20-v1' },
      Date.parse(dual),
      Date.parse(dual)
    ).score
  ).toBeNull()
})
it('keeps unresolved alerts in the absence of a new eligible dual test', () => {
  const result = boundReading(
    { ...row, alert: true, mode: 'review' },
    Date.parse(dual) + 1,
    Date.parse(dual) + 1
  )
  expect(result).toMatchObject({
    score: null,
    pelican_at: null,
    pelican: null,
    probe_id: null,
    alert: true,
    mode: 'review',
    status: 'missing',
  })
  expect(boundReading(row, Date.parse(fp), Date.parse(until))).toMatchObject({
    status: 'stale',
    score: null,
  })
})
it.each([
  [{}, 'low'],
  [{ mode: 'review', alert: true }, 'review'],
  [{ score: 1, alert: true }, 'alert'],
  [{ mode: 'watch', score: null }, 'watch'],
  [{ score: null, status: 'missing' }, 'missing'],
  [{ score: null, status: 'stale' }, 'expired'],
  [{ score: 1 }, 'zero'],
  [{ score: null, status: 'stale', in_monitoring_window: false }, 'break'],
])(
  'distinguishes monitoring status %# from a zero target',
  (change, expected) => {
    const entry = {
      entry: { enabled: true },
      link: {},
      lane: { share: 0, reason: 'zero_target' },
      remote: {
        latest: { ...row, rate_change: null, pelican: 'pass', ...change },
      },
    } as Row
    expect(accountStatus(entry)).toBe(expected)
  }
)

it('keeps every incident filter available on a paused account', () => {
  const item = {
    entry: { enabled: true },
    link: {},
    lane: { short_quality: { state: { mode: 'stop' } } },
    remote: { latest: { ...row, mode: 'review', alert: true } },
  } as Row
  expect(accountStatus(item)).toBe('paused')
  for (const filter of ['paused', 'alert', 'review', 'low', 'price']) {
    expect(accountMatches(item, filter)).toBe(true)
  }
  expect(accountMatches(item, 'recovery')).toBe(false)
})

it('keeps shared alerts and scores but uses only a live supplier quote for this V7 key', () => {
  const now = Date.parse(dual)
  const raw = { ...row, alert: true, rate_valid_until: until }
  const local = { channel: 26, scale: 1_000_000 }
  const lane = {
    channel_id: 26,
    cost_micros: 73000,
    cost_status: 'supplier_api',
    cost_until: Date.parse(until) / 1000,
  } as Row['lane']
  const read = (value?: Row['lane']) =>
    boundReading(raw, Date.parse(fp), now, { ...local, lane: value })
  expect(read(lane)).toMatchObject({
    score: 0,
    alert: true,
    rate: 0.073,
    rate_change: null,
    independent_rate_channel: 26,
  })
  for (const change of [
    { channel_id: 27 },
    { cost_status: 'dmit_key_rate' },
    { cost_until: now / 1000 },
  ]) {
    expect(read({ ...lane, ...change } as Row['lane'])).toMatchObject({
      rate: null,
      rate_valid_until: null,
      rate_change: null,
    })
  }
  expect(read().rate).toBeNull()
  expect(boundReading(raw, Date.parse(fp), now)).toMatchObject({
    rate: 0.12,
    rate_change: row.rate_change,
  })
})
