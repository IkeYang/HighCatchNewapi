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
import { Link } from '@tanstack/react-router'
import { ArrowUpRight } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'

import { usePoolText } from '../pools/labels'
import type { Pool } from '../pools/types'
import {
  channelColors,
  colors,
  pieces,
  useAllocation,
  type Allocation,
  type Comparison,
} from './allocation'

type ViewProps = { data: Allocation; choice: Comparison; pool: Pool }

export function Distribution(props: ViewProps) {
  const { t } = useTranslation()
  const { number, word, clock, pct } = usePoolText()
  const { names, percent, amount, legend } = useAllocation()
  const { data, choice } = props
  const plan = data.plan
  const allocations =
    plan?.lanes
      .map((lane, i) => ({ lane, share: choice.shares?.[i] ?? 0, i }))
      .filter((x) => x.share > 1e-9)
      .sort((a, b) => b.share - a.share) ?? []
  const preview = choice.name !== data.selected
  const heading = preview
    ? t('Preview allocation')
    : t('Current target allocation')
  if (!plan || !choice.metrics || allocations.length === 0) {
    const counts = new Map<string, number>()
    for (const row of plan?.lanes ?? []) {
      counts.set(row.reason, (counts.get(row.reason) ?? 0) + 1)
    }
    return (
      <section className='bg-muted/25 flex flex-wrap items-center justify-between gap-4 rounded-xl border border-dashed p-5'>
        <div className='flex min-w-0 flex-col gap-2'>
          <h3 className='text-sm font-semibold'>
            {data.updating
              ? t('Recalculating allocation…')
              : t('No eligible mix yet')}
          </h3>
          <p className='text-muted-foreground text-xs'>
            {t(
              'A saved preference takes effect only when the model is ready and routing is active.'
            )}
          </p>
          <div className='flex flex-wrap gap-2'>
            {[...counts].map(([key, n]) => (
              <Badge key={key} variant='outline'>
                {word(key)} · {number(n)}
              </Badge>
            ))}
          </div>
        </div>
        <Button
          size='sm'
          variant='outline'
          render={
            <Link
              to='/pools/$pool'
              params={{ pool: data.pool_id }}
              search={{ tab: 'inputs' }}
            />
          }
        >
          {t('Cost and intelligence')} <ArrowUpRight />
        </Button>
      </section>
    )
  }
  let end = 0
  const rings = allocations.map((x) => {
    const start = end
    end += x.share * 100
    return `${channelColors[x.i % channelColors.length]} ${start}% ${end}%`
  })
  const hottest = allocations[0]
  const basis = plan.plan?.allocation_basis
  return (
    <section className='bg-card grid min-w-0 gap-5 rounded-xl border p-4 sm:p-5 xl:grid-cols-[1.25fr_1fr]'>
      <div className='flex min-w-0 flex-col gap-3'>
        <header className='flex flex-wrap items-center gap-2 text-sm font-semibold'>
          <h3>{heading}</h3>
          <Badge variant='secondary'>{names[choice.name]}</Badge>
          <span className='text-muted-foreground ml-auto text-xs font-normal'>
            {clock(plan.data_as_of)} UTC+8
          </span>
        </header>
        <div className='flex min-w-0 flex-wrap items-center justify-center gap-5 sm:flex-nowrap sm:justify-start'>
          <div
            role='img'
            aria-label={allocations
              .map(({ lane, share }) => `#${lane.channel_id} ${percent(share)}`)
              .join(', ')}
            className='grid size-36 shrink-0 place-items-center rounded-full sm:size-40'
            style={{ background: `conic-gradient(${rings.join(',')})` }}
          >
            <div className='bg-card flex size-[75%] flex-col items-center justify-center rounded-full'>
              <strong className='text-2xl font-semibold tracking-tight tabular-nums'>
                {percent(hottest.share)}
              </strong>
              <span className='text-muted-foreground text-xs'>
                #{hottest.lane.channel_id}
              </span>
            </div>
          </div>
          <ul className='flex max-h-48 w-full min-w-44 flex-1 flex-col gap-3 overflow-auto pr-2 text-xs'>
            {allocations.map(({ lane, share, i }) => (
              <li
                key={lane.channel_id}
                className='flex min-w-0 items-center gap-2'
              >
                <span
                  aria-hidden='true'
                  style={{
                    background: channelColors[i % channelColors.length],
                  }}
                  className='size-2.5 shrink-0 rounded-sm'
                />
                <span className='shrink-0 tabular-nums'>
                  #{lane.channel_id}
                </span>
                <span className='text-muted-foreground min-w-0 truncate'>
                  {
                    props.pool.catalog.find(
                      (c) => c.channel_id === lane.channel_id
                    )?.name
                  }
                </span>
                <b className='ml-auto tabular-nums'>{percent(share)}</b>
              </li>
            ))}
          </ul>
        </div>
      </div>
      <div className='flex min-w-0 flex-col justify-between gap-3 border-t pt-4 xl:border-t-0 xl:border-l xl:pt-0 xl:pl-5'>
        <h3 className='text-sm font-semibold'>{t('Why these shares?')}</h3>
        <dl className='grid grid-cols-3 gap-2'>
          {[
            [
              plan.pricing_basis === 'sub_rate_5'
                ? t('Comparable income')
                : t('Net revenue'),
              amount(
                plan,
                plan.revenue_micros == null
                  ? null
                  : plan.revenue_micros / plan.score_scale_micros
              ),
            ],
            [
              plan.pricing_basis === 'sub_rate_5'
                ? t('Estimated spread')
                : t('Projected margin'),
              amount(plan, choice.spread),
            ],
            [t('Actual first picks'), number(data.actual.count)],
          ].map(([k, v]) => (
            <div key={k}>
              <dt className='text-muted-foreground text-xs'>{k}</dt>
              <dd className='mt-1 text-base font-semibold tabular-nums sm:text-lg'>
                {v}
              </dd>
            </div>
          ))}
        </dl>
        {basis && !basis.fallback && choice.name !== 'original' && (
          <div className='flex flex-wrap items-center gap-x-3 gap-y-1.5 text-xs tabular-nums'>
            {pieces.map((k, j) => {
              const recipients = basis[k].flatMap((x, i) =>
                x > 1e-9 ? [`#${plan.lanes[i].channel_id}`] : []
              )
              return (
                <span
                  key={k}
                  className='inline-flex items-center gap-1.5'
                  title={recipients.join(' · ')}
                >
                  <span
                    className='size-2 shrink-0 rounded-sm'
                    style={{ background: colors[j] }}
                  />
                  {legend[k]} {pct(choice.weights[k])} →{' '}
                  {recipients.slice(0, 2).join(' · ')}
                  {recipients.length > 2 &&
                    ` +${number(recipients.length - 2)}`}
                </span>
              )
            })}
          </div>
        )}
        <p className='text-muted-foreground text-xs leading-relaxed'>
          {t('Original mix')} ·{' '}
          {data.pool_id === 'R'
            ? t(
                'Rapid minimizes cost after the shared cache and intelligence targets.'
              )
            : t(
                'V6 votes on feasible mixes, then adjusts the shares for risk and exposure.'
              )}
        </p>
        <div className='flex flex-wrap gap-2 text-xs'>
          <Badge variant='outline'>
            {t('Intelligence target')} · {pct(plan.rules.thresholds.q_pct)}
          </Badge>
          <Badge variant='outline'>
            {t('Cache target')} · {pct(plan.rules.thresholds.cache_pct)}
          </Badge>
          {plan.plan?.allocation_basis?.fallback && (
            <Badge variant='warning'>
              {t('Only the original mix meets the limits')}
            </Badge>
          )}
          {data.actual.count === 0 && (
            <span className='text-muted-foreground'>
              {t('No first picks in this window')}
            </span>
          )}
        </div>
      </div>
    </section>
  )
}
