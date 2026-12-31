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
import type { Account, Lane, Round, PlanReference } from './types'

// Prefer the exact placement interval over a previous row where the same
// plan was the target. Never seek into evidence after the selected event.
export function locatePlan(rows: Round[], linked: PlanReference) {
  for (let i = rows.length - 1; i >= 0; i--) {
    const row = rows[i]
    if (row.at > linked.at) continue
    if (
      row.plan_id === linked.id ||
      row.overlap?.some(
        (part) =>
          part.plan_id === linked.id &&
          part.first_ms <= linked.at &&
          linked.at <= part.last_ms
      )
    ) {
      return i
    }
  }
  return undefined
}

export function label(account: Account) {
  if (
    account.channel_id >= 1_000_000_000 &&
    /^(mon-[a-f0-9]{10}|DMIT-\d+-[a-f0-9]{6})$/.test(account.account_id)
  ) {
    return [account.account_id, account.actual_model].join(' → ')
  }
  const id = [
    account.account_id,
    account.channel_id ? `#${account.channel_id}` : '',
  ]
    .filter(Boolean)
    .join(' · ')
  const revision = account.id.length > 6 ? account.id.slice(0, 6) : ''
  return [
    [id || account.id, revision].filter(Boolean).join(' · '),
    account.actual_model,
  ]
    .filter(Boolean)
    .join(' → ')
}

export function actual(lane: Lane) {
  return lane.total > 0 ? (100 * lane.sent) / lane.total : undefined
}

export function delta(lane: Lane) {
  if (lane.adjusted.p == null || lane.current.p == null) return undefined
  return lane.adjusted.p - lane.current.p
}

export type Episode = {
  id: string
  start: number
  before: boolean
  stop?: number
  continued?: boolean
  clearanceUnknown?: boolean
  lastBad?: number
  firstBad?: number
  open?: number
  full?: number
  feasible?: number
  firstSent?: number
  lost?: number
  next?: number
}

// Indices always refer to the original ordered server timeline (never the chart sample).
export function episodes(
  rows: Round[],
  focus: string,
  side: 'current' | 'adjusted' = 'adjusted'
) {
  const all: Episode[] = []
  const ongoing = new Map<string, Episode>()
  const firstBad = new Map<string, number>()
  const seen = new Set<string>()
  rows.forEach((row, i) => {
    const present = new Set(row.lanes.map((l) => l.id))
    for (const [id, event] of ongoing) {
      if (!present.has(id)) {
        event.lost = i
        ongoing.delete(id)
        firstBad.delete(id)
      }
    }
    for (const lane of row.lanes) {
      const id = lane.id
      if (focus && focus !== id) continue
      const s = lane[side]
      let event = ongoing.get(id)
      if (!s || s.mode === 'unknown' || s.h == null) {
        if (event) event.lost = i
        ongoing.delete(id)
        firstBad.delete(id)
        continue
      }
      if (!s.bad) firstBad.delete(id)
      else if (!firstBad.has(id)) firstBad.set(id, i)
      if (s.entered && event?.stop != null) {
        event.next = i
        ongoing.delete(id)
        event = undefined
      }
      const previous = !seen.has(id) && !lane.observed
      seen.add(id)
      if (!event && s.h < 100) {
        event = { id, start: i, before: previous }
        all.push(event)
        ongoing.set(id, event)
      }
      if (!event) continue
      if (s.why === 'clearance_unknown') event.clearanceUnknown = true
      if (lane.observed && s.x != null && s.x < 100) event.lastBad = i
      if (s.mode === 'stop' && event.stop == null) {
        event.stop = i
        // A pause can survive an expired score or a night without probes.
        // Only the server can identify a fresh transition into stop.
        event.continued = !s.entered
        if (s.entered) event.firstBad = firstBad.get(id)
      }
      if (event.stop != null && s.h > 0) {
        event.open ??= i
        if (s.feasible != null && s.feasible > 0) event.feasible ??= i
        if (lane.total > 0 && lane.sent > 0) event.firstSent ??= i
      }
      if (s.h === 100) {
        event.full = i
        ongoing.delete(id)
      }
    }
  })
  return all
}

export type Metric =
  | 'x'
  | 'c'
  | 'h'
  | 's'
  | 'p'
  | 'feasible'
  | 'share'
  | 'delta'

// Keep whole rounds together while bounding table work during slider updates.
export function roundPageSize(accounts: number, focus: string) {
  if (focus || accounts <= 2) return 12
  return Math.max(1, Math.floor(24 / accounts))
}

export function nextPelicanIndex(rows: Round[], focus: string, index: number) {
  for (let i = index + 1; i < rows.length; i++) {
    if (rows[i].lanes.some((l) => l.observed && (!focus || l.id === focus))) {
      return i
    }
  }
  return -1
}

export function isAnomaly(lane: Lane) {
  return (
    (lane.observed && lane.adjusted.x != null && lane.adjusted.x < 100) ||
    (lane.fp_observed && lane.fingerprint === false)
  )
}

export function nextAnomalyIndex(rows: Round[], focus: string, index: number) {
  for (let i = index + 1; i < rows.length; i++) {
    if (rows[i].lanes.some((l) => (!focus || l.id === focus) && isAnomaly(l))) {
      return i
    }
  }
  return -1
}

