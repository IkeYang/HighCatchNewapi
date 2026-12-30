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

import {
  actual,
  chartDefault,
  delta,
  nextPelicanIndex,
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
  fastX: 20,
  fastN: 1,
  fastCap: 8,
  stopOn: true,
  stopX: 0,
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
