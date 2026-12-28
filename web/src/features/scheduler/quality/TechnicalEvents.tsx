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
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'

import { Pager } from '../pools/Fields'
import type { Replay, Round } from './types'
import { useText } from './use-text'

const size = 5

// Never associate a fault with evidence that appeared after the attempt.
function priorRound(rows: Round[], at: number) {
  let lo = 0
  let hi = rows.length
  while (lo < hi) {
    const mid = Math.floor((lo + hi) / 2)
    if (rows[mid].at <= at) lo = mid + 1
    else hi = mid
  }
  return lo - 1
}

export function TechnicalEvents(props: {
  result: Pick<Replay, 'counts' | 'faults' | 'rows'>
  zone: string
  select: (index: number) => void
}) {
  const { t } = useTranslation()
  const { clock, number } = useText(props.zone)
  const [page, setPage] = useState(0)
  const { counts, rows } = props.result
  const faults = props.result.faults ?? []
  if (!counts && !faults.length) return null
  const start =
    Math.min(page, Math.max(0, Math.ceil(faults.length / size) - 1)) * size
  const metrics = counts
    ? ([
        [t('Normal first placements'), counts.normal],
        [t('Existing affinity'), counts.affinity],
        [t('Retry attempts'), counts.retry],
        [t('Rescue attempts'), counts.rescue],
        [t('Canceled requests'), counts.canceled],
        [t('Shadow requests'), counts.shadow],
        [t('Other placements'), counts.other],
        [t('Upstream technical failures'), counts.technical],
        [t('Completed on another channel'), counts.recovered],
      ] as const)
    : []
  const marks = faults.slice(start, start + size).map((fault, offset) => ({
    ...fault,
    key: [fault.at, fault.channel_id, start + offset].join('-'),
    round: priorRound(rows, fault.at),
  }))
  return (
    <section className='space-y-2 border-t pt-3 text-xs'>
      <h4 className='text-sm font-medium'>
        {t('Recorded routing events for all accounts in this model')}
      </h4>
      {counts && (
        <dl className='flex flex-wrap gap-x-4 gap-y-1'>
          {metrics.map(([name, value]) => (
            <div className='flex gap-1' key={name}>
              <dt className='text-muted-foreground'>{name}</dt>
              <dd className='font-medium tabular-nums'>{number(value)}</dd>
            </div>
          ))}
        </dl>
      )}
      {faults.length > 0 && (
        <>
          <p className='text-muted-foreground'>
            {t('A technical failover alone does not confirm a session rebind.')}
          </p>
          <div className='flex flex-col items-start gap-1'>
            {marks.map((mark) => (
              <Button
                key={mark.key}
                type='button'
                size='sm'
                variant='ghost'
                className='h-auto max-w-full flex-wrap justify-start gap-1 text-start whitespace-normal'
                disabled={mark.round < 0}
                onClick={() => props.select(mark.round)}
              >
                <span className='text-destructive'>
                  {t('Upstream technical failure')}
                </span>
                #{mark.channel_id} · {clock(mark.at)}
                {mark.recovered_to != null && (
                  <span>
                    → #{mark.recovered_to} · {t('Completed on another channel')}{' '}
                    · {clock(mark.completed_ms)}
                  </span>
                )}
              </Button>
            ))}
          </div>
          <Pager
            page={start / size}
            size={size}
            total={faults.length}
            onChange={setPage}
          />
        </>
      )}
    </section>
  )
}
