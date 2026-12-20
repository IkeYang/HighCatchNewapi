import type { TFunction } from 'i18next'

import { schedulerLabel } from '@/features/scheduler/lib/labels'

// Labels for the decision events recorded by the backend request policy state
// (reasons, sources and health), the session behaviors, and the auto-disable
// sources reported by the channel operations summary.
export function policyLabel(t: TFunction, value: string): string {
  switch (value) {
    case 'cache_original_context_preserved':
      return t(
        'Try the existing account with the original context before fallback'
      )
    case 'cache_preservation':
    case 'cache_original_context':
      return t('Preserve the original context and cache affinity')
    case 'scheduler_wait_timeout':
      return t('Scheduler wait expired; this is not a downstream disconnect')
    case 'downstream_context_canceled':
      return t('Downstream request context was cancelled')
    case 'request_deadline':
      return t('Request deadline expired')
    case 'downstream_write_failed':
      return t('Writing to the downstream connection failed')
    case 'capture_ready':
      return t('Conversation recovery capture is ready')
    case 'hosted_tool_not_recoverable':
      return t('Declared tool type is unsupported by trusted recovery')
    case 'unclassified_upstream_error':
      return t(
        'Unclassified upstream error; use its fingerprint for correlation'
      )
    case 'upstream_rate_limit':
      return t('Upstream message indicates a rate limit')
    case 'upstream_quota':
      return t('Upstream message indicates a quota limit')
    case 'upstream_timeout':
      return t('Upstream message indicates a timeout')
    case 'upstream_unavailable':
      return t('Upstream message indicates temporary unavailability')
    case 'upstream_authentication':
      return t('Upstream message indicates an authentication error')
    case 'upstream_context_limit':
      return t('Upstream message indicates a context limit')

    case 'actual_delivery_started':
      return t(
        'Started delivering response content; channel switching is now disabled'
      )
    case 'retry_before_delivery':
      return t(
        'Withhold the failed stream and retry another channel before delivery'
      )
    case 'first_delivery_budget':
      return t('No deliverable output within this attempt budget')
    case 'upstream_response_failed':
      return t('Upstream explicitly reported a failed response')
    case 'upstream_stream_interrupted':
      return t('Upstream stream ended without successful completion')
    case 'response_already_committed':
      return t('Output already delivered; automatic switching stopped')
    case 'stateful_request':
      return t(
        'Private context cannot safely move to another channel; retry with the original session'
      )
    case 'request_context_done':
      return t(
        'Downstream connection ended; restore the connection before retrying'
      )
    case 'upstream_failure':
      return t('Upstream request failed')
    case 'request_failed':
      return t('Request failed')
    case 'task_failed':
      return t('Task failed')
    case 'strict_session':
      return t('Session behavior prevents switching channels')
    case 'attempt_budget_exhausted':
      return t('Total attempt budget exhausted')
    case 'channel_error':
      return t('Channel error')
    case 'unrecognized_status':
      return t('Unrecognized status code')
    case 'task_accepted':
      return t('The task was accepted; submission cannot be replayed')
    case 'pinned_channel':
      return t('Fixed channel constraint')
    case 'local_rejection':
      return t('Request rejected locally')
    case 'non_retryable_error':
    case 'system_retry_exclusion':
      return t('System retry exclusion')
    case 'status_not_retryable':
      return t('Status is outside the retry rules')
    case 'retry_status_matched':
      return t('Status matches the retry rules')
    case 'session_rule_matched':
      return t('Session rule matched')
    case 'channel_selected':
      return t('Channel selected')
    case 'request_completed':
      return t('Request completed')
    case 'stream_not_successful':
      return t('Stream did not complete successfully')
    case 'channel':
      return t('Channel')
    case 'global':
      return t('Global default')
    case 'global_and_channel':
      return t('Global and channel settings')
    case 'session_rule':
      return t('Session rule')
    case 'system':
      return t('System constraint')
    case 'routing':
      return t('Channel selection')
    case 'upstream':
      return t('Upstream response')
    case 'transport':
      return t('Connection transport')
    case 'local':
      return t('Local check')
    case 'channel_constraint':
      return t('Fixed channel constraint')
    case 'unchanged':
      return t('Unchanged')
    case 'channel_disable_requested':
      return t('Channel disable requested')
    case 'key_disable_requested':
      return t('Current key disable requested')
    case 'off':
    case '':
      return t('Do not keep sessions')
    case 'prefer':
      return t('Prefer the original channel, allow switching')
    case 'strict':
      return t('Require the original channel')
    default:
      return schedulerLabel(value, t)
  }
}
