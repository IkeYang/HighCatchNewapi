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
import { createInstance } from 'i18next'
import { beforeAll, describe, expect, it } from 'vitest'

import { policyFormDefaults, policyFormSchema, toChannelPolicy } from '../lib/policy-form'

const i18n = createInstance()
beforeAll(async () => { await i18n.init({ lng: 'en', resources: {}, initAsync: false }) })

const defaults = () => policyFormDefaults({ mode: 'auto', priority: null, weight: null, max_concurrency: 0, manual_rate: null })

describe('scheduler policy validation', () => {
  it('clears nullable overrides while preserving an explicit zero weight', () => {
    const values = policyFormSchema(i18n.t).parse({ ...defaults(), weight: '0', reason: '  drain new sessions  ' })
    expect(toChannelPolicy(values)).toEqual({ mode: 'auto', priority: null, weight: 0, max_concurrency: 0, manual_rate: null, reason: 'drain new sessions' })
  })

  it.each([
    ['manual_rate', '0'], ['manual_rate', '101'], ['manual_rate', 'NaN'],
    ['weight', '-1'], ['weight', '0.5'], ['priority', 'abc'],
    ['max_concurrency', '-1'], ['max_concurrency', '1.5'],
    ['weight', '1000001'], ['priority', '-1000001'], ['max_concurrency', '1000001'],
  ])('rejects invalid %s value %s before a write', (field, value) => {
    expect(policyFormSchema(i18n.t).safeParse({ ...defaults(), [field]: value }).success).toBe(false)
  })

  it('preserves a precise manual procurement rate', () => {
    const values = policyFormSchema(i18n.t).parse({ ...defaults(), manual_rate: '0.135', priority: '-2', max_concurrency: '2' })
    expect(toChannelPolicy(values)).toMatchObject({ manual_rate: 0.135, priority: -2, max_concurrency: 2 })
  })
})
