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
import { Activity, TriangleAlert } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import {
  CartesianGrid,
  ComposedChart,
  Line,
  ReferenceLine,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'

import { ChartContainer, ChartTooltipContent } from '@/components/ui/chart'

import { useText } from '../quality/use-text'

type Sample = {
  at: number
  latency?: number
  ttft?: number
  anomaly: boolean
}

export function DispatchChart(props: {
  samples: Sample[]
  index: number
  seek: (index: number) => void
}) {
  const { t } = useTranslation()
  const { clock, number } = useText('Asia/Shanghai')
  // This page is an ordered list, not a regularly sampled time series.
  const points = props.samples.map((sample, i) => ({
    event: i + 1,
    at: sample.at,
    latency: sample.latency && sample.latency > 0 ? sample.latency : null,
    ttft: sample.ttft && sample.ttft > 0 ? sample.ttft : null,
    anomaly: sample.anomaly,
  }))
  const alerts = points.filter((p) => p.anomaly)
  const series = [
    { key: 'latency', label: t('Latency'), color: '#0d9488' },
    { key: 'ttft', label: 'TTFT', color: '#818cf8' },
  ] as const
  const measured = series.filter(({ key }) =>
    points.some((p) => p[key] != null)
  )
  if (points.length < 2 || !measured.length) return null
  const title = t('Dispatch latency by event on this page')
  return (
    <figure className='min-w-0 space-y-2'>
      <figcaption className='flex flex-wrap items-center gap-x-4 gap-y-2 text-xs tabular-nums'>
        <strong className='inline-flex items-center gap-1.5 text-sm'>
          <Activity
            aria-hidden
            className='size-4 text-teal-700 dark:text-teal-300'
          />
          {title} · ms
        </strong>
        {measured.map((line) => (
          <span key={line.key} className='inline-flex items-center gap-1.5'>
            <span
              aria-hidden
              className='h-0.5 w-4 rounded-full'
              style={{ backgroundColor: line.color }}
            />
            {line.label}
          </span>
        ))}
        <span className='inline-flex items-center gap-1 text-amber-800 dark:text-amber-300'>
          <TriangleAlert className='size-3.5' aria-hidden />
          {t('Flagged events')} {number(alerts.length)}
        </span>
      </figcaption>
      <ChartContainer
        role='group'
        className='h-44 w-full cursor-crosshair'
        config={{}}
        aria-label={title}
      >
        {/* Resolve a tap after Recharts updates its active point for the frame. */}
        <ComposedChart
          throttledEvents={['mousemove', 'touchmove', 'click']}
          data={points}
          margin={{ top: 6, right: 14, left: 0, bottom: 0 }}
          onClick={({ activeTooltipIndex }) => {
            if (activeTooltipIndex == null) return
            const i = Number(activeTooltipIndex)
            if (points[i]) props.seek(i)
          }}
        >
          <CartesianGrid vertical={false} strokeDasharray='3 4' />
          <XAxis
            tick={{ fill: 'var(--muted-foreground)' }}
            dataKey='event'
            tickLine={false}
            axisLine={false}
            tickFormatter={(v) => `#${v}`}
            minTickGap={18}
          />
          <YAxis
            tick={{ fill: 'var(--muted-foreground)' }}
            tickLine={false}
            axisLine={false}
            width={48}
            tickFormatter={number}
          />
          {alerts.map((p) => (
            <ReferenceLine
              key={p.event}
              x={p.event}
              stroke='#d97706'
              strokeDasharray='3 3'
            />
          ))}
          <ReferenceLine
            x={props.index + 1}
            stroke='var(--foreground)'
            strokeWidth={1.5}
          />
          <Tooltip
            content={
              <ChartTooltipContent
                labelFormatter={(_, items) => clock(items[0]?.payload?.at)}
                formatter={(value, label) => (
                  <span className='flex w-full items-center justify-between gap-4'>
                    {label}
                    <b>{number(Number(value))} ms</b>
                  </span>
                )}
              />
            }
          />
          {measured.map((line) => (
            <Line
              key={line.key}
              type='linear'
              name={line.label}
              dataKey={line.key}
              dot={{ r: 2.5, fill: line.color, strokeWidth: 0 }}
              strokeWidth={2}
              stroke={line.color}
              isAnimationActive={false}
              connectNulls={false}
            />
          ))}
        </ComposedChart>
      </ChartContainer>
    </figure>
  )
}
