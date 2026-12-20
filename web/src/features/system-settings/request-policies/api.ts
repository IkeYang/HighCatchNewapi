import type { SelectionDecision, UserOutcome } from '@/features/scheduler/types'
import { api } from '@/lib/api'
import { requireServerSuccess } from '@/lib/server-error-message'

export type PolicyConfig = {
  options: Record<string, string>
}
export type PolicyDecision = { action: string; reason: string; source: string }
export type PolicyEvent = {
  diagnostic?: {
    origin: string
    code: string
    type: string
    event?: string
    message_class?: string
    fingerprint?: string
    details_redacted?: boolean
    cancellation?: string
  }
  delivery?: {
    first_content_event?: string
    phase: string
    response_status?: string
    end_reason?: string
    input_tokens: number
    output_tokens: number
    usage_estimated: boolean
  }
  attempt: number
  channel_id?: number
  group?: string
  rule?: string
  status?: number
  error_code?: string
  error_source?: string
  elapsed_ms: number
  decision: PolicyDecision
  health?: string
  model?: string
  routing?: SelectionDecision | null
  outcome?: UserOutcome | null
}
type Response<T> = { success: boolean; message?: string; data: T }
export async function getPolicyConfig() {
  const response = await api.get<Response<PolicyConfig>>(
    '/api/option/request_policy'
  )
  return requireServerSuccess(response.data).data
}
export async function savePolicyConfig(options: Record<string, string>) {
  const response = await api.patch<Response<PolicyConfig>>(
    '/api/option/request_policy',
    { options }
  )
  return requireServerSuccess(response.data).data
}
