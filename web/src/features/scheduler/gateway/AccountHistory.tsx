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
import { useQuery } from '@tanstack/react-query'
import { ChartLine } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import {
  CartesianGrid,
  ComposedChart,
  Line,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'

import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import { ChartContainer, ChartTooltipContent } from '@/components/ui/chart'

import { read } from '../pools/api'
import { usePoolText } from '../pools/labels'
import type { History } from '../pools/types'
import type { Row, View, Weight } from './types'

export function AccountHistory({
  view,
  selected,
}: {
  view: View
  selected: Row
}) {
  const { t } = useTranslation()
  const { clock, number, rate, pct } = usePoolText()
  const [hidden, setHidden] = useState<string[]>([])
  const result = useQuery({
    queryKey: [
      'scheduler',
      view.userId,
      'v7',
      view.id,
      'account-plans',
      view.name,
      view.cfg.version,
    ],
    queryFn: ({ signal }) =>
      read<History>(
        `/pools/${view.id}/plans?model=${encodeURIComponent(view.name)}&limit=96`,
        signal
      ),
    staleTime: 30000,
    gcTime: 120000,
    retry: false,
  })
  if (result.isLoading) return <LoadingState inline />
  if (result.isError) {
    return (
      <Button variant='outline' onClick={() => void result.refetch()}>
        {t('Retry')}
      </Button>
    )
  }
  const data = [...(result.data?.items ?? [])].reverse().map((plan) => {
    const lane: Weight | undefined = plan.lanes?.find(
      (l) =>
        l.channel_id === selected.entry.channel_id &&
        l.credential_revision === selected.entry.credential_revision &&
        l.actual_model === (selected.entry.mapping?.[view.name] ?? view.name)
    )
    const usable = plan.plan != null && lane != null
    return {
      at: plan.data_as_of ?? Date.parse(plan.recorded_at) / 1000,
      q: lane?.q_pct ?? null,
      h: lane?.short_quality?.state?.h ?? null,
      base: usable ? (lane.short_quality?.base ?? lane.share) * 100 : null,
      share: usable ? lane.share * 100 : null,
      cost:
        plan.pricing_basis === 'sub_rate_5' &&
        lane?.cost_micros != null &&
        plan.score_scale_micros
          ? lane.cost_micros / plan.score_scale_micros
          : null,
      until: plan.valid_until ?? 0,
    }
  })
  const last = data.at(-1)
  if (!last) {
    return <div className='col-span-full'>{t('No plans in this period')}</div>
  }
  const points = data.flatMap((p, i) => {
    const prior = data[i - 1]
    if (!prior?.until || prior.until >= p.at) return [p]
    return [
      {
        at: prior.until,
        q: null,
        h: null,
        share: null,
        base: null,
        cost: null,
        until: 0,
      },
      p,
    ]
  })
  const series = [
    {
      key: 'q',
      label: `Q · ${t('Long-term intelligence')}`,
      color: 'var(--color-sky-500)',
      format: number,
    },
    {
      key: 'h',
      label: `H · ${t('Short-term protection')}`,
      color: 'var(--color-indigo-400)',
      format: pct,
    },
    {
      key: 'share',
      label: t('Target share'),
      color: 'var(--color-teal-500)',
      format: pct,
    },
    {
      key: 'base',
      label: t('Base'),
      color: 'var(--muted-foreground)',
      format: pct,
    },
    {
      key: 'cost',
      label: t('Purchase rate'),
      color: 'var(--color-amber-500)',
      format: rate,
    },
  ] as const
  const measured = series.filter((s) => data.some((p) => p[s.key] != null))
  const shown = measured.filter((s) => !hidden.includes(s.key))
  // Switching accounts can remove every previously visible metric.
  const visible = shown.length ? shown : measured
  const hasRate = visible.some((s) => s.key === 'cost')
  const hasPercent = visible.some((s) => s.key !== 'cost')
  return (
    <div className='col-span-full min-w-0 space-y-3 border-t pt-3'>
      <div className='flex flex-wrap items-center gap-x-3 gap-y-1'>
        <h4 className='inline-flex items-center gap-2 text-sm font-semibold'>
          <ChartLine
            aria-hidden='true'
            className='size-4 text-teal-700 dark:text-teal-300'
          />
          {t('Published plans')} · {number(data.length)}
        </h4>
        <span className='text-muted-foreground text-xs sm:ms-auto'>
          {clock(data[0].at)} – {clock(last.at)} · {t('Beijing time')}
        </span>
      </div>
      {!measured.length ? (
        <p className='text-muted-foreground text-sm'>{t('Waiting for data')}</p>
      ) : (
        <>
          <div
            role='group'
            aria-label={t('Latest plan')}
            className='flex flex-wrap items-center gap-1.5'
          >
            <span className='text-muted-foreground me-1 text-xs max-sm:basis-full'>
              {t('Latest plan')}
            </span>
            {measured.map((s) => {
              const active = visible.includes(s)
              return (
                <Button
                  key={s.key}
                  variant='outline'
                  size='sm'
                  className='aria-[pressed=false]:text-muted-foreground h-auto min-h-8 max-w-full flex-wrap gap-1.5 py-1 whitespace-normal tabular-nums disabled:opacity-100 aria-pressed:border-teal-600/30 aria-pressed:bg-teal-500/5'
                  aria-pressed={active}
                  disabled={active && visible.length === 1}
                  onClick={() => {
                    if (active) {
                      setHidden(shown.length ? [...hidden, s.key] : [s.key])
                    } else {
                      setHidden(hidden.filter((key) => key !== s.key))
                    }
                  }}
                >
                  <span
                    aria-hidden='true'
                    className='w-4 border-t-[3px]'
                    style={{
                      borderColor: active ? s.color : 'var(--muted-foreground)',
                      borderTopStyle: s.key === 'base' ? 'dashed' : 'solid',
                    }}
                  />
                  {s.label}
                  <strong className='font-semibold'>
                    {s.format(last[s.key])}
                  </strong>
                </Button>
              )
            })}
          </div>
          <ChartContainer config={{}} className='h-52 w-full sm:h-60'>
            <ComposedChart data={points} margin={{ top: 8, left: 2, right: 8 }}>
              <CartesianGrid
                vertical={false}
                strokeDasharray='3 5'
                stroke='var(--border)'
              />
              <XAxis
                dataKey='at'
                type='number'
                domain={['dataMin', 'dataMax']}
                minTickGap={24}
                tickLine={false}
                axisLine={false}
                tick={{ fill: 'var(--muted-foreground)' }}
                tickMargin={8}
                tickFormatter={clock}
              />
              {hasPercent && (
                <YAxis
                  yAxisId='percent'
                  width={34}
                  domain={[0, 100]}
                  ticks={[0, 25, 50, 75, 100]}
                  axisLine={false}
                  tick={{ fill: 'var(--muted-foreground)' }}
                  tickLine={false}
                />
              )}
              {hasRate && (
                <YAxis
                  yAxisId='rate'
                  width='auto'
                  orientation={hasPercent ? 'right' : 'left'}
                  domain={[0, 'auto']}
                  tick={{ fill: 'var(--muted-foreground)' }}
                  tickLine={false}
                  axisLine={false}
                  tickFormatter={rate}
                />
              )}
              <Tooltip
                isAnimationActive={false}
                content={
                  <ChartTooltipContent
                    labelFormatter={(_, items) =>
                      clock(Number(items[0]?.payload?.at))
                    }
                    formatter={(v, name, item) => {
                      const metric = series.find((s) => s.key === item.dataKey)
                      return (
                        <div className='flex w-full items-center justify-between gap-3 text-xs'>
                          <span className='inline-flex items-center gap-1.5'>
                            <span
                              aria-hidden='true'
                              className='size-2 rounded-full'
                              style={{ backgroundColor: metric?.color }}
                            />
                            {name}
                          </span>
                          <strong>{metric?.format(Number(v))}</strong>
                        </div>
                      )
                    }}
                  />
                }
              />
              {visible.map((s) => (
                <Line
                  key={s.key}
                  name={s.label}
                  dataKey={s.key}
                  type='stepAfter'
                  yAxisId={s.key === 'cost' ? 'rate' : 'percent'}
                  stroke={s.color}
                  isAnimationActive={false}
                  strokeDasharray={s.key === 'base' ? '5 4' : undefined}
                  dot={{
                    r: data.length <= 12 ? 2.5 : 1.25,
                    fill: s.color,
                    strokeWidth: 0,
                  }}
                  activeDot={{ r: 4 }}
                  strokeWidth={s.key === 'base' ? 1.5 : 2.25}
                  connectNulls={false}
                />
              ))}
            </ComposedChart>
          </ChartContainer>
        </>
      )}
    </div>
  )
}
