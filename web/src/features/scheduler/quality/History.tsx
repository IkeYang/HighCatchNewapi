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
import { Download, RefreshCw, Search } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { downloadCsv } from '@/lib/csv'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { preview } from '../pools/api'
import { Pick } from '../pools/Fields'
import type { PoolId } from '../pools/types'
import { HistoryStats } from './HistoryStats'
import { replayCsv } from './replay-csv'
import { label, locatePlan, windowOf } from './series'
import { displayTime, parseTime } from './time-range'
import { Timeline } from './Timeline'
import type {
  Policy,
  Range,
  Snapshot,
  TrialRules,
  PlanReference,
} from './types'
import { useReplay } from './use-replay'
import { useText } from './use-text'

type Props = {
  compare?: (
    snapshot: Snapshot,
    focus: string,
    ready: boolean
  ) => React.ReactNode
  gateway?: boolean
  profile?: string
  constraints?: TrialRules
  locateProbe?: string
  locatePlan?: PlanReference
  onPlan?: (plan: PlanReference) => void
  dataset: string
  chooseDataset: (value: string) => void
  hasArchive: boolean
  archiveRange?: [number, number]
  lab?: boolean
  lockDataset: boolean
  path: string
  model: string
  pool: PoolId
  modelNumber: number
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
  const { clock, describe } = useText(zone)
  const [hours, setHours] = useState(props.locatePlan ? 'custom' : '24')
  const [changedRange, setChangedRange] = useState(false)
  const jumpTarget = useRef<HTMLDivElement>(null)
  const probe =
    !changedRange && props.dataset === 'dmit_v2' ? props.locateProbe : undefined
  const linked =
    !changedRange && props.dataset === 'dmit_v2' ? props.locatePlan : undefined
  const [dates, setDates] = useState(() =>
    linked
      ? windowOf(2, Math.min(Date.now(), linked.at + 3600000))
      : windowOf(24)
  )
  const [startText, setStart] = useState(() => displayTime(dates.from, zone))
  const [endText, setEnd] = useState(() => displayTime(dates.to, zone))
  const source = props.dataset
  const archive = source === 'archive' && props.archiveRange
  const period = archive
    ? {
        from: new Date(archive[0]).toISOString(),
        to: new Date(archive[1]).toISOString(),
      }
    : dates
  const [scenario, setScenario] = useState(8)
  const [query, setQuery] = useState('')
  const [choice, setChoice] = useState<{ model: string; id: string }>()
  const [previous, setPrevious] = useState<{ model: string; valid: number }>()
  const synthetic = source === 'synthetic'
  const body: Range = {
    locate_probe: probe,
    model: props.model,
    ...period,
    archive: archive ? true : undefined,
    synthetic,
    monitor_cohort:
      source === 'monitor' || source === 'lab_estimate' || undefined,
    estimate: source === 'estimate' || source === 'lab_estimate',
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
  const {
    busy,
    result,
    error,
    current: policyMatches,
  } = useReplay(
    props.path,
    data,
    props.policy,
    valid,
    props.flush,
    props.profile,
    props.constraints
  )
  const fromMonitor = !!probe && choice?.model !== props.model
  const byChannel =
    accounts.find((a) => a.channel_id === props.channel && !a.historical) ??
    accounts.find((a) => a.channel_id === props.channel)
  // Never substitute today's channel identity when a credential has changed.
  // Match a lane that was part of this exact recorded plan.
  const matched = linked && result ? locatePlan(result.rows, linked) : undefined
  const linkedRow =
    matched != null && matched >= 0 ? result?.rows[matched] : undefined
  const linkedChannel =
    linked &&
    linkedRow &&
    accounts.find(
      (a) =>
        a.channel_id === props.channel &&
        (linkedRow.plan_id === linked.id
          ? linkedRow.lanes.some((l) => l.id === a.id && l.planned != null)
          : linkedRow.overlap?.some(
              (part) =>
                part.id === a.id &&
                part.plan_id === linked.id &&
                part.first_ms <= linked.at &&
                part.last_ms >= linked.at
            ))
    )
  let preferred = linked ? linkedChannel?.id : byChannel?.id
  if (fromMonitor) preferred = data?.location?.id
  if (choice?.model === props.model) preferred = choice.id
  const current = accounts.find((a) => a.id === preferred)
  const focus = current?.id ?? ''
  const display = current ? label(current) : ''
  const unverified = fromMonitor && data && (!current || !data.location)
  const targetId = fromMonitor || (linked && result) ? data?.data_id : undefined
  useEffect(() => {
    if (targetId) {
      jumpTarget.current?.focus({ preventScroll: true })
      jumpTarget.current?.scrollIntoView?.({ block: 'start' })
    }
  }, [targetId])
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
  const custom = hours === 'custom' && !synthetic && !archive
  const start = custom ? parseTime(startText, zone) : undefined
  const end = custom ? parseTime(endText, zone) : undefined
  const validDates =
    start &&
    end &&
    end > start &&
    end.getTime() - start.getTime() <= 7 * 86400000
  const gaps = [...new Set([...(data?.gaps ?? []), ...(result?.gaps ?? [])])]
  function refresh() {
    setPrevious(data ? { model: props.model, valid: data.valid } : undefined)
    if (synthetic || archive) void request.refetch()
    else if (custom && start && end) {
      if (linked) setChangedRange(true)
      const next = { from: start.toISOString(), to: end.toISOString() }
      if (next.from === dates.from && next.to === dates.to) {
        void request.refetch()
      } else setDates(next)
    } else setDates(windowOf(Number(hours)))
  }
  return (
    <div className='@container/history min-w-0 space-y-4'>
      <section className='bg-card min-w-0 space-y-3 rounded-2xl border p-3 shadow-xs @lg/history:p-4'>
        <div className='grid min-w-0 grid-cols-2 items-end gap-x-3 gap-y-2 @lg/history:grid-cols-3 @min-[55rem]/history:grid-cols-[1.3fr_1fr_1.15fr_1fr_1.35fr_0.85fr]'>
          <Pick
            label={t('Data source')}
            value={source}
            disabled={props.lockDataset}
            items={[
              'dmit_v2',
              'estimate',
              ...(props.gateway ? ['monitor', 'lab_estimate'] : []),
              ...(props.hasArchive ? ['archive'] : []),
              'synthetic',
            ].map((value) => ({
              value,
              label:
                props.lab && value === 'estimate'
                  ? describe('lab_estimate')
                  : describe(value),
            }))}
            onChange={(value) => {
              props.chooseDataset(value)
              setChoice(undefined)
              setPrevious(undefined)
              setQuery('')
            }}
          />
          {archive && (
            <div className='text-muted-foreground text-xs leading-6'>
              {t('Observed coverage')}
              <div className='text-foreground'>
                {clock(archive[0])} – {clock(archive[1] - 1)}
              </div>
            </div>
          )}
          {synthetic && (
            <Pick
              label={t('Scenario')}
              value={String(scenario)}
              onChange={(v) => setScenario(Number(v))}
              items={scenarios.map((name, i) => ({
                value: String(i),
                label: name,
              }))}
            />
          )}
          {!synthetic && !archive && (
            <Pick
              label={t('Time range')}
              value={hours}
              onChange={(value) => {
                setHours(value)
                setChangedRange(true)
                setPrevious(undefined)
                if (value !== 'custom') setDates(windowOf(Number(value)))
                else {
                  setStart(displayTime(dates.from, zone))
                  setEnd(displayTime(dates.to, zone))
                }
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
            onChange={(v) => {
              if (start) setStart(displayTime(start.toISOString(), v))
              if (end) setEnd(displayTime(end.toISOString(), v))
              setZone(v)
            }}
            items={[
              ...new Set([
                'Asia/Shanghai',
                'UTC',
                local,
                'America/Los_Angeles',
              ]),
            ].map((z) => ({ value: z, label: z }))}
          />
          <div className='relative min-w-0'>
            <Search
              aria-hidden
              className='text-muted-foreground pointer-events-none absolute start-2 top-1/2 size-3.5 -translate-y-1/2'
            />
            <Input
              className='ps-7'
              type='search'
              aria-label={t('Search accounts')}
              value={query}
              placeholder={t('Search accounts')}
              onChange={(e) => setQuery(e.currentTarget.value)}
            />
          </div>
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
            className='h-auto min-h-8 min-w-0 whitespace-normal text-teal-800 dark:text-teal-300'
            disabled={request.isFetching || (custom && !validDates)}
            onClick={refresh}
          >
            <RefreshCw
              aria-hidden='true'
              className={request.isFetching ? 'animate-spin' : undefined}
            />
            {t('Refresh history')}
          </Button>
        </div>
        {custom && (
          <div className='grid min-w-0 gap-3 text-xs sm:grid-cols-2'>
            <label className='min-w-0 space-y-1'>
              {t('Start')} · {zone}
              <Input
                type='datetime-local'
                step='1'
                aria-label={t('Start')}
                value={startText}
                onChange={(e) => setStart(e.currentTarget.value)}
              />
            </label>
            <label className='min-w-0 space-y-1'>
              {t('End')} · {zone}
              <Input
                type='datetime-local'
                step='1'
                aria-label={t('End')}
                value={endText}
                onChange={(e) => setEnd(e.currentTarget.value)}
              />
            </label>
            {!validDates && (
              <p role='alert'>
                {t('Choose a valid interval of up to seven days.')}
              </p>
            )}
          </div>
        )}
        {data && (
          <HistoryStats
            data={data}
            zone={zone}
            gaps={gaps}
            digest={result?.digest}
            actions={
              (props.lab || props.gateway) &&
              result &&
              result.rows.length > 0 && (
                <Button
                  variant='outline'
                  size='sm'
                  disabled={
                    !policyMatches ||
                    !valid ||
                    busy ||
                    !!error ||
                    request.isFetching ||
                    request.isError
                  }
                  onClick={() => {
                    const lines = replayCsv(
                      data,
                      result,
                      props.policy,
                      props.pool,
                      props.modelNumber,
                      props.profile,
                      props.constraints
                    )
                    if (lines.length > 1) {
                      downloadCsv(
                        `quality-${props.pool}-M${props.modelNumber}-${data.source}-${data.synced_ms || data.from_ms}.csv`,
                        lines
                      )
                    }
                  }}
                >
                  <Download aria-hidden='true' /> {t('Export redacted CSV')}
                </Button>
              )
            }
            change={
              previous?.model === props.model && !request.isFetching
                ? data.valid - previous.valid
                : undefined
            }
          />
        )}
        {data &&
          props.compare?.(
            data,
            focus,
            !!result && valid && !busy && !request.isFetching && policyMatches
          )}
        {data && data.version !== props.version && (
          <p role='alert'>
            {t(
              'Configuration changed or the preview expired. Reload and compare before retrying.'
            )}
          </p>
        )}
      </section>
      {fromMonitor && data && (
        <div
          tabIndex={-1}
          ref={jumpTarget}
          role='status'
          className='bg-card flex min-w-0 scroll-mt-36 flex-wrap items-center justify-between gap-2 rounded-lg border px-4 py-2 text-sm focus-visible:ring-2'
        >
          {unverified ? (
            <span className='text-amber-800 dark:text-amber-300'>
              {t(
                'This round is not yet synced or could not be verified. Refresh history to retry.'
              )}
            </span>
          ) : (
            <span className='break-all text-teal-800 dark:text-teal-300'>
              {t('Located Pelican round')} · {display} ·{' '}
              {clock(data.location?.at)}
            </span>
          )}
          <Button
            size='sm'
            variant='outline'
            onClick={() => setChoice({ model: props.model, id: '' })}
          >
            {t('View all accounts')}
          </Button>
        </div>
      )}
      {linked && result && (
        <div
          tabIndex={-1}
          ref={jumpTarget}
          role='status'
          className='bg-card flex flex-wrap items-center gap-2 rounded-xl border p-3 text-sm'
        >
          <span className='font-mono'>PlanID {linked.id.slice(0, 12)}</span>
          {linkedRow ? (
            <span>
              {linkedRow.plan_id === linked.id
                ? t('Located published plan')
                : t('Placements under earlier plans')}{' '}
              · {clock(linkedRow.at)}
            </span>
          ) : (
            <span className='text-amber-800 dark:text-amber-300'>
              {t(
                'This plan is outside the verified history. No other plan was substituted.'
              )}
            </span>
          )}
          {linkedRow && props.channel && !linkedChannel && (
            <span>{t('Historical mapping unavailable')}</span>
          )}
          <Button
            variant='outline'
            size='sm'
            onClick={() => {
              setChangedRange(true)
              setChoice({ model: props.model, id: '' })
            }}
          >
            {t('Clear filters')}
          </Button>
        </div>
      )}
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
        (busy ||
          request.isFetching ||
          request.isError ||
          !valid ||
          !!error) && (
          <Badge variant='warning' role='status'>
            {t('Showing the previous result')}
          </Badge>
        )}
      {!unverified &&
        (!linked || !!linkedRow) &&
        (result?.rows?.length && data ? (
          <Timeline
            key={data.data_id}
            data={data}
            result={result}
            zone={zone}
            focus={focus}
            initialIndex={matched}
            onPlan={props.dataset === 'dmit_v2' ? props.onPlan : undefined}
            onHighlight={(id) => setChoice({ model: props.model, id })}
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
        ))}
    </div>
  )
}
