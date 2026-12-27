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
import { Activity, Info } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Progress } from '@/components/ui/progress'

import { Block, Pick } from '../pools/Fields'
import { usePoolText } from '../pools/labels'
import type { ReplayItem, SourceSnapshot } from './types'

export function ReplayPanel(props: {
  snapshot?: SourceSnapshot
  disabled: boolean
  onModel: (model: string) => void
}) {
  const { t } = useTranslation()
  const { number, pct, word, rate } = usePoolText()
  const data = props.snapshot
  const run = data?.replay
  if (!data || !run) {
    return (
      <EmptyState
        bordered
        icon={Activity}
        title={data ? t('No eligible usage samples') : t('Scheduling replay')}
        description={t(
          'Only connected accounts with matching model usage can be replayed.'
        )}
        action={
          <Button
            variant='outline'
            disabled={props.disabled}
            onClick={() => props.onModel('')}
          >
            {t('Fetch from SUB')}
          </Button>
        }
      />
    )
  }
  const names = new Map(data.accounts.map((row) => [row.account_id, row.name]))
  const columns: StaticDataTableColumn<ReplayItem>[] = [
    {
      id: 'account',
      header: t('Account'),
      cell: (row) => (
        <div className='flex min-w-40 flex-col gap-0.5 py-1'>
          <span
            className='max-w-64 truncate font-medium'
            title={names.get(row.account_id)}
          >
            {names.get(row.account_id)}
          </span>
          <span className='text-muted-foreground text-xs'>
            SUB #{row.account_id}
          </span>
        </div>
      ),
    },
    {
      id: 'samples',
      header: t('Usage / upstream errors'),
      cell: (row) => `${number(row.samples)} / ${number(row.upstream_errors)}`,
    },
    {
      id: 'cache',
      header: t('Observed cache hit rate'),
      cell: (row) => pct(row.cache_pct),
    },
    {
      id: 'cost',
      header: t('Cost reference'),
      cell: (row) => (
        <span>
          {rate(row.reference_multiplier)}
          {row.multiplier_only ? ' *' : ''}
        </span>
      ),
    },
    {
      id: 'share',
      header: t('Suggested share'),
      cell: (row) => (
        <div className='flex min-w-36 items-center gap-2'>
          <Progress
            className='w-16'
            aria-label={`${t('Suggested share')} #${row.account_id}`}
            value={100 * row.share}
          />
          {pct(100 * row.share)}
        </div>
      ),
    },
    {
      id: 'allocated',
      header: t('Simulated picks'),
      cell: (row) => (
        <strong className='tabular-nums'>{number(row.allocated)}</strong>
      ),
    },
  ]
  const items = [...run.items].sort(
    (a, b) => b.allocated - a.allocated || b.samples - a.samples
  )
  const stats = [
    [t('Usage samples'), number(run.sampled)],
    [t('Observed cache hit rate'), pct(run.observed_cache_pct)],
    [t('Projected cache hit rate'), pct(run.projected_cache_pct)],
    [t('Simulated picks'), `${number(run.simulated_dispatches)} / 100`],
  ]
  return (
    <Block
      title={t('Scheduling replay')}
      description={t(
        'Up to 24 hours of SUB samples. No upstream requests or policy changes.'
      )}
      actions={
        <div className='min-w-44'>
          <Pick
            compact
            label={t('Model')}
            disabled={props.disabled}
            value={run.model}
            onChange={props.onModel}
            items={data.models.map((v) => ({ value: v, label: v }))}
          />
        </div>
      }
    >
      <div className='bg-muted/50 flex flex-wrap items-center gap-2 rounded-lg p-3 text-xs'>
        <Info aria-hidden='true' className='size-4' />
        <span className='font-semibold'>
          {t('Test assumption · no degradation (Q = 100%)')}
        </span>
        <span className='text-muted-foreground'>
          {t('Simulation only. Saved quality and live routing are unchanged.')}
        </span>
        <Badge
          variant={run.status === 'advice' ? 'outline' : 'warning'}
          className='sm:ml-auto'
        >
          {run.status === 'limited'
            ? t('Replay limit reached')
            : word(run.status)}
        </Badge>
      </div>
      <dl className='grid grid-cols-2 gap-4 sm:grid-cols-4'>
        {stats.map(([k, v]) => (
          <div key={k}>
            <dt className='text-muted-foreground mb-1 text-xs'>{k}</dt>
            <dd className='text-xl font-semibold tabular-nums'>{v}</dd>
          </div>
        ))}
      </dl>
      <div className='flex flex-wrap gap-x-5 gap-y-1 text-xs'>
        <span>
          {t('Cache target')} · {pct(run.cache_goal_pct)}
        </span>
        <span>
          {t('Billing reference')} · {rate(run.billed_multiplier)}
        </span>
        {run.joint_models > 1 && (
          <span>
            {t('Models planned together')} · {number(run.joint_models)}
          </span>
        )}
        <span className='text-muted-foreground'>{run.weights_version}</span>
      </div>
      {run.first_ten.length > 0 && (
        <div className='flex flex-wrap items-center gap-1.5 text-xs'>
          <span>{t('First ten picks')}</span>
          <span className='text-foreground break-words tabular-nums'>
            {run.first_ten.map((id) => `#${id}`).join(' → ')}
          </span>
        </div>
      )}
      <StaticDataTable
        data={items}
        columns={columns}
        getRowKey={(row) => row.account_id}
      />
      <p className='text-muted-foreground text-xs leading-relaxed'>
        {run.pricing_basis === 'sub_rate_5'
          ? t(
              'Replay uses supplier or manual rates and SUB ÷ 5. Accounts without rates are excluded.'
            )
          : t(
              'Reference values use SUB statistics, not supplier invoices. * Account multiplier fallback. Errors are sampled, not final delivery rates.'
            )}
      </p>
    </Block>
  )
}
