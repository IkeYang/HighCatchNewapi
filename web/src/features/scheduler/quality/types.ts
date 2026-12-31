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
import { z } from 'zod'

import type { PoolId, Rules } from '../pools/types'

export type TrialRules = { rules: Rules; rules_scope: 'group' | 'model' }

const smoothing = z
  .number()
  .min(0.05)
  .max(1)
  .refine((v) => Math.abs(v * 100 - Math.round(v * 100)) <= 1e-8)
const coefficient = z.int().min(1).max(99)
const count = z.int().min(1).max(5)
const threshold = z.literal([0, 20, 80])
export const policySchema = z
  .strictObject({
    alpha: smoothing,
    up: smoothing,
    y0: coefficient,
    y50: coefficient,
    y80: coefficient,
    y90: coefficient,
    top: z.int().min(91).max(100),
    fastOn: z.boolean(),
    fastX: threshold,
    fastN: count,
    fastCap: coefficient,
    stopOn: z.boolean(),
    stopX: threshold,
    stopN: count,
    openN: count,
    step: z.int().min(1).max(100),
  })
  .refine((p) => p.y0 <= p.y50 && p.y50 <= p.y80 && p.y80 <= p.y90)

export type Policy = z.infer<typeof policySchema>
export type Version = {
  version: number
  model: string
  policy: Policy
  inherit: boolean
  actor_id?: number
  stamp_ms?: number
}
export type Config = {
  lab?: boolean
  archive?: Record<string, [number, number]>
  version: number
  group: Policy
  defaults: Record<PoolId, Policy>
  overrides?: Record<string, Policy> | null
  drafts?: Record<string, Policy> | null
  models: string[]
  versions?: Version[] | null
  enabled: boolean
  applied?: string[]
}
export type Impact = {
  input_digest: string
  targets: string[]
  preserved: string[]
  warnings: string[]
  shares?: Record<string, number[]>
  before?: Record<string, number[]>
}
export type Change = {
  model: string
  base_version: number
  operation: 'save' | 'inherit' | 'draft' | 'rollback'
  target_version?: number
  policy?: Policy
}
export type Account = {
  id: string
  channel_id: number
  account_id: string
  actual_model: string
  historical: boolean
}
export type Snapshot = {
  location?: { id: string; at: number }
  data_id: string
  version: number
  source: string
  synced_ms: number
  from_ms: number
  to_ms: number
  first_ms?: number
  last_ms?: number
  duplicates: number
  unmapped: number
  dual_cadence?: boolean
  fingerprints?: number
  valid: number
  unknown: number
  expired?: number
  gaps: string[]
  accounts: Account[]
}
export type State = {
  x?: number
  s?: number
  c?: number
  h?: number
  held_h?: number
  fast: number
  bad: number
  good: number
  mode: string
  why: string
  entered: boolean
  w?: number
  p?: number
  feasible?: number
}
export type Lane = {
  id: string
  observed: boolean
  fp_observed?: boolean
  state_observed?: boolean
  pelican_ms?: number
  fingerprint_ms?: number
  alert?: boolean
  review?: boolean
  watch?: boolean
  in_monitoring_window?: boolean
  pelican?: boolean
  fingerprint?: boolean
  base?: number
  planned?: number
  cost_rate?: number
  cache_pct?: number
  candidate_base?: number
  sent: number
  total: number
  current: State
  adjusted: State
}
export type PlanReference = { id: string; at: number }
export type Round = {
  overlap?: {
    id?: string
    plan_id: string
    plan_at_ms: number
    routing_version: number
    first_ms: number
    last_ms: number
    planned?: number
    sent: number
  }[]
  plan_at_ms?: number
  routing_version?: number
  profile?: string
  plan_id?: string
  at: number
  lanes: Lane[]
}
export type Replay = {
  seq: number
  data_id: string
  digest: string
  rows: Round[]
  counts?: {
    normal: number
    affinity: number
    retry: number
    rescue: number
    canceled: number
    shadow: number
    other: number
    technical: number
    recovered: number
  }
  faults?: {
    at: number
    channel_id: number
    recovered_to?: number
    completed_ms?: number
  }[]
  moves?: {
    session: string
    from: number
    to: number
    eligible_ms: number
    rebound_ms?: number
  }[]
  gaps: string[]
}
export type Range = {
  monitor_cohort?: boolean
  locate_probe?: string
  model: string
  from: string
  to: string
  archive?: boolean
  synthetic: boolean
  scenario?: number
  estimate: boolean
}
