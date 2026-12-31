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

import { replayCsv } from '../replay-csv'
import {
  actual,
  locatePlan,
  compareTargets,
  chartDefault,
  chartInterval,
  delta,
  nextPelicanIndex,
  nextAnomalyIndex,
  roundPageSize,
  episodes,
  points,
  windowOf,
} from '../series'
import { policySchema, type Lane, type Round, type State } from '../types'

const p = {
  alpha: 0.5,
  up: 0.7,
  y0: 2,
  y50: 10,
  y80: 35,
  y90: 75,
  top: 95,
  fastOn: true,
  fastX: 20 as const,
  fastN: 1,
  fastCap: 8,
  stopOn: true,
  stopX: 0 as const,
  stopN: 5,
  openN: 2,
  step: 50,
}
function lane(h: number | undefined, entered = false): Lane {
  const state: State = {
    x: 100,
    h,
    mode: 'live',
    entered,
    why: 'normal',
    bad: 0,
    fast: 0,
    good: 1,
  }
  if (h == null) state.mode = 'unknown'
  if (h === 0) Object.assign(state, { x: 0, mode: 'stop', bad: 2, good: 0 })
  return {
    id: 'A',
    observed: true,
    current: state,
    adjusted: state,
    total: 0,
    sent: 0,
  }
}
function rounds(...lanes: Lane[]): Round[] {
  return lanes.map((l, i) => ({
    at: Date.UTC(2026, 0, 1, 2, i * 5),
    lanes: [l],
  }))
}

it('bounds the detail table for large pools and keeps twelve rounds for a single account', () => {
  expect(roundPageSize(10, '')).toBe(2)
  expect(roundPageSize(10, 'A')).toBe(12)
  expect(roundPageSize(40, '')).toBe(1)
  expect(roundPageSize(0, '')).toBe(12)
})

it('shows a measured weight when a retired account has no plan or target share', () => {
  const expired = { ...lane(undefined), id: 'retired' }
  const zero = lane(0)
  expect(chartDefault(rounds(expired, zero), '')).toEqual({
    focus: 'A',
    metric: 'h',
  })
  expect(chartDefault(rounds(expired, zero), 'retired').focus).toBe('retired')
})

it('keeps a measured zero target and prefers the requested account', () => {
  const zero = lane(0)
  zero.adjusted.p = 0
  const second = { ...lane(50), id: 'B' }
  expect(chartDefault(rounds(second, zero), '')).toEqual({
    focus: 'A',
    metric: 'p',
  })
  expect(chartDefault(rounds(second, zero), 'B').metric).toBe('h')
})

it('accepts a real zero threshold and rejects mixed scopes, unsorted nodes and fractional counters', () => {
  expect(policySchema.parse(p).stopX).toBe(0)
  for (const patch of [
    { y80: 76 },
    { alpha: 0.123 },
    { fastN: 2.5 },
    { data_id: 'private' },
    { top: 90 },
    { step: 0 },
    { fastOn: 1 },
  ]) {
    expect(policySchema.safeParse({ ...p, ...patch }).success).toBe(false)
  }
})

it('keeps missing dispatch evidence distinct from a measured zero and never renormalizes the highlighted account', () => {
  const l = lane(50)
  l.adjusted = { ...l.adjusted, p: 17.647058823529413 }
  l.current = { ...l.current, p: 30 }
  expect(actual(l)).toBeUndefined()
  expect(actual({ ...l, total: -1 })).toBeUndefined()
  expect(actual({ ...l, total: 8 })).toBe(0)
  expect(delta(l)).toBeCloseTo(-12.352941176, 8)
  expect(points(rounds(l), 'A', 'p', 0)[0].next).toBe(l.adjusted.p)
  expect(delta({ ...l, current: lane(undefined).current })).toBeUndefined()
})

