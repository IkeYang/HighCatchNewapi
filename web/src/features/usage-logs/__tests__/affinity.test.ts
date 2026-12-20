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
import { expect, it } from 'vitest'

import { affinityEvidenceLabel } from '../lib/affinity'

it('labels rule-only metadata without claiming the route reused a binding', () => {
  expect(
    affinityEvidenceLabel({ rule_matched: true, binding_hit: false })
  ).toBe('Session rule matched only')
})

it('reports a confirmed binding hit and does not infer hits from legacy rule names', () => {
  expect(affinityEvidenceLabel({ rule_matched: true, binding_hit: true })).toBe(
    'Session binding used'
  )
  expect(affinityEvidenceLabel({ rule_name: 'Old rule' })).toBe(
    'Legacy affinity metadata; binding use was not recorded'
  )
})
