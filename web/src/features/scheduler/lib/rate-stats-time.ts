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
export type RatePeriod = 'today' | 'yesterday' | 'week' | 'month' | 'custom'
export type RateRange = { start: number; end: number }

const day = 86400
const offset = 8 * 3600

export function ratePresetRange(
  period: Exclude<RatePeriod, 'custom'>,
  now = Date.now()
): RateRange {
  const end = Math.floor(now / 1000) + 1
  const today = Math.floor((end - 1 + offset) / day) * day - offset
  if (period === 'yesterday') return { start: today - day, end: today }
  if (period === 'week') return { start: today - 6 * day, end }
  if (period === 'month') return { start: today - 29 * day, end }
  return { start: today, end }
}

// The shared picker renders device-local fields. Adapt its wall-clock values
// so this report consistently uses Beijing time, regardless of browser zone.
export function ratePickerDate(seconds: number): Date {
  const date = new Date((seconds + offset) * 1000)
  return new Date(
    date.getUTCFullYear(),
    date.getUTCMonth(),
    date.getUTCDate(),
    date.getUTCHours(),
    date.getUTCMinutes(),
    date.getUTCSeconds()
  )
}

export function ratePickerTimestamp(date: Date | undefined): number {
  if (!date || !Number.isFinite(date.getTime())) return Number.NaN
  return (
    Date.UTC(
      date.getFullYear(),
      date.getMonth(),
      date.getDate(),
      date.getHours(),
      date.getMinutes(),
      date.getSeconds()
    ) /
      1000 -
    offset
  )
}
