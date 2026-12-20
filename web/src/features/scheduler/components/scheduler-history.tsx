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
import { keepPreviousData, useQuery } from '@tanstack/react-query'
import type { ColumnDef } from '@tanstack/react-table'
import { useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { DataTablePage, useDataTable } from '@/components/data-table'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { toIntlLocale } from '@/i18n/languages'
import { formatTimestamp } from '@/lib/format'

import { getSchedulerHistory } from '../api'
import { schedulerLabel, schedulerOutcomeLabel } from '../lib/labels'
import type { HistoryFilters, SchedulerEvent } from '../types'
import { SchedulerEventDetails } from './decision-details'

const EMPTY_EVENTS: SchedulerEvent[] = []

export function SchedulerHistory(props: {
  autoRefresh: boolean
  userId?: number
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [filters, setFilters] = useState<HistoryFilters>({
    page: 1,
    page_size: 20,
  })
  const [channelInput, setChannelInput] = useState('')
  const [eventType, setEventType] = useState('all')
  const [selectedEvent, setSelectedEvent] = useState<SchedulerEvent | null>(
    null
  )
  const invalidId =
    channelInput.trim() !== '' &&
    (!/^\d+$/.test(channelInput.trim()) ||
      Number(channelInput) < 1 ||
      !Number.isSafeInteger(Number(channelInput)))
  const query = useQuery({
    queryKey: ['scheduler', props.userId, 'history', filters],
    queryFn: ({ signal }) => getSchedulerHistory(filters, signal),
    // Keep the current rows and total while changing pages or filters so the
    // pagination controls do not transiently collapse to a single page.
    placeholderData: keepPreviousData,
    refetchInterval: props.autoRefresh ? 5000 : false,
    retry: false,
    meta: { errorToast: false },
  })
  const columns = useMemo<ColumnDef<SchedulerEvent>[]>(
    () => [
      {
        accessorKey: 'timestamp',
        header: t('Time'),
        size: 190,
        cell: ({ row }) => formatTimestamp(row.original.timestamp),
        meta: { label: t('Time'), mobileTitle: true },
      },
      {
        accessorKey: 'type',
        header: t('Event'),
        size: 170,
        cell: ({ row }) => schedulerLabel(row.original.type, t),
        meta: { label: t('Event') },
      },
      {
        id: 'channel',
        header: t('Channel'),
        size: 260,
        cell: ({ row }) =>
          row.original.channel_id > 0
            ? `${row.original.channel_name || t('Removed channel')} · #${row.original.channel_id}`
            : '—',
        meta: { label: t('Channel') },
      },
      {
        accessorKey: 'model',
        header: t('Model'),
        size: 160,
        cell: ({ row }) => row.original.model || '—',
        meta: { label: t('Model') },
      },
      {
        accessorKey: 'group',
        header: t('Group'),
        size: 130,
        cell: ({ row }) => row.original.group || '—',
        meta: { label: t('Group') },
      },
      {
        accessorKey: 'reason',
        header: t('Decision / reason'),
        size: 320,
        cell: ({ row }) => (
          <span className='break-words'>
            {schedulerLabel(row.original.reason, t)}
          </span>
        ),
        meta: { label: t('Decision / reason') },
      },
      {
        id: 'rate',
        header: t('Procurement rate at event'),
        size: 190,
        cell: ({ row }) => {
          const event = row.original
          if (event.rate == null) return '—'
          return (
            <div>
              <p className='tabular-nums'>
                {new Intl.NumberFormat(locale, {
                  maximumFractionDigits: 6,
                }).format(event.rate)}
                ×
              </p>
              <p className='text-muted-foreground text-xs'>
                {event.rate_source === 'manual'
                  ? t('Manual rate')
                  : schedulerLabel(event.rate_source || 'unknown', t)}
              </p>
            </div>
          )
        },
        meta: { label: t('Procurement rate at event') },
      },
      {
        id: 'outcome',
        header: t('User outcome / upstream health'),
        size: 230,
        cell: ({ row }) => {
          if (row.original.outcome)
            return (
              <div className='space-y-1 text-xs'>
                <p>
                  {t('User outcome')}:{' '}
                  {schedulerOutcomeLabel(row.original.outcome.user_outcome, t)}
                </p>
                <p>
                  {t('Upstream health outcome')}:{' '}
                  {schedulerLabel(row.original.outcome.health_outcome, t)}
                </p>
              </div>
            )
          if (row.original.success == null) return '—'
          return (
            <div className='space-y-1'>
              <Badge variant={row.original.success ? 'outline' : 'destructive'}>
                {row.original.success ? t('Success') : t('Failure')}
              </Badge>
              {row.original.type === 'attempt' && (
                <p className='text-muted-foreground text-xs'>
                  {t(
                    'Legacy attempt result; user delivery was not recorded separately.'
                  )}
                </p>
              )}
            </div>
          )
        },
        meta: { label: t('User outcome / upstream health') },
      },
      {
        id: 'details',
        header: t('Details'),
        size: 130,
        cell: ({ row }) =>
          row.original.decision || row.original.outcome ? (
            <Button
              size='sm'
              variant='outline'
              onClick={() => setSelectedEvent(row.original)}
              aria-label={t('View scheduling event {{id}}', {
                id: row.original.id,
              })}
            >
              {t('View details')}
            </Button>
          ) : (
            <span className='text-muted-foreground text-xs'>
              {t('No recorded details')}
            </span>
          ),
        meta: { label: t('Details') },
      },
    ],
    [t, locale]
  )
  const { table } = useDataTable({
    data: query.data?.items ?? EMPTY_EVENTS,
    columns,
    getRowId: (event) => String(event.id),
    totalCount: query.data?.total ?? 0,
    pagination: { pageIndex: filters.page - 1, pageSize: filters.page_size },
    onPaginationChange: (updater) =>
      setFilters((previous) => {
        const current = {
          pageIndex: previous.page - 1,
          pageSize: previous.page_size,
        }
        const next = typeof updater === 'function' ? updater(current) : updater
        return {
          ...previous,
          page: next.pageSize === previous.page_size ? next.pageIndex + 1 : 1,
          page_size: next.pageSize,
        }
      }),
    enableRowSelection: false,
    enableSorting: false,
    manualPagination: true,
    manualFiltering: true,
  })
  const eventTypes = [
    'all',
    'selection',
    'session',
    'attempt',
    'probe',
    'idle_probe',
    'health',
    'config',
    'policy',
    'channel_added',
    'channel_updated',
    'channel_deleted',
  ]

  return (
    <section aria-label={t('Decision history')} className='space-y-3'>
      <div>
        <h3 className='font-semibold'>{t('Decision history')}</h3>
        <p className='text-muted-foreground mt-1 text-xs'>
          {t(
            'The latest 2,000 events survive restarts. Deleted channels keep their historical names.'
          )}
        </p>
      </div>
      <DataTablePage
        table={table}
        columns={columns}
        isLoading={query.isPending}
        isFetching={query.isFetching}
        className='h-auto min-h-0'
        paginationInFooter={false}
        applyHeaderSize
        emptyTitle={
          query.isError
            ? t('Failed to load scheduling history')
            : t('No scheduling events yet')
        }
        toolbar={
          <div className='space-y-2'>
            <form
              className='flex flex-wrap items-end gap-2'
              onSubmit={(event) => {
                event.preventDefault()
                if (!invalidId)
                  setFilters((previous) => ({
                    ...previous,
                    page: 1,
                    channel_id: channelInput.trim()
                      ? Number(channelInput)
                      : undefined,
                    type: eventType === 'all' ? undefined : eventType,
                  }))
              }}
            >
              <div className='space-y-1'>
                <Label htmlFor='scheduler-history-channel'>
                  {t('Channel ID')}
                </Label>
                <Input
                  id='scheduler-history-channel'
                  className='w-36'
                  inputMode='numeric'
                  value={channelInput}
                  aria-invalid={invalidId}
                  placeholder={t('All channels')}
                  onChange={(event) => setChannelInput(event.target.value)}
                />
              </div>
              <div className='space-y-1'>
                <Label htmlFor='scheduler-history-type'>
                  {t('Event type')}
                </Label>
                <Select
                  value={eventType}
                  onValueChange={(value) => {
                    if (value) setEventType(value)
                  }}
                  items={eventTypes.map((value) => ({
                    value,
                    label:
                      value === 'all'
                        ? t('All events')
                        : schedulerLabel(value, t),
                  }))}
                >
                  <SelectTrigger id='scheduler-history-type' className='w-48'>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {eventTypes.map((value) => (
                      <SelectItem key={value} value={value}>
                        {value === 'all'
                          ? t('All events')
                          : schedulerLabel(value, t)}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <Button type='submit' variant='outline' disabled={invalidId}>
                {t('Apply filters')}
              </Button>
              <Button
                type='button'
                variant='ghost'
                onClick={() => {
                  setChannelInput('')
                  setEventType('all')
                  setFilters({ page: 1, page_size: filters.page_size })
                }}
              >
                {t('Reset')}
              </Button>
            </form>
            {invalidId && (
              <p className='text-destructive text-xs' role='alert'>
                {t('Enter a positive channel ID or leave blank')}
              </p>
            )}
            {query.isError && (
              <Alert variant='destructive'>
                <AlertDescription className='flex items-center justify-between gap-2'>
                  <span>{t('Failed to load scheduling history')}</span>
                  <Button
                    size='sm'
                    variant='outline'
                    onClick={() => void query.refetch()}
                  >
                    {t('Retry')}
                  </Button>
                </AlertDescription>
              </Alert>
            )}
          </div>
        }
      />
      {selectedEvent && (
        <SchedulerEventDetails
          event={selectedEvent}
          onClose={() => setSelectedEvent(null)}
        />
      )}
    </section>
  )
}
