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
import { useTranslation } from 'react-i18next'
import {
  CartesianGrid,
  ComposedChart,
  Line,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'

import { ChartContainer, ChartTooltipContent } from '@/components/ui/chart'

import { usePoolText } from '../pools/labels'
import type { Policy } from '../quality/types'

const knots = [0, 50, 80, 90, 100]

function curve(p: Policy, x: number) {
  if (x >= p.top) return 100
  const i = knots.indexOf(x)
  if (i >= 0) return [p.y0, p.y50, p.y80, p.y90][i]
  // The other policy can reach full weight between 90 and this policy's top.
  return p.y90 + ((x - 90) * (100 - p.y90)) / (p.top - 90)
}

type Props = {
  before: Policy
  after: Policy
  steps: number[]
  walk: number[][]
}

export function PolicyComparison(props: Props) {
  const { t } = useTranslation()
  const { number, pct } = usePoolText()
  const scores = [
    ...new Set([...knots, props.before.top, props.after.top]),
  ].sort((a, b) => a - b)
  const series = [
    {
      title: t('Score to weight'),
      axis: 'S → C',
      points: scores.map((score) => ({
        x: score,
        score,
        current: curve(props.before, score),
        preview: curve(props.after, score),
      })),
    },
    {
      title: t('Simulated decline and recovery'),
      axis: 'x → H',
      points: props.steps.map((score, i) => ({
        x: i + 1,
        score,
        current: props.walk[0]?.[i],
        preview: props.walk[1]?.[i],
      })),
    },
  ]
  return (
    <div className='grid min-w-0 gap-3 @3xl:grid-cols-2'>
      {series.map(({ title, axis, points }, i) => (
        <figure
          key={axis}
          className='bg-card min-w-0 rounded-2xl border p-4 shadow-xs'
        >
          <figcaption className='flex flex-wrap items-center justify-between gap-2 text-sm font-semibold'>
            {title}
            <span className='rounded-md bg-teal-600/10 px-2 py-1 font-mono text-xs text-teal-800 dark:text-teal-300'>
              {axis}
            </span>
          </figcaption>
          <div className='text-muted-foreground my-2 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs tabular-nums'>
            <span className='inline-flex items-center gap-1.5'>
              <span
                aria-hidden
                className='w-5 border-t-2 border-dashed border-indigo-500'
              />
              {t('Current')}
            </span>
            <span className='inline-flex items-center gap-1.5'>
              <span aria-hidden className='w-5 border-t-2 border-teal-600' />
              {t('Preview')}
            </span>
            {i === 0 && (
              <span className='ms-auto'>
                Top {props.before.top} → {props.after.top}
              </span>
            )}
          </div>
          {points.length ? (
            <ChartContainer
              role='group'
              config={{}}
              className='h-52 w-full'
              aria-label={title}
            >
              <ComposedChart
                data={points}
                margin={{ top: 10, right: 14, left: 0, bottom: 0 }}
              >
                <CartesianGrid vertical={false} strokeDasharray='3 4' />
                <XAxis
                  tick={{ fill: 'var(--muted-foreground)' }}
                  dataKey='x'
                  type='number'
                  domain={['dataMin', 'dataMax']}
                  ticks={i === 0 ? knots : points.map((p) => p.x)}
                  tickFormatter={(x) =>
                    i === 0 ? number(x) : number(props.steps[x - 1])
                  }
                  minTickGap={7}
                  axisLine={false}
                  tickLine={false}
                />
                <YAxis
                  tick={{ fill: 'var(--muted-foreground)' }}
                  width={35}
                  domain={[0, 100]}
                  ticks={[0, 25, 50, 75, 100]}
                  axisLine={false}
                  tickLine={false}
                />
                <Tooltip
                  content={
                    <ChartTooltipContent
                      labelFormatter={(_, items) => {
                        const point = items[0]?.payload
                        if (!point) return null
                        return i === 0
                          ? `S · ${number(point.score)}`
                          : `#${number(point.x)} · ${t('Raw score')} ${number(point.score)}`
                      }}
                      formatter={(v, label) => (
                        <span className='flex w-full items-center justify-between gap-4'>
                          {label}
                          <b>{pct(Number(v))}</b>
                        </span>
                      )}
                    />
                  }
                />
                <Line
                  name={t('Preview')}
                  dataKey='preview'
                  type='linear'
                  isAnimationActive={false}
                  stroke='#0d9488'
                  strokeWidth={3}
                  dot={{ r: 3, fill: 'var(--card)', strokeWidth: 2 }}
                />
                <Line
                  name={t('Current')}
                  dataKey='current'
                  type='linear'
                  isAnimationActive={false}
                  stroke='#818cf8'
                  strokeWidth={2}
                  strokeDasharray='5 5'
                  dot={false}
                />
              </ComposedChart>
            </ChartContainer>
          ) : (
            <p className='text-muted-foreground p-6 text-center'>
              {t('Waiting for data')}
            </p>
          )}
          <details className='text-muted-foreground border-t pt-2 text-xs'>
            <summary className='cursor-pointer'>
              {i === 0 ? t('Smoothed score') : t('Raw score')} · {t('Current')}{' '}
              / {t('Preview')}
            </summary>
            <dl className='mt-2 grid grid-cols-2 gap-2'>
              {points.map((point) => (
                <div
                  key={point.x}
                  className='bg-muted/50 rounded-lg p-2 tabular-nums'
                >
                  <dt>
                    {i === 1 && `#${number(point.x)} · `}
                    {i === 0 ? 'S' : 'x'} = {number(point.score)}
                  </dt>
                  <dd className='text-foreground mt-1 font-semibold'>
                    {pct(point.current)} → {pct(point.preview)}
                  </dd>
                </div>
              ))}
            </dl>
          </details>
        </figure>
      ))}
    </div>
  )
}
