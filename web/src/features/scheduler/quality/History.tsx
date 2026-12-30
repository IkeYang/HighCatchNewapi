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
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { DateTimePicker } from '@/components/datetime-picker'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { preview } from '../pools/api'
import { Pick } from '../pools/Fields'
import { label, windowOf } from './series'
import { Timeline } from './Timeline'
import type { Policy, Range, Snapshot } from './types'
import { useReplay } from './use-replay'
import { useText } from './use-text'

type Props = {
  path: string
  model: string
  channel?: number
  userId: number
  version: number
  valid: boolean
  policy: Policy
  flush: number
  onFocus: (label: string) => void
  onSource: (source: string) => void
}

export function History(props: Props) {
  const { t } = useTranslation()
  const [zone, setZone] = useState('Asia/Shanghai')
  const { number, clock, describe } = useText(zone)
  const [hours, setHours] = useState('24')
  const [dates, setDates] = useState(() => windowOf(24))
  const [start, setStart] = useState<Date | undefined>(
    () => new Date(dates.from)
  )
  const [end, setEnd] = useState<Date | undefined>(() => new Date(dates.to))
  const [source, setSource] = useState('dmit_v2')
  const [scenario, setScenario] = useState(8)
  const [query, setQuery] = useState('')
  const [choice, setChoice] = useState<{ model: string; id: string }>()
  const [previous, setPrevious] = useState<{ model: string; valid: number }>()
  const synthetic = source === 'synthetic'
  const body: Range = {
    model: props.model,
    ...dates,
    synthetic,
    estimate: source === 'estimate',
    scenario: synthetic ? scenario : undefined,
  }
  const request = useQuery({
    queryKey: [
      'scheduler',
      props.userId,
      'v7',
      props.path,
      'history',
      props.version,
      body,
    ],
    queryFn: ({ signal }) =>
      preview<Snapshot>(`${props.path}/history`, body, signal),
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    staleTime: Infinity,
    retry: false,
    gcTime: 0,
    meta: { errorToast: false },
  })
  const data = request.data
  const accounts = data?.accounts ?? []
  const valid = props.valid && props.version === data?.version
  const { busy, result, error } = useReplay(
    props.path,
    data,
    props.policy,
    valid,
    props.flush
  )
  const preferred =
    choice?.model === props.model
      ? choice.id
      : (
          accounts.find(
            (a) => a.channel_id === props.channel && !a.historical
          ) ?? accounts.find((a) => a.channel_id === props.channel)
        )?.id
  const current = accounts.find((a) => a.id === preferred)
  const focus = current?.id ?? ''
  const display = current ? label(current) : ''
  const notify = props.onFocus
  const setOrigin = props.onSource
  const origin = data?.source ?? source
  useEffect(() => setOrigin(origin), [setOrigin, origin])
  useEffect(() => notify(display), [notify, display])
  const options = accounts.filter(
    (a) =>
      a.id === focus ||
      label(a).toLowerCase().includes(query.trim().toLowerCase())
  )
  const scenarios = [
    t('Small decline'),
    t('Repeated decline'),
    t('Two zeros then recovery'),
    t('One low score'),
    t('Five zeros'),
    t('Relapse during recovery'),
    t('Persistent slight decline'),
    t('Persistent low scores'),
    t('Fingerprint warning and Pelican retests'),
  ]
  const local = Intl.DateTimeFormat().resolvedOptions().timeZone
  const custom = hours === 'custom' && !synthetic
  const validDates =
    start &&
    end &&
    end > start &&
    end.getTime() - start.getTime() <= 7 * 86400000
  const gaps = [...new Set([...(data?.gaps ?? []), ...(result?.gaps ?? [])])]
  function refresh() {
    setPrevious(data ? { model: props.model, valid: data.valid } : undefined)
    if (synthetic) void request.refetch()
    else if (custom && start && end) {
      const next = { from: start.toISOString(), to: end.toISOString() }
      if (next.from === dates.from && next.to === dates.to) {
        void request.refetch()
      } else setDates(next)
    } else setDates(windowOf(Number(hours)))
  }
  return (
    <div className='space-y-3'>
      <section className='bg-card min-w-0 space-y-3 rounded-xl border p-4'>
        <div className='grid min-w-0 grid-cols-1 items-end gap-3 sm:grid-cols-2 lg:grid-cols-3'>
          <Pick
            label={t('Data source')}
            value={source}
            items={['dmit_v2', 'estimate', 'synthetic'].map((value) => ({
              value,
              label: describe(value),
            }))}
            onChange={(value) => {
              setSource(value)
              setChoice(undefined)
              setPrevious(undefined)
              setQuery('')
            }}
          />
          {synthetic ? (
            <Pick
              label={t('Scenario')}
              value={String(scenario)}
              onChange={(v) => setScenario(Number(v))}
              items={scenarios.map((name, i) => ({
                value: String(i),
                label: name,
              }))}
            />
          ) : (
            <Pick
              label={t('Time range')}
              value={hours}
              onChange={(value) => {
                setHours(value)
                setPrevious(undefined)
                if (value !== 'custom') setDates(windowOf(Number(value)))
              }}
              items={[
                { value: '6', label: t('Last 6 hours') },
                { value: '24', label: t('Last 24 hours') },
                { value: '72', label: t('Last 3 days') },
                { value: '168', label: t('Last 7 days') },
                { value: 'custom', label: t('Custom') },
              ]}
            />
          )}
          <Pick
            label={t('Display time zone')}
            value={zone}
            onChange={setZone}
            items={[
              ...new Set([
                'Asia/Shanghai',
                'UTC',
                local,
                'America/Los_Angeles',
              ]),
            ].map((z) => ({ value: z, label: z }))}
          />
          <Input
            type='search'
            aria-label={t('Search accounts')}
            value={query}
            placeholder={t('Search accounts')}
            onChange={(e) => setQuery(e.currentTarget.value)}
          />
          <Pick
            label={t('Account and actual model')}
            value={focus || 'all'}
            items={[
              { value: 'all', label: t('All accounts') },
              ...options.map((a) => ({
                value: a.id,
                label: label(a) + (a.historical ? ' · ' + t('Historical') : ''),
              })),
            ]}
            onChange={(v) =>
              setChoice({ model: props.model, id: v === 'all' ? '' : v })
            }
          />
          <Button
            variant='outline'
            disabled={request.isFetching || (custom && !validDates)}
            onClick={refresh}
          >
            {t('Refresh history')}
          </Button>
        </div>
        {custom && (
          <div className='flex flex-wrap gap-3 text-xs'>
            <div>
              {t('Start')} · {local}
              <DateTimePicker value={start} onChange={setStart} />
            </div>
            <div>
              {t('End')} · {local}
              <DateTimePicker value={end} onChange={setEnd} />
            </div>
            {!validDates && (
              <p role='alert'>
                {t('Choose a valid interval of up to seven days.')}
              </p>
            )}
          </div>
        )}
        {data && (
          <div className='text-muted-foreground space-y-1 text-xs leading-relaxed'>
            <div className='flex flex-wrap items-center gap-2'>
              <Badge
                variant={
                  synthetic || data.source !== 'dmit_v2'
                    ? 'warning'
                    : 'secondary'
                }
              >
                {describe(data.source)}
              </Badge>
              <span>
                [{clock(data.from_ms)}, {clock(data.to_ms)}) · {zone}
              </span>
              <span>
                {t('Observed coverage')} {clock(data.first_ms)} –{' '}
                {clock(data.last_ms)}
              </span>
              <span>
                {t('Synced through')} {clock(data.synced_ms)}
              </span>
              <span title={data.data_id}>
                #{data.data_id.slice(0, 10)} · v{data.version}
              </span>
              {result && (
                <span title={result.digest}>
                  {t('Digest')} {result.digest.slice(0, 10)}
                </span>
              )}
            </div>
            <div>
              {data.dual_cadence && (
                <>
                  {t('Fingerprint')} {number(data.fingerprints ?? 0)} ·{' '}
                  {t('Pelican')} ·{' '}
                </>
              )}
              {t('Valid')} {number(data.valid)} · {t('Expired')}{' '}
              {number(data.expired)} · {t('Unknown')} {number(data.unknown)} ·{' '}
              {t('Unmapped')} {number(data.unmapped)} · {t('Duplicates')}{' '}
              {number(data.duplicates)}
              {previous?.model === props.model && !request.isFetching && (
                <span>
                  {' '}
                  · {t('Net change')} {number(data.valid - previous.valid)}
                </span>
              )}
            </div>
            {data.dual_cadence && (
              <p>
                {t(
                  'Fingerprints every 10 min, Pelican every 30 min. Fingerprints alone cannot identify the model.'
                )}{' '}
                {t(
                  'Only distinct valid Pelican results count. Retests use their recorded times.'
                )}{' '}
                {t(
                  'This replay simulates weight changes. Production schedules and routing stay unchanged.'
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
            {gaps.length > 0 && (
              <p className='text-foreground'>
                {gaps.map(describe).join(' · ')}
              </p>
            )}
            {data.version !== props.version && (
              <p role='alert'>
                {t(
                  'Configuration changed or the preview expired. Reload and compare before retrying.'
                )}
              </p>
            )}
          </div>
        )}
      </section>
      {request.isError && (
        <ErrorState
          title={getServerErrorMessage(
            request.error,
            t('Failed to load scheduler')
          )}
          onRetry={refresh}
        />
      )}
      {!!error && (
        <p role='alert'>
          {getServerErrorMessage(error, t('Operation failed'))}
        </p>
      )}
      {!result && (busy || request.isPending) && (
        <LoadingState message={t('Loading scheduler...')} />
      )}
      {result &&
        (busy || request.isFetching || request.isError || !valid || !!error) && (
          <Badge variant='warning' role='status'>
            {t('Showing the previous result')}
          </Badge>
        )}
      {result?.rows?.length && data ? (
        <Timeline
          key={data.data_id}
          data={data}
          result={result}
          zone={zone}
          focus={focus}
          example={synthetic && scenario === 2}
        />
      ) : (
        data &&
        !busy &&
        !error && (
          <EmptyState
            className='min-h-40'
            title={t('No probe history available')}
            description={t('No synthetic data was substituted.')}
          />
        )
      )}
    </div>
  )
}