it('separates reopen and full recovery and treats an evidence gap as an interruption', () => {
  const rows = rounds(
    lane(100),
    lane(8),
    lane(0, true),
    lane(0),
    lane(50),
    lane(100),
    lane(0, true),
    lane(undefined)
  )
  const events = episodes(rows, 'A')
  expect(events).toHaveLength(2)
  expect(events[0]).toMatchObject({ start: 1, stop: 2, open: 4, full: 5 })
  expect(events[1]).toMatchObject({ start: 6, stop: 6, lost: 7 })
  expect(events[1].open).toBeUndefined()
  expect(episodes(rows, 'B')).toEqual([])
})

it('preserves the selected point and pause when graphing 7 days without reducing the event series', () => {
  const rows = rounds(...Array.from({ length: 2016 }, () => lane(100)))
  rows[555].lanes = [lane(0, true)]
  const chart = points(rows, 'A', 'h', 701)
  expect(chart.map((r) => r.index)).toEqual(
    expect.arrayContaining([555, 556, 701, 2015])
  )
  expect(chart.length).toBeLessThan(rows.length)
  expect(windowOf(168, Date.UTC(2026, 0, 8))).toEqual({
    from: '2026-01-01T00:00:00.000Z',
    to: '2026-01-08T00:00:00.000Z',
  })
})

it('skips fingerprint and alert updates when jumping to the next Pelican result', () => {
  const rows = rounds(
    lane(0, true),
    { ...lane(0), observed: false, fp_observed: true },
    { ...lane(0), observed: false, state_observed: true },
    { ...lane(100), id: 'B' },
    lane(50)
  )
  expect(nextPelicanIndex(rows, '', 0)).toBe(3)
  expect(nextPelicanIndex(rows, 'A', 0)).toBe(4)
  expect(nextPelicanIndex(rows, 'A', 4)).toBe(-1)
  expect(episodes(rows.slice(0, 3), 'A')[0]).toMatchObject({
    lastBad: 0,
    stop: 0,
  })
})

it('counts a pause carried across a gap only at its original entry', () => {
  const rows = rounds(lane(0, true), lane(undefined), lane(0), lane(50))
  const events = episodes(rows, 'A')
  expect(events).toHaveLength(2)
  expect(events[0]).toMatchObject({ stop: 0, lost: 1, continued: false })
  expect(events[1]).toMatchObject({ stop: 2, open: 3, continued: true })
})

it('locates the next new anomaly, never a carried score or repeated warning', () => {
  const rows = rounds(
    lane(100),
    { ...lane(0), observed: false },
    { ...lane(100), observed: false, fp_observed: true, fingerprint: false },
    lane(0),
    { ...lane(0), id: 'B' }
  )
  expect(nextAnomalyIndex(rows, 'A', 0)).toBe(2)
  expect(nextAnomalyIndex(rows, 'A', 2)).toBe(3)
  expect(nextAnomalyIndex(rows, 'A', 3)).toBe(-1)
  expect(nextAnomalyIndex(rows, '', 3)).toBe(4)
})

it('preserves a one-probe drop and the return to full weight during downsampling', () => {
  const rows = rounds(...Array.from({ length: 2016 }, () => lane(100)))
  rows[51].lanes = [lane(8)]
  rows[53].lanes = [lane(95)]
  const indexes = points(rows, 'A', 'h', 0).map((p) => p.index)
  expect(indexes).toEqual(expect.arrayContaining([51, 52, 53, 54]))
})

it('shows the account with a genuine decline when the group also contains a longer healthy trace', () => {
  const healthy = { ...lane(100), id: 'healthy' }
  const paused = { ...lane(0, true), id: 'paused' }
  const rows = [
    { at: 1, lanes: [healthy] },
    { at: 2, lanes: [healthy, paused] },
  ]
  expect(chartDefault(rows, '')).toEqual({ focus: 'paused', metric: 'h' })
  expect(chartDefault(rows, 'healthy')).toEqual({
    focus: 'healthy',
    metric: 'h',
  })
})

