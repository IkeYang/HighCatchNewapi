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
import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'

import type { StaticDataTableColumn } from '@/components/data-table'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Progress } from '@/components/ui/progress'
import { cn } from '@/lib/utils'

import { Block, Pager } from '../pools/Fields'
import { QualityTable } from './QualityTable'
import { actual, delta, label, roundPageSize } from './series'
import type { Account, Lane, Round, State, PlanReference } from './types'
import { useText } from './use-text'

type Props = {
  dualCadence?: boolean
  onPlan?: (plan: PlanReference) => void
  accounts: Account[]
  rows: Round[]
  focus: string
  highlighted?: string
  selected: number
  select: (i: number) => void
  zone: string
}

function PlacementOrigins(props: {
  entries: NonNullable<Round['overlap']>
  names: Map<string, string>
  zone: string
  onPlan?: Props['onPlan']
}) {
  const { t } = useTranslation()
  const { number, clock, pct } = useText(props.zone)
  const [page, change] = useState(0)
  const size = 8
  const time = (ms: number) =>
    clock(ms) + new Date(ms).toISOString().slice(19, 23)
  return (
    <div className='mb-3 grid min-w-0 gap-2'>
      <h4 className='text-sm font-medium'>
        {t('Placements under earlier plans')}
      </h4>
      <p className='text-muted-foreground text-xs'>
        {t(
          'Already included in the actual counts. Unmapped placements affect only the pool total.'
        )}
      </p>
      <QualityTable
        layout='comparison'
        data={props.entries.slice(page * size, (page + 1) * size)}
        getRowKey={(part) => `${part.plan_id}/${part.id ?? ''}`}
        columns={[
          {
            id: 'plan',
            header: t('Plan inputs as of'),
            cell: (part) => (
              <div className='flex flex-wrap items-center gap-1'>
                {props.onPlan ? (
                  <Button
                    variant='outline'
                    size='sm'
                    title={part.plan_id}
                    onClick={() =>
                      props.onPlan?.({ id: part.plan_id, at: part.first_ms })
                    }
                  >
                    PlanID {part.plan_id.slice(0, 12)}
                  </Button>
                ) : (
                  <span>PlanID {part.plan_id.slice(0, 12)}</span>
                )}
                <span className='text-xs tabular-nums'>
                  v{part.routing_version} · {time(part.plan_at_ms)}
                </span>
              </div>
            ),
          },
          {
            id: 'account',
            header: t('Account'),
            cell: (part) =>
              part.id && props.names.has(part.id)
                ? props.names.get(part.id)
                : t('Unmapped'),
          },
          {
            id: 'planned',
            header: t('Planned'),
            cell: (part) => pct(part.planned),
          },
          {
            id: 'sent',
            header: t('Normal first placements'),
            cell: (part) => number(part.sent),
          },
          {
            id: 'time',
            header: t('Time'),
            cell: (part) => (
              <span className='tabular-nums'>
                {time(part.first_ms)}
                {part.last_ms !== part.first_ms && <> – {time(part.last_ms)}</>}
              </span>
            ),
          },
        ]}
      />
      <Pager
        page={page}
        size={size}
        total={props.entries.length}
        onChange={change}
      />
    </div>
  )
}