export function chartDefault(rows: Round[], selected: string) {
  // Prefer a trace with evidence, then one with a genuine drop. Account
  // highlighting is local to the chart and never changes the request body.
  const traces = new Map<
    string,
    { share: boolean; low: number; points: number }
  >()
  for (const row of rows) {
    for (const lane of row.lanes) {
      if (selected && selected !== lane.id) continue
      const trace = traces.get(lane.id) ?? { share: false, low: 101, points: 0 }
      trace.share ||=
        lane.adjusted.p != null || lane.current.p != null || lane.total > 0
      const h = lane.current.h ?? lane.adjusted.h
      if (h != null) {
        trace.points++
        trace.low = Math.min(trace.low, h)
      }
      traces.set(lane.id, trace)
    }
  }
  const best = [...traces.entries()].sort(
    ([, a], [, b]) =>
      Number(b.share) - Number(a.share) || a.low - b.low || b.points - a.points
  )[0]
  return {
    focus: best?.[0] ?? selected,
    metric: best?.[1].share ? ('p' as const) : ('h' as const),
  }
}

// Include a neighbor at each edge so a step that starts outside the visible
// hour can be drawn and clipped without manufacturing an extra observation.
export function chartInterval(
  rows: Round[],
  selected: number,
  detail: boolean
) {
  const first = rows[0].at
  const last = rows.at(-1)?.at ?? first
  const hour = 3600000
  const canZoom = last - first > hour
  if (!canZoom || !detail) {
    return { start: first, end: last, left: 0, right: rows.length, canZoom }
  }
  const start = Math.max(
    first,
    Math.min(last - hour, rows[selected].at - hour / 2)
  )
  const end = start + hour
  let left = selected,
    right = selected + 1
  while (left > 0 && rows[left].at >= start) left--
  while (right < rows.length && rows[right - 1].at <= end) right++
  return { start, end, left, right, canZoom }
}

export function points(
  rows: Round[],
  focus: string,
  metric: Metric,
  selected: number,
  offset = 0
) {
  const stride = Math.max(1, Math.ceil(rows.length / 600))
  const data: Record<string, number | undefined>[] = []
  const prior = new Map<string, Lane>()
  rows.forEach((row, i) => {
    const point: Record<string, number | undefined> = {
      at: row.at,
      index: i + offset,
    }
    let keep =
      i % stride === 0 || i === rows.length - 1 || selected === i + offset
    if (i && rows[i - 1].lanes.length !== row.lanes.length) keep = true
    for (const lane of row.lanes) {
      const last = prior.get(lane.id)
      prior.set(lane.id, lane)
      const key = metric === 'delta' || metric === 'share' ? 'p' : metric
      if (
        last?.adjusted.mode !== lane.adjusted.mode ||
        lane.adjusted.entered ||
        ((focus === lane.id || metric === 'share') &&
          (last?.adjusted[key] !== lane.adjusted[key] ||
            last?.current[key] !== lane.current[key]))
      ) {
        keep = true
      }
      if (metric === 'share') point[`share${lane.id}`] = lane.adjusted.p
      if (focus !== lane.id) continue
      if (
        (metric === 'p' || metric === 'feasible') &&
        last &&
        actual(last) !== actual(lane)
      ) {
        keep = true
      }
      if (metric === 'delta') point.next = delta(lane)
      else if (metric !== 'share') {
        point.previous = lane.current[metric]
        point.next = lane.adjusted[metric]
        if (metric === 'p' || metric === 'feasible') point.actual = actual(lane)
      }
    }
    if (keep) data.push(point)
  })
  return data
}

export function windowOf(hours: number, end = Date.now()) {
  return {
    from: new Date(end - hours * 3600000).toISOString(),
    to: new Date(end).toISOString(),
  }
}

// The server includes score expirations and monitoring-window edges as rows.
// Weight the half-open intervals by elapsed time, never by their sample count.
export function compareTargets(rows: Round[], until: number) {
  let covered = 0,
    low = 0,
    before = 0,
    after = 0,
    peak = -1,
    peakIndex = 0
  for (const [i, row] of rows.entries()) {
    const duration = Math.min(rows[i + 1]?.at ?? until, until) - row.at
    if (duration <= 0) break
    if (
      !row.lanes.length ||
      row.lanes.some(
        (l) =>
          !l.in_monitoring_window ||
          l.current.x == null ||
          l.current.p == null ||
          l.adjusted.p == null
      )
    ) {
      continue
    }
    covered += duration
    let hit = false
    for (const lane of row.lanes) {
      const { current, adjusted } = lane
      if (current.p == null || adjusted.p == null) continue
      const change = Math.abs(adjusted.p - current.p)
      if (change > peak) {
        peak = change
        peakIndex = i
      }
      if (current.x != null && current.x < 100) {
        hit = true
        before += current.p * duration
        after += adjusted.p * duration
      }
    }
    if (hit) low += duration
  }
  return {
    covered,
    low,
    before: low ? before / low : undefined,
    after: low ? after / low : undefined,
    peak: peak >= 0 ? peak : undefined,
    peakIndex,
  }
}
