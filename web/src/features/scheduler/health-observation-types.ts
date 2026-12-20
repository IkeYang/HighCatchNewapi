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
import type { QuarantineResult } from '@/features/quarantine/types'

export interface HealthObservationChannel {
  channel_id: number
  name: string
  rank: number
  models: string[]
  groups: string[]
  rate?: number
  in_flight: boolean
  queued: boolean
  last_probe_at: number
  next_probe_at: number
  last_result?: QuarantineResult
  result_count: number
  unavailable_reason: string
}

export interface HealthObservationResult extends QuarantineResult {
  channel_id: number
  channel_name: string
}

export interface HealthObservationSnapshot {
  top_n: number
  interval_seconds: number
  probe_models: string[]
  unavailable_reason: string
  channels: HealthObservationChannel[]
  results: HealthObservationResult[]
}
