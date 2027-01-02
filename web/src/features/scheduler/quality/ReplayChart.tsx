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
import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import {
  Area,
  CartesianGrid,
  ComposedChart,
  Line,
  ReferenceDot,
  ReferenceLine,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'

import { ChartContainer, ChartTooltipContent } from '@/components/ui/chart'

import { label, type Episode, type Metric, type points } from './series'
import type { Account, Round } from './types'
import { useText } from './use-text'

type Props = {
  chart: ReturnType<typeof points>
  accounts: Account[]
  rows: Round[]
  view: Metric
  title: string
  focus: string
  zone: string
  events: Episode[]
  index: number
  start: number
  end: number
  detail: boolean
  seek: (index: number) => void
}

const palette = [
  '#0d9488',
  '#6366f1',
  '#d97706',
  '#0284c7',
  '#e11d48',
  '#8b5cf6',
  '#65a30d',
  '#db2777',
]
function accent(i: number) {
  return palette[i % palette.length]
}

export function ReplayChart(props: Props) {
  const { t } = useTranslation()
  const { clock, pct, number, decimal } = useText(props.zone)
  const fillId = useId()
  const { chart, rows, view, start, end, index } = props
  const stacked = view === 'share'
  const compare = !stacked && view !== 'delta'
  const percent = view !== 'x' && view !== 's' && view !== 'delta'
  const format = percent ? pct : decimal
  const showActual =
    (view === 'p' || view === 'feasible') && chart.some((p) => p.actual != null)
  const cursor = chart.find((point) => point.index === index)
  const adjusted = view === 'delta' ? t('Change (pp)') : t('Adjusted replay')
  // A single-account curve must never show another account's pauses.
  const stops = new Set<number>()
  const recoveries = new Set<number>()
  for (const event of props.events) {
    if (!stacked && event.id !== props.focus) continue
    if (event.stop != null && !event.continued) stops.add(event.stop)
    if (event.open != null) recoveries.add(event.open)
    if (event.full != null) recoveries.add(event.full)
  }
  const visible = (i: number) => rows[i].at >= start && rows[i].at <= end
  const marks = [...new Set([...stops, ...recoveries])].filter(visible)
  const showMarks = marks.length < 50
  const dots = chart.length <= 36
  // Keep the endpoints readable on narrow panels and use real rounds
  // for intermediate ticks in the full view.
  const ticks = [start]
  const stride = Math.max(1, Math.ceil((rows.length - 1) / 7))
  if (!props.detail) {
    for (let i = stride; i < rows.length - 1; i += stride) {
      ticks.push(rows[i].at)
    }
  } else {
    ticks.push(start + (end - start) / 2)
  }
  if (end !== start) ticks.push(end)

  return (
    <div className='min-w-0 space-y-3'>
      <div className='flex flex-wrap items-center gap-x-4 gap-y-1.5 text-xs tabular-nums'>
        {stacked ? (
          props.accounts.map((a, i) => (
            <span
              key={a.id}
              className='inline-flex min-w-0 items-center gap-1.5 wrap-anywhere'
            >
              <span
                aria-hidden
                className='size-2 shrink-0 rounded-full'
                style={{ background: accent(i) }}
              />
              {label(a)} <strong>{pct(cursor?.[`share${a.id}`])}</strong>
            </span>
          ))
        ) : (
          <>
            <span className='inline-flex items-center gap-1.5'>
              <span
                aria-hidden
                className='w-4 border-t-[3px] border-teal-600 dark:border-teal-400'
              />
              {adjusted} <strong>{format(cursor?.next)}</strong>
            </span>
            {compare && (
              <span className='inline-flex items-center gap-1.5'>
                <span
                  aria-hidden
                  className='w-4 border-t-2 border-dashed border-indigo-500 dark:border-indigo-400'
                />
                {t('Current group replay')}{' '}
                <strong>{format(cursor?.previous)}</strong>
              </span>
            )}
            {showActual && (
              <span className='inline-flex items-center gap-1.5'>
                <span
                  aria-hidden
                  className='w-4 border-t-2 border-dotted border-amber-600 dark:border-amber-400'
                />
                {t('Actual new sessions')}{' '}
                <strong>{pct(cursor?.actual)}</strong>
              </span>
            )}
          </>
        )}
        {showMarks && marks.some((i) => stops.has(i)) && (
          <span className='inline-flex items-center gap-1.5'>
            <span
              aria-hidden
              className='h-3 border-s-2 border-dashed border-rose-500'
            />
            {t('Paused')}
          </span>
        )}
        {showMarks && marks.some((i) => recoveries.has(i)) && (
          <span className='inline-flex items-center gap-1.5'>
            <span
              aria-hidden
              className='h-3 border-s-2 border-dashed border-sky-500'
            />
            {t('Reopened')} / {t('Full weight')}
          </span>
        )}
      </div>
      <ChartContainer
        role='group'
        aria-label={props.title}
        config={{
          next: {
            theme: {
              light: 'var(--color-teal-600)',
              dark: 'var(--color-teal-400)',
            },
          },
          previous: {
            theme: {
              light: 'var(--color-indigo-500)',
              dark: 'var(--color-indigo-400)',
            },
          },
          actual: {
            theme: {
              light: 'var(--color-amber-600)',
              dark: 'var(--color-amber-400)',
            },
          },
        }}
        className='h-52 w-full cursor-crosshair tabular-nums sm:h-64'
      >
        {/* Resolve a tap after Recharts updates its active point for the frame. */}
        <ComposedChart
          throttledEvents={['mousemove', 'touchmove', 'click']}
          data={chart}
          margin={{ left: 0, right: 12, top: 10, bottom: 0 }}
          onClick={(state) => {
            if (state.activeTooltipIndex == null) return
            const target = chart[Number(state.activeTooltipIndex)]?.index
            if (target != null) props.seek(target)
          }}
        >
          <defs>
            <linearGradient id={fillId} x1='0' x2='0' y1='0' y2='1'>
              <stop
                offset='0%'
                stopColor='var(--color-next)'
                stopOpacity={0.2}
              />
              <stop
                offset='100%'
                stopColor='var(--color-next)'
                stopOpacity={0.015}
              />
            </linearGradient>
          </defs>
          <Tooltip
            content={
              <ChartTooltipContent
                className='max-w-64 wrap-anywhere'
                labelFormatter={(_, items) =>
                  clock(Number(items[0]?.payload?.at))
                }
                formatter={(v, name, item) => (
                  <div className='flex w-full items-center justify-between gap-3'>
                    <span className='inline-flex min-w-0 items-center gap-1.5'>
                      <span
                        aria-hidden
                        className='size-2 shrink-0 rounded-full'
                        style={{ background: item.color }}
                      />
                      {name}
                    </span>
                    <strong className='tabular-nums'>
                      {format(Number(v))}
                    </strong>
                  </div>
                )}
              />
            }
            cursor={{
              stroke: 'var(--muted-foreground)',
              strokeDasharray: '3 3',
            }}
          />
          <CartesianGrid vertical={false} strokeDasharray='3 4' />
          <XAxis
            type='number'
            dataKey='at'
            axisLine={false}
            tickLine={false}
            tickMargin={9}
            allowDataOverflow={props.detail}
            domain={start === end ? [start - 60000, end + 60000] : [start, end]}
            ticks={ticks}
            interval='preserveStartEnd'
            tick={{ fill: 'var(--muted-foreground)' }}
            tickFormatter={clock}
            minTickGap={12}
          />
          <YAxis
            width={48}
            tick={{ fill: 'var(--muted-foreground)' }}
            axisLine={false}
            tickLine={false}
            domain={
              view === 'delta'
                ? ['auto', 'auto']
                : [0, view === 'p' || view === 'feasible' ? 'auto' : 100]
            }
            tickFormatter={(n) => (percent ? `${number(n)}%` : number(n))}
          />
          {view === 'delta' && (
            <ReferenceLine y={0} stroke='var(--muted-foreground)' />
          )}
          {stacked ? (
            props.accounts.map((a, i) => (
              <Area
                key={a.id}
                type='stepAfter'
                dataKey={`share${a.id}`}
                name={label(a)}
                stackId='shares'
                fill={accent(i)}
                stroke={accent(i)}
                isAnimationActive={false}
                fillOpacity={0.6}
              />
            ))
          ) : (
            <Area
              type='stepAfter'
              dataKey='next'
              name={adjusted}
              fill={`url(#${fillId})`}
              fillOpacity={1}
              stroke='var(--color-next)'
              strokeWidth={2.75}
              dot={dots && { r: 2.5, fill: 'var(--card)' }}
              isAnimationActive={false}
              connectNulls={false}
            />
          )}
          {compare && (
            <Line
              type='stepAfter'
              dataKey='previous'
              name={t('Current group replay')}
              stroke='var(--color-previous)'
              strokeWidth={1.8}
              strokeDasharray='5 4'
              dot={chart.length === 1}
              isAnimationActive={false}
            />
          )}
          {showActual && (
            <Line
              dataKey='actual'
              name={t('Actual new sessions')}
              stroke='var(--color-actual)'
              strokeWidth={2}
              strokeDasharray='2 4'
              dot={{ r: 2 }}
              isAnimationActive={false}
            />
          )}
          {showMarks &&
            marks.map((i) => (
              <ReferenceLine
                key={i}
                x={rows[i].at}
                stroke={
                  stops.has(i)
                    ? 'var(--color-rose-500)'
                    : 'var(--color-sky-500)'
                }
                strokeOpacity={0.8}
                strokeDasharray='4 4'
                strokeWidth={1.5}
              />
            ))}
          <ReferenceLine
            x={rows[index].at}
            stroke='var(--foreground)'
            strokeOpacity={0.65}
          />
          {cursor?.next != null && (
            <ReferenceDot
              x={rows[index].at}
              y={cursor.next}
              r={5}
              fill='var(--color-next)'
              stroke='var(--card)'
              strokeWidth={2}
            />
          )}
        </ComposedChart>
      </ChartContainer>
    </div>
  )
}
