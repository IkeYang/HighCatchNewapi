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
  const { clock, number, rate } = usePoolText()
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
  if (!data.length) {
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
    { key: 'q', label: t('Intelligence'), color: 'var(--chart-1)' },
    { key: 'h', label: 'H', color: 'var(--chart-2)' },
    { key: 'base', label: t('Base'), color: 'var(--chart-3)' },
    { key: 'share', label: t('Target share'), color: 'var(--chart-4)' },
    { key: 'cost', label: t('Purchase rate'), color: 'var(--chart-5)' },
  ] as const
  const measured = series.filter((x) => data.some((p) => p[x.key] != null))
  const hasRate = measured.some((s) => s.key === 'cost')
  return (
    <div className='col-span-full min-w-0 space-y-2'>
      <div className='flex flex-wrap items-center gap-3 text-xs'>
        <b>
          {t('Published plans')} · {data.length}
        </b>
        {measured.map((s) => (
          <span key={s.key} className='inline-flex items-center gap-1'>
            <span
              aria-hidden
              className='size-2 rounded-full'
              style={{ backgroundColor: s.color }}
            />
            {s.label}
          </span>
        ))}
        <span className='text-muted-foreground ms-auto'>
          {clock(data[0].at)} – {clock(data.at(-1)?.at)}
        </span>
      </div>
      {!measured.length ? (
        <p>{t('Waiting for data')}</p>
      ) : (
        <ChartContainer config={{}} className='h-44 w-full'>
          <ComposedChart data={points} margin={{ top: 5, left: 0, right: 4 }}>
            <CartesianGrid vertical={false} strokeDasharray='2 4' />
            <XAxis
              dataKey='at'
              type='number'
              domain={['dataMin', 'dataMax']}
              minTickGap={36}
              tickFormatter={clock}
            />
            <YAxis yAxisId='percent' width={32} domain={[0, 100]} />
            {hasRate && (
              <YAxis
                yAxisId='rate'
                width={54}
                orientation='right'
                domain={[0, 'auto']}
                tickFormatter={rate}
              />
            )}
            <Tooltip
              content={
                <ChartTooltipContent
                  labelFormatter={(_, items) =>
                    clock(Number(items[0]?.payload?.at))
                  }
                  formatter={(v, name) => (
                    <div className='flex w-full justify-between gap-3 text-xs'>
                      <span>{name}</span>
                      <strong>
                        {name === t('Purchase rate')
                          ? rate(Number(v))
                          : number(Number(v))}
                      </strong>
                    </div>
                  )}
                />
              }
            />
            {measured.map((s) => (
              <Line
                key={s.key}
                name={s.label}
                dataKey={s.key}
                type='stepAfter'
                yAxisId={s.key === 'cost' ? 'rate' : 'percent'}
                stroke={s.color}
                isAnimationActive={false}
                strokeDasharray={s.key === 'base' ? '4 3' : undefined}
                dot={data.length <= 2}
                strokeWidth={2}
                connectNulls={false}
              />
            ))}
          </ComposedChart>
        </ChartContainer>
      )}
    </div>
  )
}
