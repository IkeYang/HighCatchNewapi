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
import type { PoolId } from '../pools/types'

export type SourceRow = {
  account_id: number
  channel_id: number
  name: string
  priority: number
  priority_at_import?: number
  concurrency: number
  model_count: number
  authorized_models: number
  state: 'new' | 'attach' | 'changed' | 'restricted' | 'linked'
}

export type ReplayItem = {
  account_id: number
  samples: number
  upstream_errors: number
  cache_pct: number
  reference_multiplier: number
  multiplier_only: boolean
  share: number
  allocated: number
}

export type Replay = {
  pricing_basis?: string
  model: string
  status: string
  weights_version: string
  quality_source: 'assumed_pass'
  observed_cache_pct: number
  projected_cache_pct: number | null
  cache_goal_pct: number
  sampled: number
  upstream_errors: number
  joint_models: number
  billed_multiplier: number
  first_ten: number[]
  simulated_dispatches: number
  items: ReplayItem[]
}
export type SourceSnapshot = {
  pool_id: PoolId
  version: number
  as_of: number
  digest: string
  accounts: SourceRow[]
  local_only: number[]
  models: string[]
  replay?: Replay
}
export function selectable(row: SourceRow) {
  return row.state === 'new' || row.state === 'attach'
}
