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
import { toCsvLine } from '@/lib/csv'

import type { PoolId } from '../pools/types'
import type { Policy, Replay, Snapshot, State, TrialRules } from './types'

const parameters = [
  'alpha',
  'up',
  'y0',
  'y50',
  'y80',
  'y90',
  'top',
  'fastOn',
  'fastX',
  'fastN',
  'fastCap',
  'stopOn',
  'stopX',
  'stopN',
  'openN',
  'step',
] as const
const metrics = ['x', 's', 'c', 'h', 'p', 'feasible', 'entered'] as const

// The stable machine-readable columns deliberately omit upstream text, IDs,
// sessions, digests and raw model names. Empty cells mean no evidence.
export function replayCsv(
  snapshot: Snapshot,
  result: Replay,
  policy: Policy,
  pool: PoolId,
  modelNumber: number,
  profile?: string,
  constraints?: TrialRules
) {
  if (
    snapshot.data_id !== result.data_id ||
    ![
      'monitor',
      'lab_estimate',
      'archive',
      'synthetic',
      'dmit_v2',
      'estimate',
    ].includes(snapshot.source)
  ) {
    return []
  }
  const lines = [
    toCsvLine([
      'source',
      'pool',
      'model',
      'lane',
      'version',
      'synced_ms',
      'round',
      'at_ms',
      'time_beijing',
      'observed',
      'fp_observed',
      'fp_ms',
      'fingerprint',
      'pelican_ms',
      'pelican',
      'alert',
      'review',
      'watch',
      'in_window',
      ...metrics.map((m) => `current_${m}`),
      ...metrics.map((m) => `adjusted_${m}`),
      'clearance_unknown',
      'actual_pct',
      'actual_sent',
      'actual_total',
      'overlap_sent',
      'config_version',
      'profile',
      'candidate_profile',
      'base_pct',
      'candidate_base_pct',
      'planned_pct',
      'plan_at_ms',
      'cost_rate',
      'cache_pct',
      ...parameters,
      ...(constraints ? ['rules_scope', 'rules_json'] : []),
    ]),
  ]
  const aliases = new Map(snapshot.accounts.map((a, i) => [a.id, `L${i + 1}`]))
  const values = parameters.map((k) => policy[k])
  const numbers = (state: State) => metrics.map((k) => state[k])
  for (const [i, row] of result.rows.entries()) {
    const beijing = new Date(row.at + 8 * 3600000)
      .toISOString()
      .replace('Z', '+08:00')
    const overlap = new Map<string, number>()
    for (const part of row.overlap ?? []) {
      if (part.id) overlap.set(part.id, (overlap.get(part.id) ?? 0) + part.sent)
    }
    for (const lane of row.lanes) {
      lines.push(
        toCsvLine(
          [
            snapshot.source,
            pool,
            `M${modelNumber}`,
            aliases.get(lane.id),
            snapshot.version,
            snapshot.synced_ms || undefined,
            i + 1,
            row.at,
            beijing,
            lane.observed,
            lane.fp_observed,
            lane.fingerprint_ms,
            lane.fingerprint,
            lane.pelican_ms,
            lane.pelican,
            lane.alert,
            lane.review,
            lane.watch,
            lane.in_monitoring_window,
            ...numbers(lane.current),
            ...numbers(lane.adjusted),
            lane.adjusted.why === 'clearance_unknown',
            lane.total > 0 ? (100 * lane.sent) / lane.total : undefined,
            lane.total >= 0 ? lane.sent : undefined,
            lane.total >= 0 ? lane.total : undefined,
            lane.total >= 0 ? (overlap.get(lane.id) ?? 0) : undefined,
            row.routing_version,
            ['balanced', 'conservative', 'aggressive', 'original'].find(
              (p) => p === row.profile
            ),
            ['balanced', 'conservative', 'aggressive', 'original'].find(
              (p) => p === profile
            ),
            lane.base,
            lane.candidate_base,
            lane.planned,
            row.plan_at_ms,
            lane.cost_rate,
            lane.cache_pct,
            ...values,
            ...(constraints
              ? [
                  constraints.rules_scope,
                  i === 0 ? JSON.stringify(constraints.rules) : '',
                ]
              : []),
          ].map((v) => (v == null ? '' : String(v)))
        )
      )
    }
  }
  return lines
}
