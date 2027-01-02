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
import {
  effectiveRate,
  validScore,
  type Reading,
} from '../quality/monitor-data'
import type { Row, Weight } from './types'

// State (including an unresolved alert) is independent of individual
// tests. A detail link must never point back across a binding change.
export function boundReading(
  raw: Reading,
  from: number,
  now: number,
  localKey?: { channel: number; lane?: Weight; scale?: number }
): Reading {
  const q: Reading = {
    ...raw,
    score: validScore(raw, now),
    rate: effectiveRate(raw, now),
  }
  if (localKey) {
    // The monitor's quote and change history belong to a different key.
    // Only display a current direct quote from this account's own plan.
    q.independent_rate_channel = localKey.channel
    q.rate = q.rate_change = q.rate_valid_until = null
    const lane = localKey.lane
    if (
      lane?.channel_id === localKey.channel &&
      lane.cost_status === 'supplier_api' &&
      lane.cost_until &&
      lane.cost_until * 1000 > now &&
      lane.cost_micros != null &&
      lane.cost_micros > 0 &&
      localKey.scale &&
      localKey.scale > 0
    ) {
      q.rate = lane.cost_micros / localKey.scale
      q.rate_valid_until = new Date(lane.cost_until * 1000).toISOString()
    }
  }
  if (q.rate_change) {
    const changed = Date.parse(q.rate_change.observed_at)
    if (!(changed >= from && changed <= now)) q.rate_change = null
  }
  const fp = Date.parse(raw.fingerprint_at ?? '')
  const dual = Date.parse(raw.pelican_at ?? '')
  if (!(fp >= from && fp <= now)) {
    q.fingerprint = q.fingerprint_probe_id = q.fingerprint_at = null
  }
  if (
    !(dual >= from && dual <= now) ||
    (raw.policy_version !== 'pelican-final-v2' && !q.fingerprint_at)
  ) {
    q.pelican = q.probe_id = q.pelican_at = q.score = q.valid_until = null
    q.status = 'missing'
  } else if (q.status === 'ok' && q.score == null) {
    q.status = Date.parse(raw.valid_until ?? '') <= now ? 'stale' : 'unknown'
  }
  return q
}

export function accountStatus(r: Row) {
  if (r.unsupported) return 'unsupported'
  const q = r.remote?.latest
  const s = r.lane?.short_quality?.state
  if (!r.entry.enabled || r.lane?.reason === 'technical_hold') return 'fault'
  if (s?.mode === 'stop' || r.lane?.reason === 'pool_drain') return 'paused'
  if (q?.mode === 'review') return 'review'
  if (q?.alert || q?.mode === 'alert') return 'alert'
  if (q?.score != null && q.score < 0.95) return 'low'
  if (s?.mode === 'fast') return 'fast'
  if (q?.mode === 'watch' || q?.fingerprint === 'alert') return 'watch'
  if (s?.mode === 'ramp') return 'recovery'
  if (!r.link) return r.previous ? 'revision' : 'unbound'
  if (q?.rate_change) return 'price'
  if (q?.score == null) {
    if (q?.in_monitoring_window === false) return 'break'
    if (q?.status === 'stale') return 'expired'
    return 'missing'
  }
  if (r.lane?.short_quality?.standby && r.lane.share > 0) return 'standby'
  if (r.lane?.share === 0) return 'zero'
  if (!r.lane?.share) return 'pending'
  return 'selected'
}

export function needsAttention(row: Row) {
  return [
    'fault',
    'paused',
    'review',
    'alert',
    'low',
    'fast',
    'watch',
    'recovery',
    'revision',
    'price',
    'expired',
    'missing',
  ].includes(accountStatus(row))
}

// The badge has a single priority. Independent filters must still find
// a paused account with a warning, review request or simultaneous rate change.
export function accountMatches(r: Row, filter: string) {
  if (filter === 'all' || filter === accountStatus(r)) return true
  const q = r.remote?.latest
  switch (filter) {
    case 'standby':
      return !!r.lane?.short_quality?.standby && r.lane.share > 0
    case 'zero':
      return r.lane?.share === 0
    case 'review':
      return q?.mode === 'review'
    case 'alert':
      return !!q?.alert || q?.mode === 'alert'
    case 'low':
      return q?.score != null && q.score < 0.95
    case 'watch':
      return q?.mode === 'watch' || q?.fingerprint === 'alert'
    case 'price':
      return !!q?.rate_change
    case 'paused':
      return (
        r.lane?.short_quality?.state?.mode === 'stop' ||
        r.lane?.reason === 'pool_drain'
      )
    case 'recovery':
      return r.lane?.short_quality?.state?.mode === 'ramp'
    case 'fast':
      return r.lane?.short_quality?.state?.mode === 'fast'
    default:
      return false
  }
}
