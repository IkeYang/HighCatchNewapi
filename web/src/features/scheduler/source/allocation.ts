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
import { useTranslation } from 'react-i18next'

import { usePoolText } from '../pools/labels'
import type { Metric, Plan, PoolId } from '../pools/types'

export type Profile = 'original' | 'balanced' | 'conservative' | 'aggressive'
export type Mix = { quality: number; calibrated: number; economy: number }
export type Comparison = {
  name: Profile
  weights: Mix
  shares: number[] | null
  metrics: Metric | null
  spread: number | null
  peak: number
  sources: number
}
export type Breakdown = {
  quality: number[]
  calibrated: number[]
  economy: number[]
  fallback: boolean
  blocked?: string[]
}
export type Allocation = {
  pool_id: PoolId
  model: string
  version: number
  routing_version: number
  selected: Profile
  default_profile: Profile
  overridden: boolean
  effective_mode: 'off' | 'shadow' | 'active'
  group_scope: number
  live_scope: number
  group_digest: string
  model_digest: string
  updating: boolean
  profiles: Comparison[]
  actual: {
    count: number
    by_channel: Record<number, number>
    excluded: number
    truncated: boolean
    window_seconds: number
  }
  plan: Plan | null
}
export const colors = ['#0f9887', '#3e74d9', '#e29a33']
export const pieces = ['quality', 'calibrated', 'economy'] as const
export const channelColors = [
  '#3377ce',
  '#169781',
  '#df9140',
  '#8464ca',
  '#3698ae',
  '#cd6485',
  '#5c8a4f',
  '#934b9b',
  '#b77940',
  '#4a7899',
  '#6e7480',
]
export function useAllocation() {
  const { t } = useTranslation()
  const { rate, money, pct, number } = usePoolText()
  const names: Record<Profile, string> = {
    original: t('Original calculation'),
    conservative: t('Conservative'),
    balanced: t('Balanced'),
    aggressive: t('Aggressive'),
  }
  const descriptions: Record<Profile, string> = {
    original: t('Original calculation'),
    conservative: t('Favor high grades and diversify suppliers'),
    balanced: t('Balance the original mix, quality and cost'),
    aggressive: t('Favor lower procurement cost within the limits'),
  }
  const legend = {
    quality: t('Quality first'),
    calibrated: t('Original mix'),
    economy: t('Cost first'),
  }
  function amount(p: Plan | null, n: number | null | undefined) {
    if (n == null || !p) return '—'
    if (p.pricing_basis === 'sub_rate_5') return rate(n)
    return money(n * p.score_scale_micros, p.currency)
  }
  function percent(value: number | null | undefined) {
    return value == null ? '—' : pct(value * 100)
  }
  function delta(v: number | null) {
    if (v === null) return '—'
    const clean = Math.abs(v) < 0.00005 ? 0 : v * 100
    return `${clean > 0 ? '+' : ''}${number(clean)} ${t('pp')}`
  }
  return { names, descriptions, legend, amount, percent, delta }
}
