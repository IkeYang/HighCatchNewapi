import type { PolicyEvent } from './api'

export function displayedPolicyReason(
  event: PolicyEvent,
  events: PolicyEvent[]
) {
  // Older records used client_gone for the scheduler's child-context timeout.
  // The explicit timeout event on the same attempt provides the missing source.
  if (
    !event.diagnostic &&
    event.decision.reason === 'request_context_done' &&
    event.delivery?.phase === 'before_delivery' &&
    events.some(
      (next) =>
        next.attempt === event.attempt && next.decision.action === 'timeout'
    )
  ) {
    return 'scheduler_wait_timeout'
  }
  return event.decision.reason
}

export function recoverySummary(events?: PolicyEvent[]) {
  const last = events?.at(-1)
  if (
    last?.decision.action === 'stop' &&
    last.decision.reason === 'request_context_done'
  ) {
    return 'Downstream connection ended; recovery stopped'
  }
  if (
    !events?.some(
      (event) =>
        event.delivery ||
        event.decision.action === 'retry' ||
        event.decision.reason === 'first_delivery_budget'
    )
  ) {
    return null
  }
  if (last?.decision.action === 'success') {
    const channels = new Set(
      events.map((event) => event.channel_id).filter(Boolean)
    )
    if (channels.size <= 1) return 'Recovered by retrying the original channel'
    return 'Recovered by automatic channel switching'
  }
  if (events.some((event) => event.delivery?.phase === 'after_delivery')) {
    return 'Output already delivered; automatic switching stopped'
  }
  if (last?.decision.action === 'retry') {
    return 'Fallback scheduled; see the final log with the same request ID'
  }
  return 'Automatic recovery did not complete; check the stop reason'
}

export function responseOutcome(
  events?: PolicyEvent[],
  stream?: { response_status?: string; status?: string }
) {
  const last = events?.at(-1)
  if (stream?.response_status === 'failed') {
    return 'Response failed'
  }
  if (stream?.response_status === 'incomplete') return 'Response incomplete'
  if (
    stream?.response_status === 'cancelled' ||
    stream?.response_status === 'canceled'
  ) {
    return 'Response cancelled'
  }
  const diagnostic = events
    ?.filter((event) => event.diagnostic)
    .at(-1)?.diagnostic
  if (
    diagnostic?.origin !== 'upstream' &&
    (diagnostic?.cancellation === 'downstream_context_canceled' ||
      diagnostic?.cancellation === 'request_deadline')
  ) {
    return 'Response cancelled'
  }
  if (last?.decision.action === 'stop') {
    if (last.decision.reason === 'request_context_done') {
      return 'Response cancelled'
    }
    return 'Response failed'
  }
  if (last?.decision.action === 'retry') {
    return 'Attempt failed; recovery pending'
  }
  if (stream?.status === 'error') return 'Response failed'
  if (
    stream?.response_status === 'completed' ||
    last?.decision.action === 'success'
  ) {
    return 'Response completed'
  }
  return null
}
