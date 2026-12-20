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
import type { ColumnDef } from '@tanstack/react-table'
import { useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { DataTablePage, useDataTable } from '@/components/data-table'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatTimestamp } from '@/lib/format'

import { schedulerLabel, schedulerPercent } from '../lib/labels'
import type { SchedulerChannel, SchedulerMode } from '../types'
import { ChannelStabilityStatus } from './channel-stability-status'
import { ModelGroupHealthStatus } from './model-group-health'
import { RecoveryStatus } from './recovery-status'
import { SoftExitButton } from './soft-exit-button'

export function SchedulerChannels(props: {
  channels: SchedulerChannel[]
  canOperate: boolean
  isFetching: boolean
  schedulerMode: SchedulerMode
  onEdit: (channel: SchedulerChannel) => void
  canQuarantine?: boolean
  onQuarantine?: (channel: SchedulerChannel) => void
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [search, setSearch] = useState('')
  const filtered = useMemo(
    () =>
      props.channels.filter((channel) => {
        const haystack =
          `${channel.id} ${channel.name} ${channel.models} ${channel.groups}`.toLowerCase()
        return haystack.includes(search.trim().toLowerCase())
      }),
    [props.channels, search]
  )
  const columns = useMemo<ColumnDef<SchedulerChannel>[]>(
    () => [
      {
        accessorKey: 'name',
        header: t('Channel'),
        size: 260,
        cell: ({ row }) => (
          <div className='max-w-72 min-w-0 space-y-1'>
            <div className='font-medium break-words'>{row.original.name}</div>
            <div className='text-muted-foreground text-xs'>
              #{row.original.id} ·{' '}
              {Array.isArray(row.original.groups)
                ? row.original.groups.join(', ')
                : row.original.groups}
            </div>
          </div>
        ),
        meta: { label: t('Channel'), mobileTitle: true },
      },
      {
        id: 'health',
        header: t('Routing health'),
        size: 185,
        cell: ({ row }) => (
          <ModelGroupHealthStatus
            channel={row.original}
            canOperate={props.canOperate}
          />
        ),
        meta: { label: t('Routing health') },
      },
      {
        id: 'stability',
        header: t('Stability protection'),
        size: 245,
        cell: ({ row }) => <ChannelStabilityStatus channel={row.original} />,
        meta: { label: t('Stability protection') },
      },
      {
        id: 'recovery',
        header: t('Recovery (Beijing time)'),
        size: 250,
        cell: ({ row }) => (
          <RecoveryStatus state={row.original} health={row.original.health} />
        ),
        meta: { label: t('Recovery (Beijing time)') },
      },
      {
        id: 'price',
        header: t('Procurement rate'),
        size: 205,
        cell: ({ row }) => {
          let sourceLabel = schedulerLabel(row.original.rate_source, t)
          if (row.original.rate_source === 'manual')
            sourceLabel = t('Manual rate')
          if (row.original.rate_source === 'unknown')
            sourceLabel = t('Price unavailable')
          return (
            <div className='space-y-1'>
              <div className='font-medium tabular-nums'>
                {row.original.rate == null
                  ? t('Price unavailable')
                  : `${new Intl.NumberFormat(locale, { maximumFractionDigits: 6 }).format(row.original.rate)}×`}
              </div>
              <p className='text-muted-foreground text-xs'>{sourceLabel}</p>
              {row.original.rate_fresh_until > 0 && (
                <p className='text-muted-foreground text-xs'>
                  {t('Valid until {{time}}', {
                    time: formatTimestamp(row.original.rate_fresh_until),
                  })}
                </p>
              )}
            </div>
          )
        },
        meta: { label: t('Procurement rate') },
      },
      {
        id: 'traffic',
        header: t('Live traffic / outcomes'),
        size: 200,
        cell: ({ row }) => (
          <div className='space-y-1 text-xs'>
            <p className='font-medium'>
              {t('{{count}} in flight', { count: row.original.in_flight })} /{' '}
              {row.original.policy.max_concurrency || t('No limit')}
            </p>
            <p>
              {t('{{success}} succeeded · {{failure}} failed', {
                success: formatNumber(row.original.successes, locale),
                failure: formatNumber(row.original.failures, locale),
              })}
            </p>
            <p className='text-muted-foreground'>
              {t('Recent error estimate: {{rate}}', {
                rate: schedulerPercent(
                  row.original.requests > 0 ? row.original.ewma_error : null,
                  locale
                ),
              })}
            </p>
          </div>
        ),
        meta: { label: t('Live traffic / outcomes') },
      },
      {
        accessorKey: 'cache_token_rate',
        header: t('Cached input ratio'),
        size: 145,
        cell: ({ row }) => (
          <span className='tabular-nums'>
            {schedulerPercent(row.original.cache_token_rate, locale)}
          </span>
        ),
        meta: { label: t('Cached input ratio') },
      },
      {
        accessorKey: 'avg_ttft_ms',
        header: t('Mean first upstream event'),
        size: 180,
        cell: ({ row }) => (
          <div className='space-y-1'>
            <span className='tabular-nums'>
              {row.original.avg_ttft_ms == null
                ? t('Not yet measured')
                : `${formatNumber(row.original.avg_ttft_ms / 1000, locale)} s`}
            </span>
            <p className='text-muted-foreground text-xs'>
              {row.original.last_seen > 0
                ? formatTimestamp(row.original.last_seen)
                : '—'}
            </p>
          </div>
        ),
        meta: { label: t('Mean first upstream event') },
      },
      {
        accessorKey: 'selection_reason',
        header: t('Last routing reason'),
        size: 230,
        cell: ({ row }) => (
          <div className='max-w-64 space-y-1 text-xs break-words'>
            <p>{schedulerLabel(row.original.selection_reason, t)}</p>
            <p className='text-muted-foreground'>
              {t('Channel priority {{priority}} · weight {{weight}}', {
                priority: row.original.priority,
                weight: row.original.weight,
              })}
            </p>
            {(row.original.policy.priority != null ||
              row.original.policy.weight != null) && (
              <p className='text-muted-foreground'>
                {t('Overrides: priority {{priority}} · weight {{weight}}', {
                  priority: row.original.policy.priority ?? '—',
                  weight: row.original.policy.weight ?? '—',
                })}
              </p>
            )}
            {props.schedulerMode !== 'manual' &&
              row.original.policy.mode !== 'manual' &&
              (row.original.policy.priority != null ||
                row.original.policy.weight != null) && (
                <p className='text-muted-foreground'>
                  {t('Priority and weight overrides inactive')}
                </p>
              )}
          </div>
        ),
        meta: { label: t('Last routing reason') },
      },
      {
        id: 'actions',
        header: t('Actions'),
        size: 165,
        cell: ({ row }) => (
          <div className='flex flex-col items-start gap-2'>
            <SoftExitButton
              channel={row.original}
              canOperate={props.canOperate}
            />
            <Button
              size='sm'
              variant='outline'
              disabled={!props.canOperate || row.original.status === 4}
              onClick={() => props.onEdit(row.original)}
              aria-label={t('Edit routing policy for {{name}}', {
                name: row.original.name,
              })}
            >
              {t('Routing policy')}
            </Button>
            {props.onQuarantine && (
              <Button
                size='sm'
                variant='outline'
                disabled={!props.canQuarantine || row.original.status === 4}
                onClick={() => props.onQuarantine?.(row.original)}
                aria-label={t('Move {{name}} to quarantine', {
                  name: row.original.name,
                })}
              >
                {row.original.status === 4
                  ? t('In quarantine')
                  : t('Move to quarantine')}
              </Button>
            )}
          </div>
        ),
        meta: { label: t('Actions') },
      },
    ],
    [
      t,
      locale,
      props.canOperate,
      props.canQuarantine,
      props.onEdit,
      props.onQuarantine,
      props.schedulerMode,
    ]
  )
  const { table } = useDataTable({
    data: filtered,
    columns,
    getRowId: (channel) => String(channel.id),
    enableRowSelection: false,
    enableSorting: false,
    initialPagination: { pageIndex: 0, pageSize: 20 },
    withPaginationRowModel: true,
  })

  return (
    <section aria-label={t('Live channels')} className='space-y-3'>
      <div>
        <h3 className='font-semibold'>{t('Live channels')}</h3>
        <p className='text-muted-foreground mt-1 text-xs'>
          {t(
            'Health is isolated by model and group. Rows without recent samples do not prove availability.'
          )}
        </p>
        <p className='text-muted-foreground mt-1 text-xs'>
          {t(
            'An upstream stream failure after delivery activates a 1-second buffer. It ends after 30 minutes without another such failure.'
          )}
        </p>
        <p className='text-muted-foreground mt-1 text-xs'>
          {t(
            'Automatic soft exit reduces new-session admission as errors rise. Existing sessions stay on their channel while it remains enabled and compatible.'
          )}
        </p>
      </div>
      <DataTablePage
        table={table}
        columns={columns}
        isFetching={props.isFetching}
        className='h-auto min-h-0'
        paginationInFooter={false}
        applyHeaderSize
        emptyTitle={t('No matching channels')}
        emptyDescription={t(
          'New channels appear automatically after they are added in Channels.'
        )}
        toolbar={
          <Input
            className='max-w-sm'
            aria-label={t('Search channels or models')}
            placeholder={t('Search channels or models')}
            value={search}
            onChange={(event) => {
              setSearch(event.target.value)
              table.setPageIndex(0)
            }}
          />
        }
      />
    </section>
  )
}
