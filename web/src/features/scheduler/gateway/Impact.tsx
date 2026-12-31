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

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'

import { Pick } from '../pools/Fields'
import { usePoolText } from '../pools/labels'
import type { Policy } from '../quality/types'
import type { View, Comparison } from './types'

export function Impact(props: {
  view: View
  result: Comparison
  before: Policy
  after: Policy
}) {
  const { t } = useTranslation()
  const { number, pct, rate } = usePoolText()
  const { group } = props.view
  const [focus, choose] = useState('')
  const choices = props.result.targets
  let name = props.view.name
  if (choices.includes(focus)) name = focus
  else if (!choices.includes(name)) name = choices[0] ?? name
  const data = props.result
  const metrics = data.metrics[name]
  const unknown = data.missing_cache[name]
  const rows = data.channels[name] ?? []
  const cols: StaticDataTableColumn<number>[] = [
    {
      id: 'name',
      header: t('Channel'),
      cell: (id) =>
        `#${id} ${group.catalog.find((c) => c.channel_id === id)?.name ?? ''}`,
    },
    {
      id: 'before',
      header: t('Current'),
      cell: (_, i) =>
        data.before?.[name]?.[i] == null
          ? '—'
          : pct(data.before[name][i] * 100),
    },
    {
      id: 'base',
      header: t('Base'),
      cell: (_, i) => pct(data.base_shares[name][i] * 100),
    },
    {
      id: 'h',
      header: 'H',
      cell: (_, i) => number(data.short_weights[name]?.[i]?.state?.h),
    },
    {
      id: 'after',
      header: t('Projected share'),
      cell: (_, i) =>
        data.shares?.[name]?.[i] == null ? (
          '—'
        ) : (
          <>
            {pct(data.shares[name][i] * 100)}
            {data.short_weights[name]?.[i]?.standby && (
              <span className='text-muted-foreground block text-xs'>
                {t('Quality handoff')}
              </span>
            )}
          </>
        ),
    },
  ]
  function chart(
    sets: number[][],
    title: string,
    x: number[],
    labels?: number[]
  ) {
    return (
      <div className='min-w-0 rounded-lg border p-3'>
        <h4 className='text-sm font-medium'>{title}</h4>
        <svg
          className='w-full'
          viewBox='0 0 360 142'
          role='img'
          aria-label={title}
        >
          {[0, 25, 50, 75, 100].map((v) => (
            <g key={v}>
              <text x={4} y={120 - v} fontSize='10' fill='currentColor'>
                {v}
              </text>
              <path
                d={`M26 ${117 - v}H350`}
                stroke='var(--border)'
                strokeDasharray='3,4'
              />
            </g>
          ))}
          {sets.map((set, j) => (
            <polyline
              key={j === 0 ? 'current' : 'preview'}
              points={set
                .map((v, i) => `${28 + x[i] * 3.2},${117 - v}`)
                .join(' ')}
              fill='none'
              stroke={j === 0 ? 'var(--muted-foreground)' : 'var(--chart-2)'}
              strokeDasharray={j === 0 ? '4 4' : undefined}
              strokeWidth={j === 0 ? 2 : 3}
            />
          ))}
          {x.map((v, i) =>
            !labels && !knots.includes(v) ? null : (
              <text
                key={v}
                x={28 + v * 3.2}
                y={134}
                fontSize='10'
                textAnchor='middle'
                fill='currentColor'
              >
                {labels?.[i] ?? v}
              </text>
            )
          )}
        </svg>
      </div>
    )
  }
  const knots = [0, 50, 80, 90, 100]
  const xs = [...new Set([...knots, props.before.top, props.after.top])].sort(
    (a, b) => a - b
  )
  function points(p: Policy) {
    return xs.map((x) => {
      const y = [p.y0, p.y50, p.y80, p.y90, 100]
      if (x >= p.top) return 100
      const i = knots.indexOf(x)
      if (i >= 0) return y[i]
      return p.y90 + ((x - 90) * (100 - p.y90)) / (p.top - 90)
    })
  }
  return (
    <div className='space-y-3 text-sm'>
      <p className='text-muted-foreground text-xs'>
        {t('Dashed line shows current settings. Solid line shows the preview.')}{' '}
        · Top {props.before.top} → {props.after.top}
      </p>
      <div className='grid gap-3 lg:grid-cols-2'>
        {chart(
          [points(props.before), points(props.after)],
          t('Score to weight'),
          xs
        )}
        {chart(
          data.walk,
          t('Simulated decline and recovery'),
          data.steps.map(
            (_, i) => (i * 100) / Math.max(1, data.steps.length - 1)
          ),
          data.steps
        )}
      </div>
      {choices.length > 1 && (
        <Pick
          compact
          label={t('Preview model')}
          items={choices.map((value) => ({ value, label: value }))}
          value={name}
          onChange={choose}
        />
      )}
      {metrics && (
        <div className='flex flex-wrap gap-4 rounded-lg border p-3'>
          <span>
            {t('Purchase rate')} {rate(metrics[0].cost)} →{' '}
            {rate(metrics[1].cost)}
          </span>
          <span>
            {t('Projected intelligence')} {pct(metrics[0].q)} →{' '}
            {pct(metrics[1].q)}
          </span>
          <span>
            {t('Projected cache hit rate')}{' '}
            {unknown
              ? '—'
              : `${pct(metrics[0].cache)} → ${pct(metrics[1].cache)}`}
          </span>
        </div>
      )}
      {rows.length > 0 ? (
        <StaticDataTable columns={cols} data={rows} getRowKey={(id) => id} />
      ) : (
        <p>{t('Waiting for data')}</p>
      )}
    </div>
  )
}
