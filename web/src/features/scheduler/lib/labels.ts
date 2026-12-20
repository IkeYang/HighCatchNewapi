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

import type { TFunction } from 'i18next'

import { formatNumber } from '@/lib/format'
import { translateServerText } from '@/lib/server-error-message'

export function schedulerPercent(
  value: number | null | undefined,
  locale?: Intl.LocalesArgument
): string {
  if (value == null || !Number.isFinite(value)) return '—'
  return `${formatNumber(value * 100, locale)}%`
}

export function schedulerLabel(value: string, t: TFunction): string {
  const transition =
    /^(healthy|open|half_open|unknown)_to_(healthy|open|half_open|unknown)$/.exec(
      value
    )
  if (transition) {
    return `${schedulerLabel(transition[1], t)} → ${schedulerLabel(transition[2], t)}`
  }
  switch (value) {
    case 'high_cache_pool':
      return t('High cache account pool')
    case 'high_cache_effective_cost':
      return t('Lowest cache-adjusted cost in the high cache pool')
    case 'high_cache_random':
    case 'high_cache_random_choice':
      return t('Uniform random selection in the high cache pool')
    case 'outside_high_cache_pool':
      return t('Outside the high cache pool')
    case 'higher_cache_adjusted_cost':
      return t('Higher cache-adjusted cost')
    case 'high_cache_pool_updated':
      return t('High cache pool saved')
    case 'manual_admission_restored':
      return t('Full scheduling manually restored')
    case 'manual_soft_exit_enabled':
      return t('Soft exit enabled')
    case 'manual_soft_exit_disabled':
      return t('Soft exit ended')
    case 'soft_admission_recovered':
      return t('New-session admission increased')
    case 'unreplayable_upstream_action':
      return t('Upstream action may already have run; automatic replay stopped')
    case 'adaptive_delivery_guard':
      return t('Holding initial output for the 1-second observation window')
    case 'delivery_buffer_elapsed':
      return t('Observation window completed; output released')
    case 'buffered_same_identity_retry':
      return t(
        'Retrying buffered failure on the original channel and credentials'
      )
    case 'buffered_state_retry_unavailable':
      return t('Original-channel retry is unavailable')
    case 'buffered_state_channel_unavailable':
      return t('Original channel is no longer available for retry')
    case 'buffered_state_retry_constrained':
      return t('Request constraints prevent the original-channel retry')
    case 'buffered_state_identity_changed':
      return t('Original-channel credentials changed; retry stopped')
    case 'soft_admission_reduced':
      return t('Admission reduced')
    case 'soft_auto_drain':
      return t('Automatic soft exit')
    case 'circuit_breaker_settings_updated':
      return t('Circuit breaker settings updated')
    case 'channel_changed_before_dispatch':
      return t('Channel changed before dispatch; selected again')
    case 'pinned_channel_missing':
      return t('Pinned channel no longer exists')
    case 'pinned_channel_disabled':
      return t('Pinned channel is disabled or isolated')
    case 'pinned_channel_incompatible':
      return t('Pinned channel does not satisfy request filters')
    case 'pinned_model_group_incompatible':
      return t('Pinned channel does not support this model/group')
    case 'session':
      return t('Session binding event')
    case 'economic':
      return t('Economic routing')
    case 'affinity':
      return t('Session affinity')
    case 'pin_token':
      return t('Pinned by token')
    case 'pin_origin_task':
      return t('Pinned by original task')
    case 'ownership_guard':
      return t('Upstream state ownership guard')
    case 'not_matched':
      return t('No session rule matched')
    case 'binding_miss':
    case 'miss':
    case 'session_binding_missing':
      return t('No existing session binding')
    case 'binding_found':
    case 'session_binding_found':
      return t('Existing session binding found')
    case 'binding_used':
    case 'hit':
    case 'session_binding_used':
      return t('Existing session binding used')
    case 'binding_unavailable':
      return t('Bound channel unavailable')
    case 'binding_replaced':
      return t('Selected another channel; awaiting successful rebinding')
    case 'explicit_owner':
      return t('Explicit upstream owner')
    case 'binding_cleared_after_failure':
    case 'upstream_failure_binding_cleared':
      return t('Binding cleared after upstream failure')
    case 'healthy_binding_preferred':
      return t('Healthy session binding takes precedence')
    case 'already_attempted':
      return t('Already attempted in this request')
    case 'eligible_backup':
      return t('Eligible backup')
    case 'lower_manual_priority':
      return t('Lower effective priority')
    case 'same_rank_weighted_choice':
      return t('Same tier; selected by weight')
    case 'higher_rate':
      return t('Higher procurement rate')
    case 'lower_fluency_tier':
      return t('Recent failures or slower responses')
    case 'downstream_write_failed':
      return t('Downstream connection write failed')
    case 'opaque_context_request':
      return t('Encrypted context preserved; channel switching disabled')
    case 'unresolved_state_passthrough':
    case 'state_owner_unknown_preserved':
      return t('State owner unknown; original context preserved')
    case 'unverified_rate':
      return t('Procurement rate not verified')
    case 'channel_unknown':
      return t('Channel not registered')
    case 'channel_unavailable':
      return t('Channel unavailable')
    case 'group_incompatible':
      return t('Group not supported')
    case 'model_incompatible':
      return t('Model not supported')
    case 'model_group_incompatible':
      return t('Model/group not supported')
    case 'ability_unavailable':
      return t('Routing capability unavailable')
    case 'affinity_rejected':
      return t('Session binding rejected')
    case 'upstream_state_owner_required':
      return t('Upstream state requires its original channel')
    case 'portable_request':
      return t('Portable request context')
    case 'strict_session':
      return t('Session behavior prevents switching channels')
    case 'hosted_tool_request':
      return t('Hosted tools prevent automatic replay')
    case 'background_request':
      return t('Background requests prevent automatic replay')
    case 'payload_not_inspected':
      return t('Request payload not inspected')
    case 'payload_unreadable':
      return t('Request payload unreadable')
    case 'invalid_payload':
      return t('Invalid request payload')
    case 'missing_request_context':
      return t('Request context missing')
    case 'payload_depth_exceeded':
      return t('Request nesting exceeds the inspection limit')
    case 'pinned_channel':
      return t('Fixed channel constraint')
    case 'outcome_missing_evidence':
      return t('Insufficient evidence for the outcome')
    case 'business_rejection':
      return t('Request rejected without penalizing upstream health')
    case 'upstream_response_failed':
      return t('Upstream response reported failure')
    case 'gateway_response_failed':
      return t('Gateway response failed')
    case 'upstream_request_failed':
      return t('Upstream request failed')
    case 'gateway_request_failed':
      return t('Gateway request failed')
    case 'upstream_timeout':
      return t('Upstream timed out')
    case 'response_completed':
      return t('Response completed normally')
    case 'client_or_network_disconnected':
      return t('Client or network disconnected')
    case 'interruption_cause_unconfirmed':
      return t('Interruption cause unconfirmed')
    case 'output_limit_reached':
      return t('Output limit reached; upstream health is not a failure')
    case 'upstream_response_incomplete':
      return t('Upstream response incomplete')
    case 'upstream_stream_error':
      return t('Upstream stream error')
    case 'gateway_stream_error':
      return t('Gateway stream error')
    case 'upstream_terminal_missing':
      return t('Upstream ended without a completion marker')
    case 'session_binding_created':
      return t('Session binding created after success')
    case 'session_binding_refreshed':
      return t('Session binding refreshed after success')
    case 'session_binding_rebound':
      return t('Session rebound after success')
    case 'auto':
    case 'scheduler_mode_auto':
      return t('Automatic scheduling')
    case 'observe':
    case 'scheduler_mode_observe':
      return t('Observation only')
    case 'manual':
    case 'scheduler_mode_manual':
      return t('Manual scheduling')
    case 'paused':
    case 'manual_paused':
      return t('Paused for routing')
    case 'drain':
    case 'draining':
      return t('Existing sessions only')
    case 'healthy':
      return t('Healthy')
    case 'open':
    case 'circuit_open':
      return t('Soft exit after health failures')
    case 'circuit_opened_after_failures':
      return t('Soft exit started after repeated upstream failures')
    case 'half_open':
      return t('Recovery probe')
    case 'disabled':
      return t('Disabled')
    case 'quarantined':
      return t('In quarantine')
    case 'unknown':
      return t('Health awaiting validation')
    case 'api':
      return t('Upstream API rate')
    case 'verified_export_and_bill_fallback':
      return t('Verified billing fallback')
    case 'name_suffix_fallback':
      return t('Channel name fallback')
    case 'stale':
      return t('Expired rate')
    case 'affinity_retained':
      return t('Kept session affinity')
    case 'lowest_rate':
      return t('Lowest eligible rate')
    case 'manual_priority':
      return t('Manual priority')
    case 'no_eligible_capacity':
    case 'capacity_exhausted':
      return t('No eligible capacity')
    case 'zero_weight':
      return t('Zero weight excludes new sessions')
    case 'recovery_probe_in_flight':
      return t('Recovery probe already running')
    case 'manual_probe_requested':
      return t('Detection queued')
    case 'price_unknown':
      return t('Price unavailable')
    case 'channel_added':
    case 'channel_discovered':
      return t('Channel discovered')
    case 'channel_deleted':
    case 'channel_removed':
      return t('Channel removed')
    case 'channel_updated':
      return t('Channel connection changed')
    case 'channel_identity_changed':
      return t('Connection changed; previous health and manual rate reset')
    case 'attempt':
      return t('Upstream attempt')
    case 'selection':
      return t('Channel selected')
    case 'probe':
      return t('Background probe')
    case 'health':
      return t('Health change')
    case 'config':
      return t('Scheduling mode change')
    case 'policy':
    case 'channel_policy_updated':
      return t('Channel policy change')
    case 'success':
    case 'completed':
      return t('Success')
    case 'failure':
    case 'upstream_failure':
      return t('Failure')
    case 'first_upstream_event_timeout':
      return t('First upstream event timed out')
    case 'ignored':
      return t('Excluded from health metrics')
    case 'recovery_probe_started':
      return t('Recovery probe started')
    case 'recovery_probe_success':
      return t('Recovery probe succeeded')
    case 'recovery_probe_failed':
      return t('Recovery probe failed')
    case 'recovery_probe_canceled':
      return t('Recovery probe canceled')
    case 'recovery_completed':
      return t('Recovery completed')
    case 'recovery_blocked_cheaper':
      return t('Recovery paused: cheaper candidate available')
    case 'recovery_waiting_cheaper_confirmation':
      return t('Waiting for cheaper channel confirmation')
    case 'recovery_price_unknown':
      return t('Recovery paused: price unavailable')
    case 'recovery_waiting_interval':
      return t('Waiting for recovery interval')
    case 'recovery_probe_due':
      return t('Recovery probe due')
    case 'recovery_capacity_exhausted':
      return t('No eligible capacity')
    case 'recovery_manually_paused':
      return t('Paused for routing')
    case 'recovery_observation_mode':
      return t('Observation only')
    case 'recovery_no_due_candidate':
      return t('Waiting for probe eligibility')
    case 'recovery_context_missing':
      return t('Recovery paused: missing model or group')
    case 'recovery_price_changed':
      return t('Recovery paused: price changed')
    case 'recovery_storage_unavailable':
      return t('Recovery paused: storage unavailable')
    case 'recovery_probe_abandoned':
      return t('Recovery probe interrupted; rescheduled')
    case 'idle_probe':
      return t('Idle health probe')
    case 'idle_probe_started':
      return t('Idle keepalive started')
    case 'idle_probe_due':
      return t('Idle health probe due')
    case 'idle_probe_waiting_interval':
      return t('Waiting for idle health interval')
    case 'idle_probe_in_flight':
      return t('Idle health probe running')
    case 'idle_probe_circuit_open':
      return t('Soft exit after health failures')
    case 'idle_probe_success':
      return t('Idle health probe succeeded')
    case 'idle_probe_failed':
      return t('Idle health probe failed')
    case 'idle_probe_canceled':
      return t('Idle health probe canceled')
    case 'idle_probe_abandoned':
      return t('Idle health probe interrupted; rescheduled')
    case 'idle_probe_storage_unavailable':
      return t('Idle health checks paused: storage unavailable')
    case 'idle_probe_unsupported':
      return t(
        'Automatic probes skipped: this route cannot send a low-reasoning text probe'
      )
    case 'probe_model_not_selected':
      return t('Automatic probes skipped: model not selected')
    case 'probe_alias_covered':
      return t('Alias covered by the same upstream model probe')
    case 'probe_models_updated':
      return t('Probe model selection updated')
    case 'probe_alias_waiting_confirmation':
      return t(
        'Waiting for the same upstream model to finish recovery confirmation'
      )
    case 'probe_alias_waiting_interval':
      return t('Waiting for the shared upstream model probe interval')
    default:
      if (value.startsWith('upstream_state_')) {
        return t('Upstream-owned state: {{kind}}', {
          kind: value.slice('upstream_state_'.length),
        })
      }
      if (value.startsWith('filter_')) {
        return t('Request capability filter: {{kind}}', {
          kind: value.slice('filter_'.length),
        })
      }
      return value ? translateServerText(t, value) : '—'
  }
}

