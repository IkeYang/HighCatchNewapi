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
import { ArrowRight, BrainCircuit, Database, Gauge } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'

import { Pick } from '../pools/Fields'
import { usePoolText } from '../pools/labels'
import type { Policy } from '../quality/types'
import { PolicyComparison } from './PolicyComparison'
import { ScoreMeter } from './ScoreMeter'
import type { View, Comparison } from './types'

export function Impact(props: {
  view: View
  result: Comparison
  before: Policy
  after: Policy
}) {
  const { t } = useTranslation()
  const { pct, rate } = usePoolText()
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
      cell: (_, i) => {
        const current = data.before?.[name]?.[i]
        return (
          <ScoreMeter
            label={t('Current')}
            tone='current'
            percent
            value={current == null ? null : current * 100}
          />
        )
      },
    },
    {
      id: 'base',
      header: t('Base'),
      cell: (_, i) => pct(data.base_shares[name][i] * 100),
    },
    {
      id: 'h',
      header: 'H',
      cell: (_, i) => (
        <ScoreMeter
          label={t('Short-term protection')}
          tone='weight'
          value={data.short_weights[name]?.[i]?.state?.h}
        />
      ),
    },
    {
      id: 'after',
      header: t('Projected share'),
      cell: (_, i) =>
        data.shares?.[name]?.[i] == null ? (
          '—'
        ) : (
          <>
            <ScoreMeter
              label={t('Projected share')}
              percent
              value={data.shares[name][i] * 100}
            />
            {data.short_weights[name]?.[i]?.standby && (
              <span className='text-muted-foreground block text-xs'>
                {t('Quality handoff')}
              </span>
            )}
          </>
        ),
    },
  ]
  const estimates = metrics && [
    {
      label: t('Projected intelligence'),
      icon: BrainCircuit,
      from: pct(metrics[0].q),
      to: pct(metrics[1].q),
    },
    {
      label: t('Projected cache hit rate'),
      icon: Database,
      from: unknown ? '—' : pct(metrics[0].cache),
      to: unknown ? '—' : pct(metrics[1].cache),
    },
    {
      label: t('Purchase rate'),
      icon: Gauge,
      from: rate(metrics[0].cost),
      to: rate(metrics[1].cost),
    },
  ]
  return (
    <div className='@container min-w-0 space-y-3 text-sm'>
      <PolicyComparison
        before={props.before}
        after={props.after}
        steps={data.steps}
        walk={data.walk}
      />
      {choices.length > 1 && (
        <Pick
          compact
          label={t('Preview model')}
          items={choices.map((value) => ({ value, label: value }))}
          value={name}
          onChange={choose}
        />
      )}
      {estimates && (
        <dl className='bg-card grid gap-4 rounded-2xl border p-4 shadow-xs @2xl:grid-cols-3'>
          {estimates.map(({ label, icon: Icon, from, to }) => (
            <div key={label}>
              <dt className='text-muted-foreground flex items-center gap-2 text-xs font-medium'>
                <Icon
                  className='size-4 text-teal-700 dark:text-teal-300'
                  aria-hidden
                />
                {label}
              </dt>
              <dd className='mt-1 flex flex-wrap items-center gap-2 tabular-nums'>
                <span className='text-muted-foreground'>
                  <span className='sr-only'>{t('Current')} </span>
                  {from}
                </span>
                <ArrowRight
                  aria-hidden
                  className='text-muted-foreground size-4'
                />
                <strong className='text-xl font-semibold tracking-tight'>
                  <span className='sr-only'>{t('Preview')} </span>
                  {to}
                </strong>
              </dd>
            </div>
          ))}
        </dl>
      )}
      {rows.length > 0 ? (
        <StaticDataTable columns={cols} data={rows} getRowKey={(id) => id} />
      ) : (
        <p>{t('Waiting for data')}</p>
      )}
    </div>
  )
}