it('integrates risk over actual active intervals with a full denominator and a clipped sync boundary', () => {
  const pair = (bad: number, after: number, active = true) => {
    const a = lane(0),
      b = lane(100)
    a.in_monitoring_window = active
    b.in_monitoring_window = active
    a.current = { ...a.current, p: bad }
    b.current = { ...b.current, p: 100 - bad }
    a.adjusted = { ...a.adjusted, p: after }
    b.adjusted = { ...b.adjusted, p: 100 - after }
    return [a, { ...b, id: 'B' }]
  }
  const missing = pair(15, 4)
  delete missing[1].adjusted.p
  const rows = [
    { at: 10, lanes: pair(20, 10) },
    { at: 12, lanes: pair(5, 0) },
    { at: 18, lanes: missing },
    { at: 20, lanes: pair(50, 20, false) },
    { at: 25, lanes: pair(50, 20) },
  ]
  const measured = compareTargets(rows, 19)
  expect(measured).toMatchObject({ covered: 8, low: 8, peak: 10, peakIndex: 0 })
  expect(measured.before).toBe(8.75)
  expect(measured.after).toBe(2.5)
  expect(compareTargets(rows, 26).covered).toBe(9)
  expect(compareTargets(rows, 26).peakIndex).toBe(4)
})

it('distinguishes a zero share from missing comparisons and skips clean periods for low-score averages', () => {
  const a = lane(100)
  a.in_monitoring_window = true
  a.current.p = 100
  const stats = compareTargets([{ at: 10, lanes: [a] }], 30)
  expect(stats.covered).toBe(20)
  expect(stats.low).toBe(0)
  expect(stats.after).toBeUndefined()
  expect(stats.before).toBeUndefined()
  expect(compareTargets([{ at: 20, lanes: [a] }], 10).peak).toBeUndefined()
})

it('zooms around the cursor with the exact adjacent steps and original round indices', () => {
  const rows = rounds(...Array.from({ length: 50 }, () => lane(100)))
  const middle = chartInterval(rows, 26, true)
  expect(middle).toMatchObject({
    start: rows[20].at,
    end: rows[32].at,
    left: 19,
    right: 34,
  })
  expect(chartInterval(rows, 0, true)).toMatchObject({
    left: 0,
    start: rows[0].at,
    end: rows[12].at,
  })
  expect(chartInterval(rows, 49, true)).toMatchObject({
    end: rows[49].at,
    right: 50,
  })
  expect(chartInterval(rows, 26, false)).toMatchObject({ left: 0, right: 50 })
  expect(rows).toHaveLength(50)
})

it('keeps gaps for a changed roster and measured placements that fall between sampled points', () => {
  const rows = rounds(...Array.from({ length: 2016 }, () => lane(100)))
  rows[55].lanes = []
  rows[57].lanes[0].total = 4
  rows[57].lanes[0].sent = 2
  const chart = points(rows, 'A', 'p', 0)
  expect(chart.find((r) => r.index === 55)).toBeDefined()
  expect(chart.find((r) => r.index === 57)?.actual).toBe(50)
  expect(chart.find((r) => r.index === 58)).toBeDefined()
})

it('marks uncertainty about upstream clearance on a recovered episode', () => {
  const held = lane(0)
  held.adjusted = { ...held.adjusted, why: 'clearance_unknown', x: 100 }
  const records = rounds(lane(0, true), held, lane(50), lane(100))
  expect(episodes(records, 'A')[0]).toMatchObject({
    stop: 0,
    open: 2,
    full: 3,
    clearanceUnknown: true,
  })
  expect(episodes(records, 'A', 'current')[0].clearanceUnknown).toBeFalsy()
})

