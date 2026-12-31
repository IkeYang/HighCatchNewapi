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
import type { Replay } from '../quality/types'

export function summarizeVariant(
  rows: Replay['rows'],
  focus: string,
  to: number,
  adjusted: boolean
) {
  let samples = 0,
    stops = 0,
    held = 0,
    integral = 0,
    covered = 0,
    expense = 0,
    charged = 0,
    cache = 0,
    measured = 0
  for (const [i, row] of rows.entries()) {
    const elapsed = Math.max(0, (rows[i + 1]?.at ?? to) - row.at)
    let share = 0,
      rateSum = 0,
      cacheSum = 0,
      hasPrices = true,
      hasCache = true
    for (const lane of row.lanes) {
      if (focus && lane.id !== focus) continue
      const pt = adjusted ? lane.adjusted : lane.current
      if (lane.observed && pt.x != null) samples++
      if (pt.entered) stops++
      if (pt.h === 0) held += elapsed
      if (pt.h != null && pt.x != null) {
        integral += pt.h * elapsed
        covered += elapsed
      }
      if (!pt.feasible) continue
      share += pt.feasible
      if (lane.cost_rate == null) hasPrices = false
      else rateSum += (pt.feasible * lane.cost_rate) / 100
      if (lane.cache_pct == null) hasCache = false
      else cacheSum += (pt.feasible * lane.cache_pct) / 100
    }
    if (!focus && Math.abs(share - 100) < 0.00001) {
      if (hasPrices) {
        charged += elapsed
        expense += rateSum * elapsed
      }
      if (hasCache) {
        measured += elapsed
        cache += cacheSum * elapsed
      }
    }
  }
  return {
    samples,
    stops,
    minutes: held / 60000,
    mean: covered ? integral / covered : null,
    rate: charged ? expense / charged : null,
    cache: measured ? cache / measured : null,
  }
}
