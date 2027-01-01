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
import type { PoolId, SubCacheReference } from '../pools/types'

export type InputName = 'cost_rate' | 'q_pct' | 'cache_pct'
export type Manual = Partial<Record<InputName, number>>
export type InputRow = {
  channel_id: number
  name: string
  credential_revision: string
  actual_model: string
  saved: Manual
  cost_rate: number | null
  cost_source: string
  cost_until: number
  q_pct: number | null
  quality_source: string
  cache_pct: number | null
  cache_source: string
  sub_cache?: SubCacheReference
  model_count: number
  scored: number
  quality_models: number
  cached: number
  cache_models: number
  eligible: number
  selected: number
  state: string
  share: number
}
export type InputData = {
  fixed_gateway?: boolean
  pool_id: PoolId
  version: number
  model: string
  sub_rate: number | null
  manual_sub_rate: number | null
  net_rate: number | null
  revenue_source: string
  as_of: number
  sub_at: number
  quality_at: number
  engine_mode: string
  online: boolean
  armed_models: number
  active_models: number
  ready_models: number
  models: string[]
  waiting_models: string[]
  unroutable_models: string[]
  entries: InputRow[]
}

export type Draft = Partial<Record<InputName, string>>
export type Edits = Record<number, Draft>
export const fields: InputName[] = ['cost_rate', 'q_pct', 'cache_pct']

export function oldValue(n: number | undefined | null) {
  return n == null ? '' : String(n)
}
export function validValue(raw: string, rate = false) {
  if (!raw.trim()) return true
  if (!/^(?:\d+(?:\.\d{0,6})?|\.\d{1,6})$/.test(raw.trim())) return false
  const x = Number(raw)
  return x <= 100 && (rate ? x >= 0.000001 : x >= 0)
}
export function prepareRows(data: InputData, edits: Edits) {
  const entries = []
  let errors = false
  for (const row of data.entries) {
    const draft = edits[row.channel_id]
    if (!draft) continue
    const values: Manual = {}
    let changed = false
    for (const key of fields) {
      const value = (draft[key] ?? oldValue(row.saved[key])).trim()
      if (!validValue(value, key === 'cost_rate')) errors = true
      if (value !== oldValue(row.saved[key])) changed = true
      if (value) values[key] = Number(value)
    }
    if (changed) {
      entries.push({
        ...values,
        model: data.model,
        actual_model: row.actual_model,
        channel_id: row.channel_id,
        credential_revision: row.credential_revision,
      })
    }
  }
  return { entries, errors }
}
