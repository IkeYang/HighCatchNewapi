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
import type {
  Pool,
  PoolId,
  Lane,
  Entry,
  Summary,
  Measurement,
  Metric,
  Rules,
} from '../pools/types'
import type { Reading } from '../quality/monitor-data'
import type {
  Config,
  Policy,
  Impact,
  State,
  PlanReference,
} from '../quality/types'

export type Tab =
  | 'inputs'
  | 'allocation'
  | 'replay'
  | 'monitor'
  | 'quality'
  | 'records'
export type Props = {
  id: PoolId
  group: Pool
  userId: number
  sensitive: boolean
  tab?: Tab
  channel?: number
  model?: string
  navigateTab: (tab?: Tab, model?: string, channel?: number) => void
  reload: () => void
  unavailable?: boolean
}
export type Profile = 'balanced' | 'conservative' | 'aggressive' | 'original'
export type Settings = Config & {
  profile: Profile
  presets: Record<Profile, Policy>
  profile_overrides: Record<string, Profile>
  rule_defaults?: Rules
  rule_drafts?: Record<string, Rules>
  profile_drafts?: Record<string, Profile>
}
export type Comparison = Impact & {
  missing_cache: Record<string, boolean>
  steps: number[]
  walk: number[][]
  short_weights: Record<
    string,
    Array<{ state?: State; standby?: boolean } | null>
  >
  channels: Record<string, number[]>
  base_shares: Record<string, number[]>
  metrics: Record<string, [Metric, Metric]>
  next: {
    policy: Policy
    profile?: Profile | 'inherit'
    inherit: boolean
    rules?: Rules
    rules_inherited?: boolean
  }
}
export type Remote = {
  monitor_only: boolean
  channel_id: number
  actual_model: string
  credential_revision: string
  latest: Reading
}
export type Mapping = {
  channel_id: number
  credential_revision: string
  model: string
  actual_model: string
  remote_channel_id: number
  remote_revision: string
  quality_only?: boolean
}
export type Link = Mapping & {
  source: string
  account_id: string
  generation: number
  binding_version: number
  from_ms: number
  until_ms: number
}
export type Directory = {
  version: number
  synced_ms: number
  fresh: boolean
  links: Link[] | null
  streams: Remote[]
  suggestions: Mapping[]
}
export type Weight = Lane & {
  maturity_n?: number
  cost_until?: number
  valid_until?: number
}
export type Row = {
  unsupported?: boolean
  accountReference?: Lane['sub_cache']
  entry: Entry
  lane?: Weight
  link?: Link
  remote?: Remote
  previous?: Link
  volume?: Measurement
}
export type Trial = {
  model: string
  version: number
  profile: Profile
  policy: Policy
  rules?: Rules
  scope: string
}
export type View = Props & {
  trial?: Trial
  probe?: string
  linkedPlan?: PlanReference
  followPlan: (
    target: 'quality' | 'replay',
    plan: PlanReference,
    channel?: number
  ) => void
  study: (value: Trial) => void
  adjust: (value: Trial) => void
  locate: (model: string, probe: string) => void
  name: string
  cfg: Settings
  published?: Summary['plan']
  summary?: Summary
  directory?: Directory
  rows: Row[]
  update: () => void
}
