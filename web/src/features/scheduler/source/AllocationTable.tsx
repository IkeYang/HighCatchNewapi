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
import { ChevronDown } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'
import { useIsMobile } from '@/hooks/use-mobile'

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

export function AllocationTable(props: {
  data: Allocation
  pool: Pool
  choice: Comparison
}) {
  const { data, choice } = props
  const mobile = useIsMobile()
  const plan = data.plan
  const { t } = useTranslation()
  const { pct, word, number, clock } = usePoolText()
  const { amount, percent, delta, legend } = useAllocation()
  if (!plan) return null
  const basis = plan.plan?.allocation_basis
  const changed = choice.name !== data.selected
  const rows = plan.lanes
    .map((lane, i) => {
      const current = plan.plan ? lane.share : null
      const next = choice.shares?.[i] ?? null
      const picks = data.actual.by_channel[lane.channel_id] ?? 0
      const actual = data.actual.count ? picks / data.actual.count : null
      const parts = pieces.map(
        (k) => ((basis?.[k][i] ?? 0) * choice.weights[k]) / 100
      )
      return { lane, i, current, next, picks, actual, parts }
    })
    .sort(
      (a, b) =>
        (b.next ?? 0) - (a.next ?? 0) ||
        (b.current ?? 0) - (a.current ?? 0) ||
        a.lane.channel_id - b.lane.channel_id
    )
  type Row = (typeof rows)[number]
  function sources(lane: Row['lane']) {
    if (
      lane.cost_status === 'manual_rate' &&
      lane.quality_source === 'manual' &&
      lane.cache_source === 'manual'
    ) {
      return t('All three values entered manually')
    }
    if (
      lane.cost_micros == null &&
      lane.q_pct == null &&
      lane.cache_pct == null
    ) {
      return t('Waiting for data')
    }
    return [
      lane.cost_micros == null ? '—' : word(lane.cost_status),
      lane.q_pct == null ? '—' : word(lane.quality_source || 'unknown'),
      lane.cache_pct == null ? '—' : word(lane.cache_source || 'unknown'),
    ].join(' · ')
  }
  function reason(row: Row) {
    const { lane, next, i } = row
    if (next == null) return word(lane.reason)
    if (next === 0) {
      if (lane.reason === 'eligible' || lane.reason === 'zero_target') {
        const blocked = basis?.blocked?.[i]
        if (blocked) return word(blocked)
        if (basis && !basis.fallback) {
          if (
            data.pool_id === 'R' &&
            basis.economy[i] === 0 &&
            basis.calibrated[i] === 0
          ) {
            return t('Higher than the lowest qualifying rate')
          }
          if (
            basis.quality[i] === 0 &&
            basis.economy[i] === 0 &&
            basis.calibrated[i] === 0
          ) {
            return t('Outside the top quality and lowest cost tiers')
          }
        }
        return t('No weight in this mix')
      }
      return word(lane.reason)
    }
    if (!basis || basis.fallback) return t('Original mix')
    if (
      choice.name === 'original' &&
      data.pool_id === 'R' &&
      basis.economy[i] > 0
    ) {
      return t('Lowest qualifying rate')
    }
    const winners = pieces.filter(
      (k) => basis[k][i] > 0 && choice.weights[k] > 0
    )
    return winners.map((k) => legend[k]).join(' + ')
  }
  const columns: StaticDataTableColumn<Row>[] = [
    {
      id: 'account',
      header: t('Channel'),
      cell: ({ lane, i }) => {
        const title = props.pool.catalog.find(
          (entry) => entry.channel_id === lane.channel_id
        )?.name
        return (
          <div className='flex max-w-56 items-center gap-2'>
            <span
              className='size-2.5 shrink-0 rounded-sm'
              style={{ background: channelColors[i % channelColors.length] }}
            />
            <div className='flex min-w-0 flex-col gap-1'>
              <span className='truncate font-medium' title={title}>
                {title}
              </span>
              <span
                className='text-muted-foreground truncate text-xs'
                title={lane.source_id}
              >
                #{lane.channel_id} · {lane.source_id}
              </span>
            </div>
          </div>
        )
      },
    },
    {
      id: 'values',
      header:
        plan.pricing_basis === 'sub_rate_5'
          ? t('Cost / intelligence / cache')
          : `${t('Projected purchase cost')} / ${t(
              'Projected intelligence'
            )} / ${t('Projected cache hit rate')}`,
      cell: ({ lane }) => (
        <div className='flex flex-col gap-1 tabular-nums'>
          <span>
            {amount(
              plan,
              lane.cost_micros == null
                ? null
                : lane.cost_micros / plan.score_scale_micros
            )}{' '}
            · {pct(lane.q_pct)} · {pct(lane.cache_pct)}
          </span>
          <span className='text-muted-foreground text-xs'>{sources(lane)}</span>
        </div>
      ),
    },
    {
      id: 'mix',
      header: changed ? t('Preview contributions') : t('Target contributions'),
      cell: ({ next, parts, lane }) => (
        <div className='flex w-full flex-col gap-1.5 py-1 md:w-48'>
          <div className='flex items-center justify-between gap-1 text-xs tabular-nums'>
            <span>
              {next != null ? parts.map((n) => percent(n)).join(' + ') : '—'}
            </span>
            <b className='text-sm'>{percent(next)}</b>
          </div>
          <div
            role='img'
            aria-label={`#${lane.channel_id} ${percent(next)}`}
            className='bg-muted flex h-2 w-full overflow-hidden rounded-sm'
          >
            {pieces.map((k, i) => (
              <span
                key={k}
                style={{ background: colors[i], width: `${100 * parts[i]}%` }}
              />
            ))}
          </div>
        </div>
      ),
    },
    {
      id: 'current',
      header: t('Current target'),
      cell: ({ next, current }) => (
        <div className='flex flex-col gap-0.5 tabular-nums'>
          <b className='font-semibold'>{percent(current)}</b>
          {changed && next != null && current != null && (
            <span className='text-muted-foreground text-xs'>
              {delta(next - current)}
            </span>
          )}
        </div>
      ),
    },
    {
      id: 'real',
      header: t('Actual / difference'),
      cell: ({ picks, current, actual }) => (
        <div className='flex flex-col gap-0.5 tabular-nums'>
          <span>
            {percent(actual)}
            {actual != null && ` (${number(picks)})`}
          </span>
          {actual != null && current != null && (
            <span className='text-muted-foreground text-xs'>
              {delta(actual - current)}
            </span>
          )}
        </div>
      ),
    },
    {
      id: 'why',
      header: t('Reason'),
      cell: (row) => (
        <span className='inline-block max-w-48 text-xs leading-5 whitespace-normal'>
          {reason(row)}
        </span>
      ),
    },
  ]
  return (
    <section className='bg-card flex min-w-0 flex-col gap-3 rounded-xl border p-4 sm:p-5'>
      <header className='flex flex-wrap items-center justify-between gap-2'>
        <h3 className='text-sm font-semibold'>
          {t('Per-channel calculation')}
        </h3>
        <div className='flex flex-wrap items-center gap-3 text-xs'>
          {pieces.map((k, i) => (
            <span key={k} className='inline-flex items-center gap-1.5'>
              <span
                className='size-2.5 rounded-sm'
                style={{ background: colors[i] }}
              />
              {legend[k]} · {pct(choice.weights[k])}
            </span>
          ))}
        </div>
      </header>
      {mobile ? (
        <div className='flex flex-col divide-y rounded-lg border'>
          {rows.map((row, index) => (
            <div
              key={row.lane.channel_id}
              className='grid min-w-0 grid-cols-2 gap-x-2 gap-y-3 p-3 text-sm'
            >
              {columns.map((col) => (
                <div
                  key={col.id}
                  className={
                    col.id === 'current' || col.id === 'real'
                      ? 'min-w-0'
                      : 'col-span-2 min-w-0'
                  }
                >
                  {col.id !== 'account' && (
                    <div className='text-muted-foreground mb-1 text-xs'>
                      {col.header}
                    </div>
                  )}
                  {col.cell?.(row, index)}
                </div>
              ))}
            </div>
          ))}
        </div>
      ) : (
        <StaticDataTable
          data={rows}
          columns={columns}
          getRowKey={(row) => row.lane.channel_id}
        />
      )}
      <div className='text-muted-foreground flex flex-wrap items-center gap-2 text-xs leading-relaxed'>
        <span>
          {t(
            'Actuals use first picks under this routing version. Retries and existing sessions are excluded.'
          )}
        </span>
        <span>
          v{data.routing_version} · {t('Excluded')}{' '}
          {number(data.actual.excluded)}
        </span>
        {data.actual.truncated && (
          <Badge variant='warning'>{t('Latest 5,000 attempts')}</Badge>
        )}
      </div>
      <Collapsible>
        <CollapsibleTrigger
          render={<Button variant='ghost' size='sm' className='max-w-full' />}
        >
          <ChevronDown />
          {t('Show calculation details')}
        </CollapsibleTrigger>
        <CollapsibleContent className='text-muted-foreground mt-2 flex flex-col gap-2 text-xs leading-relaxed'>
          <p>
            {t(
              'Each color is a weighted share. Add the three contributions to get the channel target. Rounding can affect the displayed sum.'
            )}
          </p>
          {basis && choice.metrics && (
            <div className='bg-muted/50 flex flex-col gap-1.5 rounded-lg p-3 tabular-nums'>
              {rows
                .filter((row) => (row.next ?? 0) > 0)
                .map(({ lane, i, next }) => (
                  <div
                    key={lane.channel_id}
                    className='flex flex-wrap items-center gap-x-2 gap-y-1'
                  >
                    <b className='text-foreground'>#{lane.channel_id}</b>
                    {pieces.map((k, j) => (
                      <span key={k} className='inline-flex items-center gap-1'>
                        {j > 0 && <span>+ </span>}
                        <span
                          style={{ backgroundColor: colors[j] }}
                          className='size-2 shrink-0 rounded-sm'
                        />
                        {legend[k]} {pct(choice.weights[k])} ×{' '}
                        {percent(basis[k][i])}
                      </span>
                    ))}
                    <b className='text-foreground'>= {percent(next)}</b>
                  </div>
                ))}
            </div>
          )}
          <p>
            {t(
              'Quality first divides the top one-point band across independent suppliers. Cost first splits ties at the lowest eligible cost.'
            )}
          </p>
          <p>
            {t(
              'All strategies keep delivery, cost, cache and exposure limits. If no single channel can meet them, the original mix is retained.'
            )}
          </p>
          {data.pool_id === 'R' ? (
            <p>
              {t(
                'Rapid plans models together. Alternatives must preserve their contribution to the group cache target.'
              )}
            </p>
          ) : (
            <p>
              {t('V6 calibration')} · {t('Cost / intelligence / cache')}{' '}
              {number(plan.rules.weights.cost)} /{' '}
              {number(plan.rules.weights.quality)} /{' '}
              {number(plan.rules.weights.cache)} · λ{' '}
              {plan.rules.weights.risk_lambda} · {t('2,025 preference rows')}
            </p>
          )}
          <p>
            {t(
              'Target shares guide new requests. The scheduler favors the largest shortfall among currently available channels.'
            )}
          </p>
          <p>
            {plan.weights_version} · {t('Allocation valid until')}{' '}
            {clock(plan.valid_until)} UTC+8
          </p>
        </CollapsibleContent>
      </Collapsible>
    </section>
  )
}
