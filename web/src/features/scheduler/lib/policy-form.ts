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
import type { TFunction } from 'i18next'
import { z } from 'zod'

import type { ChannelPolicy } from '../types'

export function policyFormSchema(t: TFunction) {
  const integerOrEmpty = z.string().refine(
    (value) => value.trim() === '' || (Number.isSafeInteger(Number(value)) && /^-?\d+$/.test(value.trim())),
    t('Enter an integer or leave blank')
  )
  return z.object({
    mode: z.enum(['auto', 'manual', 'paused', 'drain']),
    priority: integerOrEmpty.refine(
      (value) => value.trim() === '' || Math.abs(Number(value)) <= 1_000_000,
      t('Priority must be between -1000000 and 1000000')
    ),
    weight: integerOrEmpty.refine(
      (value) => value.trim() === '' || (Number(value) >= 0 && Number(value) <= 1_000_000),
      t('Weight must be an integer from 0 to 1000000')
    ),
    max_concurrency: z.string().refine(
      (value) => /^\d+$/.test(value.trim()) && Number.isSafeInteger(Number(value)) && Number(value) <= 1_000_000,
      t('Concurrency must be an integer from 0 to 1000000')
    ),
    manual_rate: z.string().refine(
      (value) => value.trim() === '' || (Number.isFinite(Number(value)) && Number(value) > 0 && Number(value) <= 100),
      t('Rate must be greater than zero and at most 100')
    ),
    reason: z.string().max(160, t('Reason must be at most 160 characters')),
  })
}

export type PolicyFormValues = z.infer<ReturnType<typeof policyFormSchema>>

export function policyFormDefaults(policy: ChannelPolicy): PolicyFormValues {
  return {
    mode: policy.mode,
    priority: policy.priority?.toString() ?? '',
    weight: policy.weight?.toString() ?? '',
    max_concurrency: policy.max_concurrency.toString(),
    manual_rate: policy.manual_rate?.toString() ?? '',
    reason: '',
  }
}

export function toChannelPolicy(values: PolicyFormValues): ChannelPolicy & { reason: string } {
  return {
    mode: values.mode,
    priority: values.priority.trim() === '' ? null : Number(values.priority),
    weight: values.weight.trim() === '' ? null : Number(values.weight),
    max_concurrency: Number(values.max_concurrency),
    manual_rate: values.manual_rate.trim() === '' ? null : Number(values.manual_rate),
    reason: values.reason.trim(),
  }
}
