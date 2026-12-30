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
import type { Account, Lane, Round, State } from './types'

export function label(account: Account) {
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

export type Metric = 'h' | 's' | 'p' | 'feasible' | 'share' | 'delta'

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

export function chartDefault(rows: Round[], selected: string) {
  const counts = new Map<string, number>()
  let focus = selected || rows[0]?.lanes[0]?.id || ''
  let most = 0
  for (const row of rows) {
    for (const lane of row.lanes) {
      if (selected && selected !== lane.id) continue
      if (lane.adjusted.p != null || lane.current.p != null || lane.total > 0) {
        return { focus: lane.id, metric: 'p' as const }
      }
      if (lane.adjusted.h == null && lane.current.h == null) continue
      const count = (counts.get(lane.id) ?? 0) + 1
      counts.set(lane.id, count)
      if (count > most) {
        focus = lane.id
        most = count
      }
    }
  }
  return { focus, metric: 'h' as const }
}

export function points(
  rows: Round[],
  focus: string,
  metric: Metric,
  selected: number
) {
  const stride = Math.max(1, Math.ceil(rows.length / 600))
  const data: Record<string, number | undefined>[] = []
  const prior = new Map<string, State>()
  rows.forEach((row, i) => {
    const point: Record<string, number | undefined> = { at: row.at, index: i }
    let keep = i % stride === 0 || i === rows.length - 1 || selected === i
    for (const lane of row.lanes) {
      const last = prior.get(lane.id)
      prior.set(lane.id, lane.adjusted)
      if (last?.mode !== lane.adjusted.mode || lane.adjusted.entered) {
        keep = true
      }
      if (metric === 'share') point[`share${lane.id}`] = lane.adjusted.p
      if (focus !== lane.id) continue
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
