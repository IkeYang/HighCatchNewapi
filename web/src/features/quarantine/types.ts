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
export type QuarantineProtocol = 'responses' | 'chat_completions'
export interface QuarantineInput {
  name: string
  base_url: string
  key: string
  groups: string[]
  multiplier: number
  protocol: QuarantineProtocol
  monitoring_enabled?: boolean
}
export interface QuarantineResult {
  model?: string
  reasoning_effort?: 'low'
  can_approve?: boolean
  id: string
  timestamp: number
  latency_ms: number
  success: boolean
  reason: string
  html?: string
  input_tokens: number
  output_tokens: number
}
export interface QuarantineUpstream {
  probe_models?: string[]
  available_models?: string[]
  unsupported_probe_models?: string[]
  model_schedule?: {
    model: string
    next_probe_at: number
    last_probe_at: number
  }[]
  id: number
  channel_id?: number
  source_channel_id?: number
  monitoring_enabled: boolean
  can_delete: boolean
  can_delete_source?: boolean
  source_missing: boolean
  monitoring_unavailable_reason?: string
  name: string
  base_url: string
  groups: string[]
  multiplier: number
  protocol: QuarantineProtocol
  status: 'pending' | 'paused' | 'approved' | 'admitting' | 'importing'
  created_at: number
  next_probe_at: number
  last_probe_at: number
  in_flight: boolean
  last_result?: QuarantineResult
  result_count: number
  can_approve: boolean
}
export interface QuarantineList {
  probe_models?: string[]
  items: QuarantineUpstream[]
  interval_minutes: number
  model: string
  reasoning_effort: string
  prompt: string
  retained_results_per_upstream: number
}
export interface QuarantineResults {
  upstream: QuarantineUpstream
  results: QuarantineResult[]
  total: number
  page: number
  size: number
}

export interface QuarantineProxyConfig {
  enabled: boolean
  protocol: 'http' | 'https' | 'socks5' | 'socks5h'
  host: string
  port: number
  username: string
  has_password: boolean
}
export interface QuarantineEditConfig {
  id: number
  revision: number
  channel_type: number
  name: string
  base_url: string
  groups: string[]
  multiplier: number
  protocol: QuarantineProtocol
  models: string[]
  model_mapping: Record<string, string>
  max_concurrency: number
  priority: number
  weight: number
  has_key: boolean
  credential_kind: 'oauth' | 'api_key' | 'unsupported'
  proxy: QuarantineProxyConfig
  monitoring_enabled: boolean
}
export type QuarantineEditInput = Partial<
  Pick<
    QuarantineEditConfig,
    | 'name'
    | 'base_url'
    | 'groups'
    | 'multiplier'
    | 'protocol'
    | 'models'
    | 'model_mapping'
    | 'max_concurrency'
    | 'priority'
    | 'weight'
  >
> & {
  revision: number
  key?: string
  proxy?: Omit<QuarantineProxyConfig, 'has_password'> & { password?: string }
}
