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
import { Progress } from '@/components/ui/progress'
import { cn } from '@/lib/utils'

import { usePoolText } from '../pools/labels'

// All inputs use a 0–100 scale. A missing reading must not resemble a real zero.
export function ScoreMeter(props: {
  value?: number | null
  label: string
  tone?: 'current' | 'weight' | 'target'
  percent?: boolean
}) {
  const { number, pct } = usePoolText()
  const value = props.value
  if (value == null || !Number.isFinite(value)) return <>—</>
  return (
    <div className='flex min-w-24 items-center gap-2 tabular-nums'>
      <Progress
        value={value}
        aria-label={props.label}
        className={cn(
          'w-14 shrink-0 [&_[data-slot=progress-track]]:h-1.5 [&_[data-slot=progress-indicator]]:rounded-full',
          props.tone === 'current' &&
            '[&_[data-slot=progress-indicator]]:bg-slate-500',
          props.tone === 'weight' &&
            '[&_[data-slot=progress-indicator]]:bg-indigo-500',
          (!props.tone || props.tone === 'target') &&
            '[&_[data-slot=progress-indicator]]:bg-teal-600 dark:[&_[data-slot=progress-indicator]]:bg-teal-400'
        )}
      />
      <strong className='font-semibold!'>
        {props.percent ? pct(value) : number(value)}
      </strong>
    </div>
  )
}