it('exports the whole frozen model pool without source identifiers, sessions or invented zeroes', () => {
  const left = {
    ...lane(0, true),
    id: '=private',
    fp_observed: true,
    fingerprint: false,
    pelican: false,
    alert: true,
  }
  left.adjusted = { ...left.adjusted, p: 0 }
  const right = { ...lane(undefined), id: 'tenant-private', observed: false }
  const data = {
    data_id: 'private-window',
    version: 3,
    source: 'lab_estimate',
    synced_ms: 12,
    from_ms: 1,
    to_ms: 100,
    duplicates: 0,
    unmapped: 2,
    valid: 1,
    unknown: 1,
    gaps: [],
    accounts: [left, right].map((v, i) => ({
      id: v.id,
      account_id: 'secret-account',
      channel_id: i + 1,
      actual_model: '@private-model',
      historical: false,
    })),
  }
  const result = {
    data_id: data.data_id,
    digest: 'private-digest',
    seq: 1,
    gaps: [],
    rows: [{ at: 10, lanes: [left, right] }],
    moves: [{ session: 'private-session', from: 1, to: 2, eligible_ms: 3 }],
  }
  const lines = replayCsv(data, result, p, 'F', 2)
  expect(lines).toHaveLength(3)
  expect(lines.join('')).not.toMatch(/private|secret|tenant/)
  const read = (row: string) => row.trim().slice(1, -1).split('","')
  const row = (i: number) =>
    Object.fromEntries(read(lines[0]).map((key, j) => [key, read(lines[i])[j]]))
  expect(row(1)).toMatchObject({
    source: 'lab_estimate',
    pool: 'F',
    model: 'M2',
    lane: 'L1',
    at_ms: '10',
    current_x: '0',
    adjusted_p: '0',
    actual_pct: '',
    alert: 'true',
    alpha: '0.5',
  })
  expect(row(2)).toMatchObject({
    lane: 'L2',
    adjusted_p: '',
    adjusted_h: '',
    observed: 'false',
    alert: '',
  })
  expect(
    replayCsv(data, { ...result, data_id: 'mismatch' }, p, 'F', 2)
  ).toEqual([])
})

it('exports first placements with the overlap subset and omits plan identifiers', () => {
  const data = {
    data_id: 'frozen',
    version: 5,
    source: 'dmit_v2',
    synced_ms: 110,
    from_ms: 1,
    to_ms: 110,
    duplicates: 0,
    unmapped: 0,
    valid: 1,
    unknown: 0,
    gaps: [],
    accounts: [
      {
        id: 'A',
        account_id: 'private-account',
        channel_id: 12,
        actual_model: 'private-model',
        historical: false,
      },
    ],
  }
  const rows: Round[] = [
    {
      at: 10,
      plan_id: 'private-target',
      lanes: [{ ...lane(100), sent: 4, total: 10 }],
      overlap: [
        {
          id: 'A',
          sent: 2,
          plan_id: 'private-one',
          first_ms: 13,
          last_ms: 22,
          routing_version: 1,
          plan_at_ms: 1,
        },
        {
          id: 'A',
          sent: 1,
          plan_id: 'private-two',
          first_ms: 40,
          last_ms: 40,
          routing_version: 2,
          plan_at_ms: 2,
        },
        {
          sent: 1,
          plan_id: 'private-one',
          first_ms: 35,
          last_ms: 35,
          routing_version: 1,
          plan_at_ms: 1,
        },
      ],
    },
  ]
  const lines = replayCsv(
    data,
    { data_id: 'frozen', digest: 'sample', seq: 1, gaps: [], rows },
    p,
    'K',
    1
  )
  const [keys, values] = lines.map((line) =>
    line.trim().slice(1, -1).split('","')
  )
  expect(lines.join('')).not.toMatch(/private/)
  expect(
    Object.fromEntries(keys.map((key, i) => [key, values[i]]))
  ).toMatchObject({
    actual_pct: '40',
    actual_sent: '4',
    actual_total: '10',
    overlap_sent: '3',
  })
})

it('links a placement to the exact handover row without borrowing a later plan', () => {
  const rows = rounds(lane(100), lane(100), lane(100))
  rows[0].plan_id = 'outgoing'
  rows[1].plan_id = 'incoming'
  const at = rows[1].at + 20
  rows[1].overlap = [
    {
      id: 'A',
      plan_id: 'outgoing',
      plan_at_ms: rows[0].at,
      routing_version: 1,
      sent: 1,
      first_ms: at,
      last_ms: at,
    },
  ]
  rows[2].plan_id = 'next'
  expect(locatePlan(rows, { id: 'outgoing', at })).toBe(1)
  expect(locatePlan(rows, { id: 'outgoing', at: rows[0].at })).toBe(0)
  expect(locatePlan(rows, { id: 'next', at })).toBeUndefined()
  expect(locatePlan(rows, { id: 'absent', at })).toBeUndefined()
})
