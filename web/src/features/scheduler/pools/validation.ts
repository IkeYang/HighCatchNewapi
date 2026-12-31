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
import { z } from 'zod'

import type { Entry, Panel, Policy } from './types'

const percent = z.number().min(0).max(100)
const bp = z.number().int().min(0).max(10000)
const identifier = z.string().regex(/^[A-Za-z0-9][A-Za-z0-9_./:+@-]{0,127}$/)
const weight = z.number().min(0).max(5)
export const rulesSchema = z
  .object({
    reserve_bp: bp,
    thresholds: z.object({
      first_pct: percent,
      final_pct: percent,
      q_pct: percent,
      cache_pct: percent,
      cache_ideal_pct: percent,
      buffer_pp: z.number().min(0).max(20),
      failure_buffer_pp: z.number().min(0).max(20),
    }),
    limits: z.object({
      new_pct: percent,
      bad_pct: percent,
      cumulative_pct: z.array(percent).length(4),
      avoid_consecutive_weak: z.boolean(),
    }),
    weights: z.object({
      cost: weight,
      quality: weight,
      cache: weight,
      risk_lambda: z.number().min(0).max(1),
    }),
  })
  .superRefine((p, ctx) => {
    const invalid = (key: string) =>
      ctx.addIssue({
        code: 'custom',
        path: [key],
        message: 'Invalid parameters',
      })
    if (p.thresholds.cache_ideal_pct < p.thresholds.cache_pct) {
      invalid('thresholds')
    }
    if (p.weights.cost + p.weights.cache + p.weights.quality === 0) {
      invalid('weights')
    }
    if (
      p.limits.cumulative_pct.some((cap, i, all) => i > 0 && cap < all[i - 1])
    ) {
      invalid('limits')
    }
  })
export const policySchema = rulesSchema
  .safeExtend({
    model: z.string().min(1).max(128),
    strategy: z.enum(['auto', 'native', 'fixed']),
    inherit: z.boolean(),
    tariff_id: identifier,
    unit_id: identifier,
    currency: z.string().regex(/^[A-Z]{3}$/),
    score_scale_micros: z.number().int().positive().max(9e15),
    members: z
      .array(
        z.object({
          channel_id: z.number().int().positive(),
          credential_revision: identifier,
          source_id: identifier,
          role: z.enum(['primary', 'reserve']),
          target_bp: bp,
        })
      )
      .min(1),
  })
  .superRefine((p, ctx) => {
    const invalid = (key: string) =>
      ctx.addIssue({
        code: 'custom',
        path: [key],
        message: 'Invalid parameters',
      })
    if (
      new Set(p.members.map((m) => m.channel_id)).size !== p.members.length ||
      p.members.some((m) => m.role === 'reserve' && m.target_bp !== 0)
    ) {
      invalid('members')
    }
    if (
      p.strategy === 'fixed' &&
      p.members.reduce((total, m) => total + m.target_bp, 0) !== 10000
    ) {
      invalid('members')
    }
  })

export function member(entry: Entry): Policy['members'][number] {
  return {
    channel_id: entry.channel_id,
    credential_revision: entry.credential_revision,
    source_id: 'unknown',
    role: 'primary',
    target_bp: 0,
  }
}
export function initialPolicy(props: Panel): Policy {
  const saved = props.modelSettings?.draft ?? props.modelSettings?.current
  if (saved) return { ...saved, ...(saved.inherit ? props.pool.defaults : {}) }
  return {
    ...props.pool.defaults,
    model: props.model,
    inherit: true,
    strategy: 'auto',
    tariff_id: 'standard',
    unit_id: 'text-v1',
    currency: 'CNY',
    score_scale_micros: 1000000,
    members: props.entries.filter((e) => e.supported && e.enabled).map(member),
  }
}

export function rowIsCurrent(policy: Policy, entries: Entry[]): boolean {
  return policy.members.every((m) =>
    entries.some(
      (e) =>
        e.channel_id === m.channel_id &&
        m.credential_revision === e.credential_revision &&
        e.supported
    )
  )
}
