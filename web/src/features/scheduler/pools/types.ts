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
import type { SchedulerSnapshot } from '../types'

export const poolIds = ['R', 'F', 'K'] as const
export type PoolId = (typeof poolIds)[number]
export const tabs = [
  'overview',
  'strategy',
  'simulate',
  'recovery',
  'history',
  'integrations',
] as const
export type Tab = (typeof tabs)[number]
export type RouteState = { pool: PoolId; model?: string; tab: Tab }
export type Money = number | null
export type Mode = 'active' | 'off' | 'shadow'
export type Member = {
  channel_id: number
  source_id: string
  credential_revision: string
  role: 'primary' | 'reserve'
  target_bp: number
}
export type Rules = {
  thresholds: {
    first_pct: number
    final_pct: number
    q_pct: number
    cache_pct: number
    cache_ideal_pct: number
    buffer_pp: number
    failure_buffer_pp: number
  }
  weights: { cost: number; quality: number; cache: number; risk_lambda: number }
  limits: {
    new_pct: number
    bad_pct: number
    cumulative_pct: number[]
    avoid_consecutive_weak: boolean
  }
  reserve_bp: number
}
export type Policy = Rules & {
  model: string
  strategy: 'auto' | 'native' | 'fixed'
  members: Member[]
  tariff_id: string
  unit_id: string
  currency: string
  score_scale_micros: number
  inherit: boolean
}
export type Entry = {
  channel_id: number
  name: string
  credential_revision: string
  groups: string[]
  models: string[]
  mapping?: Record<string, string>
  multi_key: boolean
  enabled: boolean
  supported: boolean
}
export type ModelSettings = {
  on_evidence?: boolean
  mode: Mode
  rollout_bp: number
  current: Policy | null
  draft: Policy | null
  draft_id: string
  published_version: number
  customer_allowlist?: string[]
}
export type Pool = {
  fixed_gateway?: boolean
  gateway_models?: string[]
  published_plans?: Record<string, Plan>
  operations_enabled?: boolean
  pool_id: PoolId
  version: number
  routing_version: number
  binding: {
    station_id: string
    sub_group_id: number
    hc_group: string
    generation: number
  } | null
  models: Record<string, ModelSettings>
  drains: Record<string, Record<number, boolean>>
  defaults: Rules
  effective_modes: Record<string, Mode>
  catalog: Entry[]
  engine_mode: string
  last_request_at: number
  trusted_ingress: boolean
  token_valid: boolean
  global_stop: boolean
  leader: boolean
  ledger_ready: boolean
  journal_pending: number
  reservations: number
  oldest_pending_ms: number
}
export type Choice = {
  token_id: number
  hc_group: string
  pool_id: string
  models: string[] | null
}
export type Options = {
  groups: string[]
  tokens: Choice[]
  trusted_ingress: boolean
}
export type SubCacheReference = SubCacheHour & {
  scope?: 'all_groups'
  group_hour?: SubCacheHour
  as_of: number
  valid_until: number
}
type SubCacheHour = {
  model_count?: number
  latest: number
  requests: number
  input: number
  cached: number
  cache_pct: number
}
export type Lane = Member & {
  sub_cache?: SubCacheReference
  sub_cache_status?:
    | 'matched'
    | 'empty'
    | 'unavailable'
    | 'changed'
    | 'outside_scope'
  short_quality?: {
    base: number
    state?: import('../quality/types').State
    target: number
    held?: boolean
    standby?: boolean
    until_ms?: number
  }
  actual_model: string
  share: number
  cost_micros: Money
  cost_status: string
  cost_until?: number
  cache_pct: number | null
  first_pct: number | null
  final_pct: number | null
  q_pct: number | null
  quality_n: number
  last_quality: number
  hold_until: number
  quality_state: string
  quality_source?: string
  cache_source?: string
  round_id?: string
  test_set_version?: string
  new: boolean
  bad: boolean
  low_sample: boolean
  delivery_n: number
  reason: string
  mean_input: number
  pass_sets: number
}
export type Metric = {
  cost: number
  q: number
  cache: number
  s: number
  full: number | null
  risk: number
  weak_share: number
}
export type Result = {
  profile?: string
  allocation_basis?: import('../source/allocation').Breakdown
  status: string
  shares: number[]
  reference: number[] | null
  metrics: Metric
  cachePlan: number | null
  projected: number | null
  shortfall_pp: number
  required_pct: number | null
  alerts: string[]
}
export type Plan = {
  short_quality_applied?: boolean
  pricing_basis?: string
  revenue_source?: string
  plan_id: string
  config_version: number
  status: string
  warnings: string[]
  input_digest: string
  valid_until: number
  data_as_of: number
  scope: string
  weights_version: string
  currency: string
  score_scale_micros: number
  revenue_micros: Money
  lanes: Lane[]
  plan: Result | null
  rules: Rules
}
export type Volume = {
  accepted: number
  delivered: number
  trusted: number
  input_tokens: number
  cache_read_tokens: number
}
export type LaneVolume = Volume & {
  first: number
  attempts: number
  paid_micros: number
  shadow: number
  first_share: number | null
  delivery_share: number | null
  token_share: number | null
  cost_share: number | null
  deviation_pp: number | null
  last_dispatch: number
}
export type Stats = Volume & {
  scope: string
  until: number
  window: string
  hc: Volume
  first: number
  controllable_pct: number | null
  attempts: number
  first_judged: number
  first_ok: number
  first_pct: number | null
  final_pct: number | null
  cache_pct: number | null
  usage_coverage_pct: number | null
  hc_final_pct: number | null
  attempts_per_delivery: number | null
  ttft_p95_ms: number | null
  latency_p95_ms: number | null
  sse_interrupted: number
  bound: number
  no_dispatch: number
  outcomes: Record<string, number>
  decisions: Record<string, number>
  decision: string
  selected_channel_id: number
  last_request_at: number
  channels: Record<number, LaneVolume>
  measurements?: Record<number, Measurement>
  cost_micros: Money
  confirmed_cost_micros: number
  direct_paid_micros: Money
  net_revenue_micros: Money
  margin_micros: Money
  margin_pct: number | null
  unsettled: number
  estimated_loss_micros: number
  unknown_cost_pct: number | null
  customers: number
  worst_exposure_pct: number | null
  exposed_users_over_limit: number
  max_deviation_pp: number
  freeze_reason: string
  rolling_60m_pct: number | null
  rolling_scope: string
}
export type Measurement = {
  attempts: number
  delivered?: number
  cache_samples?: number
  first_share: number | null
  cache_pct: number | null
  success_pct: number | null
  latency_p95_ms: number | null
}
export type Summary = {
  opening_rates?: Record<number, number>
  opening_at?: number
  stats: Stats
  previous: Stats
  plan: Plan | null
  complete: boolean
  version: number
}
export type Preview = {
  plan: Plan
  current: Plan | null
  margin_micros: Money
  input_digest: string
  draft_id: string
  version: number
  concentration: number
}
export type Row = {
  id: string
  cost: number
  cache: number
  q: number
  s: number
  final: number | null
  state: string
  tokens?: number
}
export type Example = {
  code: string
  input: {
    group: PoolId
    price: number | null
    accounts: Row[]
    fastBuffer?: number
    carry?: { cache: number; tokens: number; nextTokens: number }
  }
  survey?: number[]
}
export type Simulation = {
  plan: Result | null
  auto: Result | null
  decision: string
  counts: number[]
  worst_exposure_pct: number
  over_limit_users: number
  overrides: number
  unit_margin: Money
}
export type Operation = {
  version: number
  draft_id: string
  published_version: number
}
export type HistoryItem = Partial<Plan> & {
  record_id: number
  recorded_at: string
  record_version: number
  record_kind: string
  record_model: string
  record_channel_id: number
  action?: string
  actor_id?: number
  reason?: string
  request_id?: string
  dispatch_id?: string
  attempt_no?: number
  channel_id?: number
  decision?: string
  reason_code?: string
  user_outcome?: string
  selection_source?: string
  phase?: string
  mode?: Mode
  first_placement?: boolean
  binding_state?: string
  input_tokens?: number
  cache_read_tokens?: number
  eligible?: number[]
  excluded?: Record<number, string>
  cost_status?: string
  estimated_loss_micros?: number
  strategy?: Policy['strategy']
  members?: Member[]
  shadow_channel_id?: number
  actual_model?: string
  health_outcome?: string
}
export type History = {
  items: HistoryItem[]
  next_cursor: string
  complete: boolean
}
export type Budget = {
  day: string
  version: number
  currency: string
  enabled: boolean
  business_paid_micros: number
  limit_micros: number
  extra_micros: number
  paid_micros: number
  pending_micros: number
  available_micros: number
  upper_micros: number
  rounds: number
  overspent: boolean
  deferred: number
  by_category: Record<string, number>
}
export type Settings = {
  version: number
  global_stop: boolean
  currency: string
  budget_enabled: boolean
  probe_upper_micros: number
  plan_minutes: number
  ttl_minutes: number
  quality_days: number
  fresh_hours: number
  min_quality: number
  min_delivery: number
  exposure_window: number
  exposure_days: number
  detail_days: number
  archive_days: number
  delivery_drop_pp: number
  ttft_rise_pct: number
}
export type Receipt = {
  accepted: number
  duplicate: number
  quarantined: number
  rejected: number
  digest: string
  field_errors: { row: number; code: string }[]
}
export type Connections = {
  feeds: {
    name: string
    last: number
    available: boolean
    receipt: Receipt | null
  }[]
  jobs: {
    job_id: string
    channel_id: number
    actual_model: string
    state: string
  }[]
  probes_disabled: boolean
  pending: number
  ready: boolean
}
export type Action = {
  defaultReason?: string
  title: string
  detail: string
  url: string
  method?: 'post' | 'put'
  body: Record<string, unknown>
  sensitive?: boolean
  danger?: boolean
  onSuccess?: (data: Operation) => void
  onConflict?: () => void
}
export type Desk = {
  userId?: number
  canOperate: boolean
  sensitive: boolean
  refresh: boolean
  native: SchedulerSnapshot
  route: RouteState
  change: (next: Partial<RouteState>) => void
}
export type Panel = Desk & {
  pool: Pool
  pools: Pool[]
  model: string
  entries: Entry[]
  modelSettings?: ModelSettings
  summary?: Summary
  confirm: (action: Action) => void
}
