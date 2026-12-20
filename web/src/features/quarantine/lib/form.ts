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

export function quarantineFormSchema(t: TFunction) {
  return z.object({
    name: z.string().trim().min(1, t('Enter an upstream name')).refine((value) => Array.from(value).length <= 80, t('Use at most 80 characters')),
    base_url: z.string().trim().max(2048).refine((value) => {
      try {
        const url = new URL(value)
        return ['https:', 'http:'].includes(url.protocol) && !url.username && !url.password && !url.search && !url.hash
      } catch { return false }
    }, t('Enter an HTTP or HTTPS URL without credentials, query or fragment')),
    key: z.string().trim().min(1, t('Enter the upstream API key')).max(8192).refine((value) => !/[\r\n\0]/.test(value), t('The API key cannot contain line breaks')),
    groups: z.array(z.string().trim().min(1).refine((value) => !/[,\r\n\0]/.test(value))).min(1, t('Select at least one target group')).max(8, t('Select at most eight groups')).refine((values) => new TextEncoder().encode(values.join(',')).length <= 64, t('Combined group names must fit within 64 bytes')),
    multiplier: z.string().refine((value) => Number.isFinite(Number(value)) && Number(value) > 0 && Number(value) <= 100, t('Rate must be greater than zero and at most 100')),
    protocol: z.enum(['responses', 'chat_completions']),
    monitoring_enabled: z.boolean(),
  })
}
export type QuarantineFormValues = z.infer<ReturnType<typeof quarantineFormSchema>>
export const quarantineFormDefaults: QuarantineFormValues = { name: '', base_url: '', key: '', groups: ['default'], multiplier: '', protocol: 'responses', monitoring_enabled: true }
