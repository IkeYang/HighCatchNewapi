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
import {
  Database,
  Fingerprint,
  ScanEye,
  CircleCheckBig,
  CalendarRange,
  RefreshCw,
} from 'lucide-react'
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import { Badge } from '@/components/ui/badge'
import { cn } from '@/lib/utils'

import type { Snapshot } from './types'
import { useText } from './use-text'

export function HistoryStats(props: {
  data: Snapshot
  zone: string
  actions?: ReactNode
  digest?: string
  change?: number
  gaps: string[]
}) {
  const { t } = useTranslation()
  const { describe, clock, number, pct } = useText(props.zone)
  const data = props.data
  const estimate = data.source === 'lab_estimate'
  const monitored = data.source === 'monitor' || estimate
  const legacy = data.source === 'archive'
  const stale = props.gaps.includes('stale_snapshot')
  const metadata = props.gaps.filter((g) => g !== 'stale_snapshot')
  const dualCount = data.valid + data.unknown + (data.expired ?? 0)
  const stats: {
    name: string
    value: number
    icon: typeof Database
    color: string
    ratio?: number
  }[] = [
    {
      name: t('Accounts'),
      value: data.accounts?.length ?? 0,
      icon: Database,
      color: 'text-indigo-700 bg-indigo-500/10 dark:text-indigo-300',
    },
    ...(data.dual_cadence
      ? [
          {
            name: t('Fingerprint'),
            value: data.fingerprints ?? 0,
            icon: Fingerprint,
            color: 'text-sky-700 bg-sky-500/10 dark:text-sky-300',
          },
        ]
      : []),
    {
      name: data.dual_cadence ? t('Pelican') : t('Rounds'),
      value: dualCount,
      icon: ScanEye,
      color: 'text-violet-700 bg-violet-500/10 dark:text-violet-300',
    },
    {
      name: t('Valid'),
      value: data.valid,
      icon: CircleCheckBig,
      color: 'text-teal-700 bg-teal-500/10 dark:text-teal-300',
      ratio: dualCount > 0 ? (100 * data.valid) / dualCount : undefined,
    },
  ]
  return (
    <div className='@container space-y-2 text-xs tabular-nums'>
      <dl
        className={cn(
          'bg-muted/35 grid grid-cols-2 gap-2 rounded-xl border p-2 @2xl:gap-4 @2xl:p-3',
          data.dual_cadence ? '@lg:grid-cols-4' : '@lg:grid-cols-3'
        )}
      >
        {stats.map(({ name, value, icon: Icon, color, ratio }) => (
          <div
            key={name}
            className='grid min-w-0 grid-cols-[auto_1fr] items-center gap-x-2'
          >
            <dt className='contents'>
              <span
                className={cn(
                  'row-span-2 grid size-7 place-items-center rounded-lg @2xl:size-9',
                  color
                )}
              >
                <Icon className='size-4 @2xl:size-5' aria-hidden='true' />
              </span>
              <span className='text-muted-foreground font-medium wrap-anywhere'>
                {name}
              </span>
            </dt>
            <dd className='col-start-2 flex flex-wrap items-baseline gap-x-2 text-lg font-semibold tracking-tight @2xl:text-xl'>
              {number(value)}
              {ratio != null && (
                <span className='text-xs font-medium text-teal-700 dark:text-teal-300'>
                  {pct(ratio)}
                </span>
              )}
            </dd>
          </div>
        ))}
      </dl>
      <div className='text-muted-foreground flex flex-wrap items-center gap-x-3 gap-y-1.5 leading-relaxed'>
        <Badge
          className='h-auto max-w-full whitespace-normal'
          variant={
            estimate ||
            data.source === 'synthetic' ||
            data.source === 'estimate'
              ? 'warning'
              : 'secondary'
          }
        >
          {describe(data.source)}
        </Badge>
        <span className='inline-flex items-center gap-1.5'>
          <CalendarRange aria-hidden='true' className='size-3.5 shrink-0' />
          {t('Observed coverage')} {clock(data.first_ms)} –{' '}
          {clock(data.last_ms)}
        </span>
        {data.synced_ms > 0 && (
          <span className='inline-flex items-center gap-1.5'>
            <RefreshCw aria-hidden='true' className='size-3.5 shrink-0' />
            {t('Synced through')} {clock(data.synced_ms)}
          </span>
        )}
        {stale && (
          <Badge
            variant='destructive'
            className='h-auto max-w-full whitespace-normal'
          >
            {describe('stale_snapshot')}
          </Badge>
        )}
        {props.actions && <div className='sm:ms-auto'>{props.actions}</div>}
        {props.change != null && (
          <span>
            {t('Net change')} {number(props.change)}
          </span>
        )}
      </div>
      {monitored && (
        <p className='text-muted-foreground leading-relaxed'>
          {t(
            'Unmapped monitoring cohort. Production shares and sessions are unknown.'
          )}{' '}
          {estimate && (
            <span className='text-foreground'>
              {t(
                'Equal starting weights. Targets require a valid score for every active account.'
              )}
            </span>
          )}
        </p>
      )}
      {legacy && (
        <p>
          {t(
            'Original five-minute scores. The archive is separate from the current roster.'
          )}
        </p>
      )}
      {!data.dual_cadence &&
        (data.source === 'dmit_v2' || data.source === 'estimate') && (
          <p>
            {t(
              'Legacy history. Set QUALITY_REPLAY_PATH to the dual-cadence replay file to use the new timing.'
            )}
          </p>
        )}
      {data.dual_cadence && !monitored && (
        <p>
          {t(
            'This replay simulates weight changes. Production schedules and routing stay unchanged.'
          )}
        </p>
      )}
      <details className='text-muted-foreground leading-relaxed'>
        <summary className='cursor-pointer break-words'>
          {t('Frozen window')} ·{' '}
          <span title={data.data_id}>#{data.data_id.slice(0, 10)}</span> · v
          {data.version}
          {props.digest && (
            <span title={props.digest}>
              {' '}
              · {t('Digest')} {props.digest.slice(0, 10)}
            </span>
          )}
          {' · '}
          <span
            className={cn(
              data.unknown > 0 && 'text-amber-800 dark:text-amber-300'
            )}
          >
            {t('Unknown')} {number(data.unknown)}
          </span>{' '}
          ·{' '}
          <span
            className={cn(
              !!data.expired && 'text-amber-800 dark:text-amber-300'
            )}
          >
            {t('Expired')} {number(data.expired)}
          </span>
        </summary>
        <div className='mt-1 space-y-1'>
          <p>
            [{clock(data.from_ms)}, {clock(data.to_ms)}) · {props.zone}
          </p>
          <p>
            {t('Unmapped')} {number(data.unmapped)} · {t('Duplicates')}{' '}
            {number(data.duplicates)}
          </p>
          {data.dual_cadence && (
            <p>
              {t(
                'Fingerprints every 10 min, Pelican every 30 min. Fingerprints alone cannot identify the model.'
              )}{' '}
              {t(
                'Only distinct valid Pelican results count. Retests use their recorded times.'
              )}
            </p>
          )}
          {metadata.length > 0 && <p>{metadata.map(describe).join(' · ')}</p>}
        </div>
      </details>
    </div>
  )
}