export function schedulerOutcomeLabel(value: string, t: TFunction): string {
  switch (value) {
    case 'unreplayable_upstream_action':
      return t('Upstream action may already have run; automatic replay stopped')
    case 'failed':
      return t('Failure')
    case 'incomplete':
      return t('Response incomplete')
    case 'done':
      return t('Completion marker received')
    case 'eof':
      return t('Upstream connection ended')
    case 'client_gone':
      return t('Client disconnected')
    case 'scanner_error':
      return t('Stream read failed')
    case 'handler_stop':
      return t('Response handler stopped')
    case 'panic':
      return t('Gateway handler crashed')
    case 'ping_fail':
      return t('Downstream keepalive failed')
    case 'completed':
      return t('Completed normally')
    case 'interrupted':
      return t('Interrupted')
    case 'canceled':
    case 'cancelled':
      return t('Canceled')
    case 'rejected':
      return t('Rejected')
    case 'timeout':
      return t('Timed out')
    case 'unknown':
      return t('Outcome unknown')
    case 'none':
      return t('No failure attribution')
    case 'upstream':
      return t('Upstream')
    case 'gateway':
      return t('Gateway')
    case 'request':
      return t('Request')
    case 'client_or_network':
      return t('Client or network')
    case 'undetermined':
      return t('Cause unconfirmed')
    default:
      return schedulerLabel(value, t)
  }
}
