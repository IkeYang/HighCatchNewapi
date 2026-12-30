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
import timezone from 'dayjs/plugin/timezone'
import utc from 'dayjs/plugin/utc'

import dayjs from '@/lib/dayjs'

dayjs.extend(utc)
dayjs.extend(timezone)

const layout = 'YYYY-MM-DDTHH:mm:ss'

// datetime-local carries wall time only. Do not let the browser silently
// reinterpret a Beijing window in the administrator's local timezone.
export function displayTime(instant: string, zone: string) {
  return dayjs.utc(instant).tz(zone).format(layout)
}

export function parseTime(value: string, zone: string) {
  if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2})?$/.test(value)) return
  const wall = value.length === 16 ? `${value}:00` : value
  try {
    const d = dayjs.tz(wall, zone)
    if (d.isValid() && d.format(layout) === wall) return d.toDate()
  } catch {
    return
  }
}
