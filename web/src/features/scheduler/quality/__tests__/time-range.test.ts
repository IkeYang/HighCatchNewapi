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

import { displayTime, parseTime } from '../time-range'

it('interprets typed values in Beijing even when the browser uses another zone', () => {
  const utc = '2026-12-30T18:00:00.000Z'
  expect(displayTime(utc, 'Asia/Shanghai')).toBe('2026-12-31T02:00:00')
  expect(parseTime('2026-12-31T02:00', 'Asia/Shanghai')?.toISOString()).toBe(
    utc
  )
  expect(displayTime(utc, 'America/Los_Angeles')).toBe('2026-12-30T10:00:00')
  expect(
    parseTime('2026-12-30T10:00:00', 'America/Los_Angeles')?.toISOString()
  ).toBe(utc)
})
it('rejects incomplete times and skipped local hours during a daylight saving transition', () => {
  expect(parseTime('', 'UTC')).toBeUndefined()
  expect(parseTime('2026-03-08T02:30', 'America/Los_Angeles')).toBeUndefined()
  expect(parseTime('2026-02-30T09:00', 'Asia/Shanghai')).toBeUndefined()
})
