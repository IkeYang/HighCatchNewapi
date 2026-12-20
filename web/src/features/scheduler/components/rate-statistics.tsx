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
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { StaticDataTable } from '@/components/data-table'
import { DateTimePicker } from '@/components/datetime-picker'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { getSchedulerRateStats } from '../api'
import {
  ratePickerDate,
  ratePickerTimestamp,
  ratePresetRange,
  type RatePeriod,
} from '../lib/rate-stats-time'

export function RateStatistics(props: { userId?: number }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [period, setPeriod] = useState<RatePeriod>('today')
  const [range, setRange] = useState(() => ratePresetRange('today'))
  const [startDate, setStartDate] = useState<Date | undefined>(() =>
    ratePickerDate(range.start)
  )
  const [endDate, setEndDate] = useState<Date | undefined>(() =>
    ratePickerDate(range.end)
  )
  const query = useQuery({
    queryKey: ['scheduler-rate-stats', props.userId, range.start, range.end],
    queryFn: ({ signal }) => getSchedulerRateStats(range, signal),
    retry: false,
    staleTime: 30000,
    meta: { errorToast: false },
  })
  const stats = query.data
  const customStart = ratePickerTimestamp(startDate)
  const customEnd = ratePickerTimestamp(endDate)
  const valid =
    Number.isFinite(customStart) &&
    Number.isFinite(customEnd) &&
    customStart >= 0 &&
    customEnd > customStart
  const rateFormat = new Intl.NumberFormat(locale, { maximumFractionDigits: 6 })
  const dateFormat = new Intl.DateTimeFormat(locale, {
    timeZone: 'Asia/Shanghai',
    dateStyle: 'medium',
    timeStyle: 'medium',
  })
  const periods: { value: RatePeriod; label: string }[] = [
    { value: 'today', label: t('Today') },
    { value: 'yesterday', label: t('Yesterday') },
    { value: 'week', label: t('Last 7 days') },
    { value: 'month', label: t('Last 30 days') },
    { value: 'custom', label: t('Custom time range') },
  ]

  return (
    <section
      className='space-y-4'
      aria-label={t('Approximate rate statistics')}
    >
      <div
        className='flex flex-wrap gap-2'
        role='group'
        aria-label={t('Statistics time range')}
      >
        {periods.map((item) => (
          <Button
            key={item.value}
            variant={period === item.value ? 'default' : 'outline'}
            size='sm'
            aria-pressed={period === item.value}
            onClick={() => {
              setPeriod(item.value)
              if (item.value !== 'custom') {
                const next = ratePresetRange(item.value)
                setRange(next)
                setStartDate(ratePickerDate(next.start))
                setEndDate(ratePickerDate(next.end))
              }
            }}
          >
            {item.label}
          </Button>
        ))}
      </div>
      {period === 'custom' && (
        <div className='flex flex-wrap items-end gap-3'>
          <div role='group' aria-label={t('Start time')} className='space-y-1'>
            <p className='text-sm'>{t('Start time')}</p>
            <DateTimePicker
              value={startDate}
              onChange={setStartDate}
              placeholder={t('Start time')}
            />
          </div>
          <div role='group' aria-label={t('End time')} className='space-y-1'>
            <p className='text-sm'>{t('End time')}</p>
            <DateTimePicker
              value={endDate}
              onChange={setEndDate}
              placeholder={t('End time')}
            />
          </div>
          <Button
            disabled={!valid || query.isFetching}
            onClick={() => setRange({ start: customStart, end: customEnd })}
          >
            {t('Apply time range')}
          </Button>
          {!valid && (
            <p role='alert' className='text-destructive text-sm'>
              {t('Select an end time after the start time.')}
            </p>
          )}
        </div>
      )}
      <p className='text-muted-foreground text-sm'>
        {t(
          'Beijing time (UTC+8). Account usage is aggregated by hour; custom ranges expand to whole hours.'
        )}
      </p>
      <div className='flex flex-wrap items-center justify-between gap-2'>
        <p className='text-sm'>
          {dateFormat.format(new Date((stats?.start ?? range.start) * 1000))} —{' '}
          {dateFormat.format(new Date((stats?.end ?? range.end) * 1000))}
        </p>
        <Button
          variant='outline'
          size='sm'
          disabled={query.isFetching}
          onClick={() => {
            if (period === 'custom' || period === 'yesterday') {
              void query.refetch()
            } else {
              const next = ratePresetRange(period)
              if (next.start === range.start && next.end === range.end) {
                void query.refetch()
              } else {
                setRange(next)
              }
            }
          }}
        >
          {t('Refresh statistics')}
        </Button>
      </div>
      <p className='text-muted-foreground text-sm'>
        {t(
          'Approximate rate = sum of each account rate × account usage / rated usage. Uses current account rates and hourly consumption totals, including pending usage.'
        )}
      </p>
      {query.isFetching && (
        <LoadingState message={t('Loading rate statistics...')} />
      )}
      {query.isError && (
        <ErrorState
          title={t('Failed to load rate statistics')}
          description={t(
            'No partial result is shown. Narrow the time range or retry.'
          )}
          onRetry={() => void query.refetch()}
        />
      )}
      {stats && !query.isError && (
        <>
          <div className='grid gap-3 sm:grid-cols-3'>
            <div className='rounded-xl border p-4'>
              <p className='text-muted-foreground text-sm'>
                {t('Approximate weighted rate')}
              </p>
              <p className='mt-2 text-2xl font-semibold'>
                {stats.average_rate == null
                  ? '—'
                  : `${rateFormat.format(stats.average_rate)}×`}
              </p>
              <p className='text-muted-foreground text-xs'>
                {t('Based on rated tokens only')}
              </p>
            </div>
            <div className='rounded-xl border p-4'>
              <p className='text-muted-foreground text-sm'>
                {t('Rated usage (M tokens)')}
              </p>
              <p className='mt-2 text-2xl font-semibold'>
                {formatNumber(stats.rated_tokens / 1e6, locale)}
              </p>
              <p className='text-muted-foreground text-xs'>
                {formatNumber(stats.rated_tokens, locale)} tokens
              </p>
            </div>
            <div className='rounded-xl border p-4'>
              <p className='text-muted-foreground text-sm'>
                {t('Total usage (M tokens)')}
              </p>
              <p className='mt-2 text-2xl font-semibold'>
                {formatNumber(stats.tokens / 1e6, locale)}
              </p>
              <p className='text-muted-foreground text-xs'>
                {t('Requests')}: {formatNumber(stats.requests, locale)}
              </p>
            </div>
          </div>
          {stats.average_rate != null && (
            <p className='font-medium'>
              {t('Equivalent to {{rate}}× for {{tokens}} M tokens', {
                rate: rateFormat.format(stats.average_rate),
                tokens: formatNumber(stats.rated_tokens / 1e6, locale),
              })}
            </p>
          )}
          {stats.unknown_tokens > 0 && (
            <Alert>
              <AlertDescription>
                {t(
                  'Accounts without a known rate: {{tokens}} tokens excluded from the average.',
                  {
                    tokens: formatNumber(stats.unknown_tokens, locale),
                  }
                )}
              </AlertDescription>
            </Alert>
          )}
          {!stats.data_export_enabled && (
            <Alert>
              <AlertDescription>
                {t(
                  'Account usage collection is disabled. Showing previously collected totals.'
                )}
              </AlertDescription>
            </Alert>
          )}
          {stats.requests === 0 ? (
            <EmptyState title={t('No consumption in this time range')} />
          ) : (
            <StaticDataTable
              data={stats.accounts}
              getRowKey={(row) => row.channel_id}
              emptyContent={t('No consumption in this time range')}
              columns={[
                {
                  id: 'account',
                  header: t('Account'),
                  cell: (row) => `#${row.channel_id} ${row.name}`,
                },
                {
                  id: 'rate',
                  header: t('Current account rate'),
                  cell: (row) =>
                    row.rate == null ? '—' : `${rateFormat.format(row.rate)}×`,
                },
                {
                  id: 'requests',
                  header: t('Requests'),
                  cell: (row) => formatNumber(row.requests, locale),
                },
                {
                  id: 'tokens',
                  header: t('Usage (M tokens)'),
                  cell: (row) => formatNumber(row.tokens / 1e6, locale),
                },
                {
                  id: 'share',
                  header: t('Share of rated tokens'),
                  cell: (row) =>
                    row.rate == null
                      ? '—'
                      : `${formatNumber(stats.rated_tokens > 0 ? (row.tokens / stats.rated_tokens) * 100 : 0, locale)}%`,
                },
              ]}
            />
          )}
        </>
      )}
    </section>
  )
}
