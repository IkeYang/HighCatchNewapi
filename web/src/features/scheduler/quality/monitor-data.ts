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
import { useQuery } from '@tanstack/react-query'

import { read } from '../pools/api'

export type ProbeKind = 'fingerprint' | 'pelican'
export type Outcome = 'pass' | 'alert' | 'unknown' | null
export type Reading = {
  channel_id: number
  independent_rate_channel?: number
  name: string
  actual_model: string
  status: string
  policy_version: string | null
  score: number | null
  valid_until: string | null
  mode: string
  alert: boolean
  active: boolean
  in_monitoring_window: boolean | null
  fingerprint: Outcome
  pelican: Outcome
  fingerprint_at: string | null
  pelican_at: string | null
  next_fingerprint_at: string | null
  next_pelican_at: string | null
  probe_id: string | null
  fingerprint_probe_id: string | null
  rate: number | null
  rate_valid_until: string | null
  rate_change: { from: number; to: number; observed_at: string } | null
}

export type MonitorReplay = {
  models: string[]
  jump: (model: string, probe: string) => void
}

export type MonitorSummary = {
  demo: boolean
  as_of: string
  channels: number
  combinations: number
  open_alerts: number
  in_progress: number
  in_monitoring_window: boolean | null
  scores: Reading[]
}

export const monitorRoot = '/quality/monitor'

export function useMonitorData<T>(userId: number, path: string) {
  return useQuery({
    queryKey: ['scheduler', userId, 'v7', monitorRoot, path],
    queryFn: ({ signal }) => read<T>(monitorRoot + path, signal),
    refetchInterval: path === '/summary' ? 60_000 : false,
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: path === '/summary',
    refetchOnReconnect: path === '/summary',
    networkMode: 'always',
    retry: false,
    gcTime: 0,
    meta: { errorToast: false },
  })
}

export function probeId(row: Reading, kind: ProbeKind) {
  const value = kind === 'pelican' ? row.probe_id : row.fingerprint_probe_id
  const uuid =
    /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/
  return value && uuid.test(value) ? value : null
}

export function validScore(row: Reading, now: number) {
  const score = row.score
  if (
    row.status !== 'ok' ||
    score == null ||
    !Number.isFinite(score) ||
    score < 0 ||
    score > 1 ||
    (row.policy_version === 'pelican-final-v2' && score !== 0 && score !== 1) ||
    !(Date.parse(row.valid_until ?? '') > now)
  ) {
    return null
  }
  return score
}

export function priority(row: Reading, now: number) {
  if (row.mode === 'review') return 0
  if (row.mode === 'alert' || row.alert) return 1
  if (
    row.mode === 'watch' ||
    row.fingerprint === 'alert' ||
    row.pelican === 'alert' ||
    validScore(row, now) === 0
  ) {
    return 2
  }
  if (row.in_monitoring_window !== false && validScore(row, now) == null) {
    return 3
  }
  return 4
}

export function effectiveRate(row: Reading, now: number) {
  // The reader already checked the effective multiplier against key billing.
  if (
    row.rate != null &&
    Number.isFinite(row.rate) &&
    row.rate >= 0 &&
    Date.parse(row.rate_valid_until ?? '') > now
  ) {
    return row.rate
  }
  return null
}