export function Rounds(props: Props) {
  const { t } = useTranslation()
  const { clock, number, decimal, pct, describe } = useText(props.zone)
  const ref = useRef<HTMLDivElement>(null)
  const size = roundPageSize(props.accounts.length, props.focus)
  const page = Math.floor(props.selected / size)
  const names = new Map(props.accounts.map((a) => [a.id, label(a)]))
  const current = props.rows[props.selected]
  const origins = current.overlap?.filter(
    (part) => !props.focus || part.id === props.focus
  )
  const active = props.selected
  useEffect(() => {
    const box = ref.current
    const target = box?.querySelector<HTMLElement>('[aria-current="step"]')
    if (target && box) box.scrollTop = target.offsetTop - box.clientHeight / 2
  }, [active])
  function sent(lane: Lane) {
    if (lane.total == null || lane.total < 0) return t('Unknown')
    if (!lane.total) return t('No new sessions')
    return `${pct(actual(lane))} · ${number(lane.sent)}/${number(lane.total)}`
  }
  function component(flag?: boolean) {
    if (flag == null) return '—'
    return flag ? t('Passed') : t('Failed')
  }
  function observation(l: Lane) {
    if (l.observed) return t('Pelican')
    if (l.fp_observed) return t('Fingerprint only')
    if (l.state_observed) return t('Status update')
    return t('No new probe')
  }
  function evidence(l: Lane) {
    if (!props.dualCadence) {
      return (
        <>
          <div>
            {l.observed ? t('New probe') : t('No new probe')} · x{' '}
            {decimal(l.adjusted.x)}
          </div>
          <div>
            {t('Pelican / fingerprint')} · {component(l.pelican)} /{' '}
            {component(l.fingerprint)}
          </div>
        </>
      )
    }
    return (
      <div className='space-y-1 text-xs'>
        <div>
          {observation(l)} ·{' '}
          {l.adjusted.x == null
            ? t('No valid score')
            : `x ${decimal(l.adjusted.x)}`}
        </div>
        <div
          className={cn(
            l.pelican === false &&
              'font-medium text-rose-700 dark:text-rose-300'
          )}
        >
          {t('Pelican')} · {component(l.pelican)} · {clock(l.pelican_ms)}
        </div>
        <div
          className={cn(
            l.fingerprint === false &&
              'font-medium text-amber-800 dark:text-amber-300'
          )}
        >
          {t('Fingerprint')} · {component(l.fingerprint)} ·{' '}
          {clock(l.fingerprint_ms)}
        </div>
        <div className='flex flex-wrap gap-1'>
          {l.watch && !l.review && !l.alert && (
            <Badge variant='warning'>{t('Under observation')}</Badge>
          )}
          {l.review && (
            <Badge variant='destructive'>{t('Manual review required')}</Badge>
          )}
          {l.alert && (
            <Badge variant='destructive'>{t('Alert still open')}</Badge>
          )}
          {!l.alert && !l.review && (l.alert == null || l.review == null) && (
            <span>{t('Alert status unknown')}</span>
          )}
          {l.in_monitoring_window === false && (
            <Badge variant='secondary'>{t('Overnight break')}</Badge>
          )}
        </div>
      </div>
    )
  }
  function state(s: State, candidate: boolean) {
    return (
      <div className='min-w-0 space-y-1 text-xs wrap-anywhere whitespace-normal tabular-nums'>
        <div className='flex flex-wrap items-baseline justify-between gap-x-2'>
          <span className='text-muted-foreground'>{t('Target share')} p</span>
          <strong
            className={cn(
              'text-sm',
              candidate
                ? 'text-teal-800 dark:text-teal-300'
                : 'text-indigo-700 dark:text-indigo-300'
            )}
          >
            {pct(s.p)}
          </strong>
        </div>
        {s.p != null && (
          <Progress
            aria-label={
              candidate ? t('Adjusted replay') : t('Current group replay')
            }
            className={
              candidate
                ? '[--primary:var(--color-teal-600)] dark:[--primary:var(--color-teal-400)]'
                : '[--primary:var(--color-indigo-500)] dark:[--primary:var(--color-indigo-400)]'
            }
            value={s.p}
          />
        )}
        <div
          className={cn(
            'pt-0.5 font-medium',
            s.mode === 'stop' && 'text-rose-700 dark:text-rose-300'
          )}
        >
          {describe(s.mode)} · {describe(s.why)}
        </div>
        <div>
          S {decimal(s.s)} · C {pct(s.c)} · h {pct(s.h)}
        </div>
        <div>
          w {decimal(s.w)} · {t('Feasible share')} {pct(s.feasible)}
        </div>
        <div className='text-muted-foreground'>
          {t('Fast / severe / perfect')} · {number(s.fast)} / {number(s.bad)} /{' '}
          {number(s.good)}
        </div>
      </div>
    )
  }
  function change(lane: Lane) {
    const value = delta(lane)
    if (value == null || value === 0) return decimal(value)
    return (
      <span
        className={cn(
          'font-semibold tabular-nums',
          value > 0
            ? 'text-teal-800 dark:text-teal-300'
            : 'text-amber-800 dark:text-amber-300'
        )}
      >
        {value > 0 && '+'}
        {decimal(value)}
      </span>
    )
  }
  const columns: StaticDataTableColumn<Lane>[] = [
    {
      id: 'account',
      header: t('Account and actual model'),
      cell: (l) => (
        <div className='max-w-64 space-y-1 wrap-anywhere whitespace-normal tabular-nums'>
          <strong className='font-semibold'>{names.get(l.id) ?? l.id}</strong>
          {evidence(l)}
        </div>
      ),
    },
    {
      id: 'actual',
      header: t('Historical actual'),
      cell: (l) => (
        <div className='quality-history-share space-y-1 text-xs tabular-nums'>
          <div>
            b {pct(l.base)}{' '}
            {l.candidate_base != null && l.base !== l.candidate_base && (
              <>→ {pct(l.candidate_base)}</>
            )}
          </div>
          {l.cost_rate != null && (
            <div>
              {t('Effective rate')} ×{l.cost_rate}
            </div>
          )}
          {l.cache_pct != null && (
            <div>
              {t('Cache')} {pct(l.cache_pct)}
            </div>
          )}
          <div>
            {t('Planned')} {pct(l.planned)}
          </div>
          <div>{sent(l)}</div>
        </div>
      ),
    },
    {
      id: 'current',
      header: t('Current group replay'),
      cell: (l) => state(l.current, false),
    },
    {
      id: 'adjusted',
      header: t('Adjusted replay'),
      cell: (l) => state(l.adjusted, true),
    },
    { id: 'delta', header: t('Change (pp)'), cell: change },
  ]
  const items = props.rows
    .slice(page * size, page * size + size)
    .flatMap((row, i) => {
      const lanes = props.focus
        ? row.lanes.filter((l) => l.id === props.focus)
        : row.lanes
      return lanes.map((l) => ({ index: page * size + i, at: row.at, l }))
    })
  return (
    <Block
      className='rounded-2xl shadow-xs'
      title={`${t('Round details')} · ${clock(current.at)}`}
      description={t(
        'Filtering highlights an account. The denominator always includes the whole request model pool.'
      )}
    >
      {current.plan_id && (
        <div className='text-muted-foreground mb-2 text-xs break-all'>
          PlanID {current.plan_id} · v{current.routing_version} ·{' '}
          {current.profile}
          {!!current.plan_at_ms && (
            <div className='mt-1 break-normal'>
              {t('Plan inputs as of')} {clock(current.plan_at_ms)}
              {current.at > current.plan_at_ms && (
                <span>
                  {' '}
                  ·{' '}
                  {t(
                    'Replay includes newer evidence. Published shares remain fixed until the next plan.'
                  )}
                </span>
              )}
            </div>
          )}
        </div>
      )}
      {!!origins?.length && (
        <PlacementOrigins
          key={`${current.at}/${props.focus}`}
          entries={origins}
          names={names}
          zone={props.zone}
          onPlan={props.onPlan}
        />
      )}
      <QualityTable
        layout='comparison'
        columns={columns}
        data={current.lanes}
        getRowKey={(lane) => lane.id}
        getRowClassName={(l) =>
          l.id === (props.focus || props.highlighted)
            ? 'bg-teal-600/5'
            : undefined
        }
      />
      <div className='relative max-h-96 overflow-y-auto tabular-nums' ref={ref}>
        <QualityTable
          layout='ledger'
          data={items}
          getRowKey={({ index, l }) => `${index}-${l.id}`}
          getRowClassName={({ index }) =>
            index === props.selected ? 'bg-teal-600/10' : undefined
          }
          columns={[
            {
              id: 'time',
              header: t('Time'),
              cell: ({ index, at }) => (
                <Button
                  variant='link'
                  size='sm'
                  aria-current={index === props.selected ? 'step' : undefined}
                  onClick={() => props.select(index)}
                >
                  {clock(at)}
                </Button>
              ),
            },
            {
              id: 'id',
              header: t('Account'),
              cell: ({ l }) => (
                <div>
                  {names.get(l.id) ?? l.id}
                  {props.dualCadence && (
                    <div className='text-muted-foreground text-xs'>
                      {observation(l)}
                    </div>
                  )}
                </div>
              ),
            },
            {
              id: 'x',
              header: <span title={t('Raw score')}>x</span>,
              cell: ({ l }) => (l.observed ? decimal(l.adjusted.x) : '—'),
            },
            {
              id: 's',
              header: <span title={t('Smoothed score')}>S</span>,
              cell: ({ l }) => decimal(l.adjusted.s),
            },
            {
              id: 'c',
              header: <span title={t('Curve weight')}>C</span>,
              cell: ({ l }) => pct(l.adjusted.c),
            },
            {
              id: 'h',
              header: <span title={t('Final weight')}>h</span>,
              cell: ({ l }) => pct(l.adjusted.h),
            },
            {
              id: 'actual',
              header: t('Historical actual'),
              cell: ({ l }) => sent(l),
            },
            {
              id: 'current',
              header: t('Current group replay'),
              cell: ({ l }) => pct(l.current.p),
            },
            {
              id: 'adjusted',
              header: t('Adjusted replay'),
              cellClassName: 'font-semibold text-teal-800 dark:text-teal-300',
              cell: ({ l }) => pct(l.adjusted.p),
            },
            {
              id: 'delta',
              header: t('Change (pp)'),
              cell: ({ l }) => change(l),
            },
            {
              id: 'reason',
              header: t('Reason'),
              cell: ({ l }) => describe(l.adjusted.why),
            },
          ]}
        />
      </div>
      <Pager
        page={page}
        total={props.rows.length}
        size={size}
        onChange={(p) => props.select(p * size)}
      />
    </Block>
  )
}
