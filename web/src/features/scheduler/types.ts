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

export type SchedulerMode = 'observe' | 'auto' | 'manual'
export type ChannelPolicyMode = 'auto' | 'manual' | 'paused' | 'drain'

export interface HighCachePoolConfig {
  channel_ids: number[]
  probability_percent: number
  selection: 'effective_cost' | 'random'
}

export interface CircuitBreakerConfig {
  consecutive_failure_threshold: number
  error_rate_window: number
  error_rate_threshold_percent: number
  idle_probe_failure_threshold: number
}

export interface SchedulerConfig extends Partial<CircuitBreakerConfig> {
  high_cache_pool?: HighCachePoolConfig
  mode: SchedulerMode
  peak_recovery_interval_minutes: number
  first_event_timeout_seconds?: number
  affinity_retry_limit?: number
  probe_models?: string[]
}

export interface ProbeModelSource {
  id: string
  name: string
  kind: 'channel' | 'quarantine'
}

export interface ProbeModelCatalog {
  models: string[]
  sources: (ProbeModelSource & {
    status: 'ok' | 'error' | 'stale' | 'unsupported' | 'unsynced'
    models: string[]
    checked_at: number
    last_synced_at?: number
    error?: string
  })[]
  synced_at: number
  reasoning_effort: 'low'
  sync_in_progress?: boolean
}

export interface RecoveryState {
  next_probe_at?: number
  recovery_stage?: number
  last_probe_at?: number
  recovery_reason?: string
  recovery_probe_in_flight?: boolean
  first_probe_success_at?: number
}

export interface SoftAdmissionState {
  soft_recovery_successes?: number
  soft_admission_percent?: number
  soft_state?: 'normal' | 'reduced' | 'draining'
  soft_next_recovery_at?: number
}

export interface IdleProbeState {
  idle_probe_failure_threshold?: number
  idle_probe_last_at?: number
  idle_probe_next_at?: number
  idle_probe_failures?: number
  idle_probe_in_flight?: boolean
  idle_probe_reason?: string
  idle_probe_monitored?: boolean
  last_success_at?: number
}

export interface ChannelPolicy {
  mode: ChannelPolicyMode
  manual_rate: number | null
  priority: number | null
  weight: number | null
  max_concurrency: number
}

export interface SchedulerChannel extends RecoveryState, SoftAdmissionState {
  delivery_buffer_ms?: number
  delivery_buffer_until?: number
  id: number
  name: string
  status: number
  models: string[] | string
  groups: string[] | string
  priority: number
  weight: number
  rate: number | null
  rate_source: string
  rate_fresh_until: number
  health: string
  in_flight: number
  requests: number
  successes: number
  failures: number
  ewma_error: number
  consecutive_failures: number
  open_until: number
  last_seen: number
  cache_token_rate: number | null
  avg_ttft_ms: number | null
  selection_reason: string
  policy: ChannelPolicy
  model_stats?: ModelGroupHealth[]
}

export interface ModelGroupHealth
  extends RecoveryState, IdleProbeState, SoftAdmissionState {
  model: string
  group: string
  health: string
  requests: number
  successes: number
  failures: number
  consecutive_failures: number
  last_failure_reason?: string
}

export interface SchedulerSnapshot extends SchedulerConfig {
  config?: SchedulerConfig
  probe_policy?: { models: string[]; revision: number; reasoning_effort: 'low' }
  recovery_timezone: string
  off_peak_recovery_interval_minutes: number
  version: number
  last_updated: number
  storage_error?: string
  summary: {
    channels: number
    enabled: number
    in_flight: number
    requests: number
    successes: number
    failures: number
    input_tokens: number
    cache_read_tokens: number
    cache_token_rate: number | null
  }
  channels: SchedulerChannel[]
}

export interface SchedulerEvent {
  id: string | number
  timestamp: number
  type: string
  channel_id: number
  channel_name?: string
  model?: string
  group?: string
  reason: string
  success?: boolean | null
  rate?: number | null
  rate_source?: string
  decision?: SelectionDecision | null
  outcome?: UserOutcome | null
}

export interface CandidateDecision {
  channel_id: number
  name: string
  model: string
  group: string
  eligible: boolean
  selected: boolean
  reason: string
  rate: number | null
  rate_source: string
  priority: number
  weight: number
  in_flight: number
  max_concurrency: number
  health: string
}

export interface SelectionDecision {
  request_id?: string
  attempt: number
  selection_source: string
  replayable: boolean
  replay_reason: string
  binding_state: string
  candidates: CandidateDecision[] | null
  truncated: boolean
}

export interface UserOutcome {
  request_id?: string
  attempt?: number
  health_outcome: string
  user_outcome: string
  attribution: string
  reason: string
  response_status?: string
  end_reason?: string
  failure_observed_at_ms?: number
  terminal_observed_at_ms?: number
  transport_ended_at_ms?: number
  cancellation_observed_at_ms?: number
}

export interface SchedulerHistory {
  items: SchedulerEvent[]
  page: number
  page_size: number
  total: number
}

export interface HistoryFilters {
  page: number
  page_size: number
  channel_id?: number
  type?: string
}

export interface RouteCandidate
  extends RecoveryState, IdleProbeState, SoftAdmissionState {
  channel_id: number
  name: string
  effective_priority: number
  effective_weight: number
  native_priority: number
  native_weight: number
  rate: number | null
  rate_source: string
  health: string
  policy_mode: ChannelPolicyMode
  in_flight: number
  max_concurrency: number
  reason: string
  affinity_only?: boolean
}

export interface RoutePlan {
  idle_probe_failure_threshold?: number
  readiness?:
    | 'ready'
    | 'degraded'
    | 'unverified'
    | 'unavailable'
    | 'observation'
  healthy_candidates?: number
  idle_probe_interval_minutes?: number
  idle_probe_top_n?: number
  model: string
  group: string
  routing_model?: string
  mode: SchedulerMode
  generated_at: number
  affinity_first: boolean
  preview_only: boolean
  groups: {
    kind: 'preferred' | 'peer' | 'backup' | 'isolated'
    rank: number
    title_key?: string
    candidates: RouteCandidate[]
  }[]
  notes?: string[]
}
