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
  BellRing,
  Boxes,
  ChevronRight,
  CircleDollarSign,
  Clock3,
  History as HistoryIcon,
  Network,
  RefreshCw,
} from 'lucide-react'
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'

import type { StaticDataTableColumn } from '@/components/data-table'
import { Dialog } from '@/components/dialog'
import { EmptyState } from '@/components/empty-state'
import { LoadingState } from '@/components/loading-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Progress } from '@/components/ui/progress'
import { cn } from '@/lib/utils'

import { Pager, Pick } from '../pools/Fields'
import { usePoolText } from '../pools/labels'
import {
  effectiveRate,
  priority,
  probeId,
  useMonitorData,
  validScore,
  type MonitorSummary,
  type MonitorReplay,
  type ProbeKind,
  type Reading,
} from './monitor-data'
import { Costs, MonitorError, OutcomeText, Probe } from './MonitorDetails'
import {
  MonitorOverview,
  type ScoreBand,
  type StatusFilter,
} from './MonitorOverview'
import { QualityTable } from './QualityTable'
import { useText } from './use-text'

type Selection = 'costs' | { id: string; kind: ProbeKind }

function scopedSnapshot(
  data: MonitorSummary,
  scores: Reading[],
  asOf?: number
): MonitorSummary {
  return {
    ...data,
    as_of: asOf ? new Date(asOf).toISOString() : data.as_of,
    scores,
    channels: new Set(scores.map((s) => s.channel_id)).size,
    combinations: scores.length,
    open_alerts: scores.filter((s) => s.alert || s.mode === 'alert').length,
    in_progress: scores.filter((s) => s.active).length,
  }
}

function scoreBand(score: number | null): ScoreBand {
  if (score == null) return 'unavailable'
  if (score === 0) return 'zero'
  if (score === 1) return 'perfect'
  return 'partial'
}

export default function Monitor(props: {
  group?: Reading[]
  initialUpstream?: number
  groupAsOf?: number
  refreshGroup?: () => void
  userId: number
  replay?: MonitorReplay
}) {
  const { t } = useTranslation()
  const [global, setGlobal] = useState(false)
  const query = useMonitorData<MonitorSummary>(props.userId, '/summary')
  const [reloading, setReloading] = useState(false)
  if (query.isPending || reloading) return <LoadingState />
  if (query.isError) {
    return (
      <MonitorError error={query.error} retry={() => void query.refetch()} />
    )
  }
  let data = query.data
  if (props.group && !global) {
    // Only the gateway directory has both credential revisions and the
    // binding interval. A missing probe must not hide a fault or an alert.
    const scores = [
      ...new Map(
        props.group.map((row) => [
          JSON.stringify([row.channel_id, row.actual_model]),
          row,
        ])
      ).values(),
    ]
    data = scopedSnapshot(data, scores, props.groupAsOf)
  }
  return (
    <>
      {props.group && (
        <div className='mb-3 flex flex-wrap items-center gap-2'>
          <div className='bg-muted inline-flex max-w-full flex-wrap items-stretch gap-1 rounded-xl p-1'>
            <Button
              size='sm'
              className='aria-pressed:bg-card h-auto min-h-7 max-w-full rounded-lg py-1 whitespace-normal aria-pressed:text-teal-700 aria-pressed:shadow-sm dark:aria-pressed:text-teal-300'
              variant='ghost'
              aria-pressed={!global}
              onClick={() => setGlobal(false)}
            >
              {t('Bound accounts in this model')}
            </Button>
            <Button
              size='sm'
              variant='ghost'
              className='aria-pressed:bg-card h-auto min-h-7 max-w-full rounded-lg py-1 whitespace-normal aria-pressed:text-teal-700 aria-pressed:shadow-sm dark:aria-pressed:text-teal-300'
              aria-pressed={global}
              onClick={() => setGlobal(true)}
            >
              {t('All monitored channels')}
            </Button>
          </div>
          <span className='text-muted-foreground text-xs'>
            {t('Monitoring costs cover all channels.')}
          </span>
        </div>
      )}
      <Snapshot
        key={JSON.stringify([global, props.initialUpstream])}
        initialUpstream={!global ? props.initialUpstream : undefined}
        userId={props.userId}
        replay={props.replay}
        data={data}
        busy={query.isFetching}
        refresh={() => {
          props.refreshGroup?.()
          void query.refetch()
        }}
        onRevision={() => {
          // Unmount the stale table, dialog and image until both reads agree.
          props.refreshGroup?.()
          setReloading(true)
          void query.refetch().finally(() => setReloading(false))
        }}
      />
    </>
  )
}

// A score or multiplier may expire between polls, even while the tab is hidden.
function useSnapshotTime(data: MonitorSummary) {
  const [time, setTime] = useState(() => Date.now())
  const asOf = Date.parse(data.as_of)
  const now = data.demo ? asOf : Math.max(asOf, time)
  useEffect(() => {
    if (data.demo) return
    let next = Infinity
    for (const row of data.scores) {
      for (const until of [row.valid_until, row.rate_valid_until]) {
        const expiry = Date.parse(until ?? '')
        if (expiry > now) next = Math.min(next, expiry)
      }
    }
    if (!Number.isFinite(next)) return
    const sync = () => setTime(Date.now())
    const delay = Math.min(60_000, Math.max(0, next - Date.now()))
    const timer = window.setTimeout(sync, delay)
    document.addEventListener('visibilitychange', sync)
    return () => {
      window.clearTimeout(timer)
      document.removeEventListener('visibilitychange', sync)
    }
  }, [data, now])
  return now
}

function Conclusion(props: {
  row: Reading
  score: number | null
  now: number
}) {
  const { t } = useTranslation()
  const { number, clock } = useText()
  const row = props.row
  const score = props.score
  const open = row.alert || row.mode === 'alert'
  const review = row.mode === 'review'
  const watch = row.mode === 'watch' || row.fingerprint === 'alert'
  const clear = !review && !open && !watch && row.pelican === 'pass'
  const legacy = row.policy_version === 'pelican80-fp20-v1'
  const final = row.policy_version === 'pelican-final-v2'
  let missing = t('Missing')
  if (
    row.status === 'stale' ||
    Date.parse(row.valid_until ?? '') <= props.now
  ) {
    missing = t('Expired')
  } else if (row.score != null || !['ok', 'missing'].includes(row.status)) {
    missing = t('Invalid')
  }
  let label = t('Check result')
  if (legacy) label = t('Historical score')
  if (final && score === 1 && row.pelican === 'pass') {
    label = clear ? t('Passed') : t('Score')
  }
  if (final && score === 0) label = t('Pelican anomaly')
  return (
    <div className='flex max-w-60 flex-col items-start gap-1 text-xs! whitespace-normal [&_[data-slot=badge]]:h-auto [&_[data-slot=badge]]:max-w-full [&_[data-slot=badge]]:whitespace-normal'>
      {review && (
        <Badge variant='destructive'>{t('Manual review required')}</Badge>
      )}
      {open && <Badge variant='destructive'>{t('Alert still open')}</Badge>}
      {!review && !open && watch && (
        <Badge variant='warning'>{t('Under observation')}</Badge>
      )}
      {score == null ? (
        <div className='text-muted-foreground'>
          <span>{t('No valid score')}</span> · <span>{missing}</span>
        </div>
      ) : (
        <>
          <div className='flex flex-wrap items-center gap-x-2'>
            <span className='inline-flex items-baseline gap-1'>
              <strong
                className={cn(
                  'text-xl! leading-tight font-semibold! tracking-tight',
                  score === 0 && 'text-rose-700 dark:text-rose-300',
                  score === 1 && clear && 'text-teal-700 dark:text-teal-300'
                )}
              >
                {number(score * 100)}
              </strong>
              <span className='text-muted-foreground'>/ 100</span>
            </span>
            <span
              className={
                score === 0
                  ? 'text-rose-700 dark:text-rose-300'
                  : 'text-muted-foreground'
              }
            >
              {label} · {number(score)}
            </span>
          </div>
          <Progress
            value={score * 100}
            aria-label={`${t('Score')} · ${row.name} · ${row.actual_model}`}
            className={cn(
              'w-full max-w-44 [&_[data-slot=progress-indicator]]:bg-teal-500',
              (score < 1 || !clear) &&
                '[&_[data-slot=progress-indicator]]:bg-amber-500',
              score === 0 && '[&_[data-slot=progress-track]]:bg-rose-500/20'
            )}
          />
          <span className='text-muted-foreground'>
            {t('Valid until')} {clock(Date.parse(row.valid_until ?? ''))}
          </span>
        </>
      )}
      {row.active && (
        <Badge variant='secondary'>{t('Tests in progress')}</Badge>
      )}
      {row.in_monitoring_window === false && (
        <span>{t('Overnight break')}</span>
      )}
    </div>
  )
}

function Snapshot(props: {
  initialUpstream?: number
  userId: number
  replay?: MonitorReplay
  data: MonitorSummary
  busy: boolean
  refresh: () => void
  onRevision: () => void
}) {
  const { t } = useTranslation()
  const { number, clock } = useText()
  const { rate } = usePoolText()
  const data = props.data
  const now = useSnapshotTime(data)
  const [selected, select] = useState<Selection>()
  const [page, setPage] = useState(0)
  const [upstream, setUpstream] = useState(
    props.initialUpstream ? String(props.initialUpstream) : '*'
  )
  const [model, setModel] = useState('*')
  const [filter, setFilter] = useState<StatusFilter>()
  function toggle(next: StatusFilter) {
    setFilter(filter === next ? undefined : next)
    setPage(0)
  }
  function matches(row: Reading) {
    switch (filter) {
      case 'alerts':
        return row.alert || row.mode === 'alert'
      case 'review':
        return row.mode === 'review'
      case 'valid':
        return validScore(row, now) != null
      case 'running':
        return row.active
      case 'attention':
        return priority(row, now) < 4
      case undefined:
        return true
      default:
        return scoreBand(validScore(row, now)) === filter
    }
  }
  const channels = new Map(
    data.scores.map((r) => [String(r.channel_id), r.name])
  )
  const models = new Set(data.scores.map((r) => r.actual_model))
  const scope =
    upstream === '*' && model === '*'
      ? data
      : scopedSnapshot(
          data,
          data.scores.filter(
            (r) =>
              (upstream === '*' || String(r.channel_id) === upstream) &&
              (model === '*' || r.actual_model === model)
          )
        )
  const scores: Record<ScoreBand, number> = {
    perfect: 0,
    partial: 0,
    zero: 0,
    unavailable: 0,
  }
  for (const row of scope.scores) scores[scoreBand(validScore(row, now))]++
  const visible = scope.scores
    .filter(matches)
    .sort((a, b) => priority(a, now) - priority(b, now))
  const lastPage = Math.max(0, Math.ceil(visible.length / 12) - 1)
  function clearFilters() {
    setModel('*')
    setUpstream('*')
    setFilter(undefined)
    setPage(0)
  }
  const currentPage = Math.min(page, lastPage)
  const costs = t('Today’s monitoring costs')
  const labels = { fingerprint: t('Fingerprint'), pelican: t('Pelican') }
  function testColumn(kind: ProbeKind): StaticDataTableColumn<Reading> {
    return {
      id: kind,
      header: labels[kind],
      cell: (row) => {
        const id = probeId(row, kind)
        const time = kind === 'pelican' ? row.pelican_at : row.fingerprint_at
        const next =
          kind === 'pelican' ? row.next_pelican_at : row.next_fingerprint_at
        return (
          <div className='space-y-1 text-xs!'>
            <Button
              size='xs'
              variant='outline'
              className={cn(
                'max-w-full rounded-full disabled:opacity-100',
                row[kind] === 'pass' &&
                  'border-teal-500/25 bg-teal-500/10 dark:bg-teal-500/10',
                row[kind] === 'alert' &&
                  'border-rose-500/25 bg-rose-500/10 dark:bg-rose-500/10'
              )}
              disabled={data.demo || !id}
              onClick={() => {
                if (id) select({ id, kind })
              }}
            >
              <span className='sr-only'>
                {labels[kind]} · {row.name} · {row.actual_model} ·{' '}
              </span>
              <OutcomeText value={row[kind]} detailed />
              {id && !data.demo && (
                <ChevronRight aria-hidden className='size-3' />
              )}
            </Button>
            <div>{clock(Date.parse(time ?? ''))}</div>
            <div className='text-muted-foreground' data-table-text='secondary'>
              {t('Next check')} ·{' '}
              <span className='inline-block'>
                {clock(Date.parse(next ?? ''))}
              </span>
            </div>
          </div>
        )
      },
    }
  }
  const columns: StaticDataTableColumn<Reading>[] = [
    {
      id: 'upstream',
      header: t('Upstream and actual model'),
      cell: (row) => (
        <div className='max-w-56 space-y-1 wrap-anywhere whitespace-normal'>
          <span className='text-muted-foreground text-xs!'>
            #{row.channel_id}
          </span>
          <strong className='block text-sm! font-semibold!'>{row.name}</strong>
          <div className='text-muted-foreground text-xs!'>
            {row.actual_model}
          </div>
        </div>
      ),
    },
    {
      id: 'result',
      header: `${t('Score')} / ${t('Raw score')}`,
      cell: (row) => (
        <Conclusion row={row} score={validScore(row, now)} now={now} />
      ),
    },
    testColumn('fingerprint'),
    testColumn('pelican'),
    {
      id: 'rate',
      header: t('Effective key multiplier'),
      cell: (row) => {
        const current = effectiveRate(row, now)
        const change = row.rate_change
        const dual = probeId(row, 'pelican')
        return (
          <div className='space-y-1'>
            <div className='font-semibold!'>
              {current == null ? t('Unknown') : rate(current)}
            </div>
            {row.independent_rate_channel != null && (
              <div className='text-muted-foreground text-xs!'>
                {t('Independent pricing')} · V7 #{row.independent_rate_channel}
              </div>
            )}
            {change && (
              <div className='text-muted-foreground text-xs!'>
                {rate(change.from)} → {rate(change.to)}
                <div>{clock(Date.parse(change.observed_at))}</div>
              </div>
            )}
            {props.replay && !data.demo && (
              <Button
                size='xs'
                variant='link'
                className='h-auto max-w-full gap-1 px-0 text-start whitespace-normal text-teal-700 dark:text-teal-300'
                disabled={
                  !dual || !props.replay.models.includes(row.actual_model)
                }
                onClick={() => {
                  if (dual) props.replay?.jump(row.actual_model, dual)
                }}
              >
                <HistoryIcon aria-hidden='true' className='size-3.5' />
                {t('Replay this round')}
                <span className='sr-only'>
                  {' '}
                  · {row.name} · {row.actual_model}
                </span>
              </Button>
            )}
          </div>
        )
      },
    },
  ]
  const active =
    selected &&
    selected !== 'costs' &&
    data.scores.find((row) => probeId(row, selected.kind) === selected.id)
  return (
    <div className='@container min-w-0 space-y-3 py-1 tabular-nums'>
      <div className='flex flex-wrap items-center gap-x-4 gap-y-2 text-xs'>
        <span className='inline-flex items-center gap-1.5'>
          <Network
            aria-hidden
            className='size-4 text-teal-700 dark:text-teal-300'
          />
          {t('Channels')} <strong>{number(data.channels)}</strong>
        </span>
        <span className='inline-flex items-center gap-1.5'>
          <Boxes
            aria-hidden
            className='size-4 text-sky-700 dark:text-sky-300'
          />
          {t('Models')} <strong>{number(models.size)}</strong>
        </span>
        {data.demo && <Badge variant='warning'>{t('Offline demo')}</Badge>}
        {data.in_monitoring_window === false && (
          <Badge>{t('Overnight break')}</Badge>
        )}
        <span className='text-muted-foreground me-auto inline-flex items-center gap-1.5'>
          <Clock3 aria-hidden className='size-3.5 shrink-0' />
          {t('As of')} {clock(Date.parse(data.as_of))} · {t('Beijing time')}
        </span>
        <div className='flex max-w-full flex-wrap items-center gap-2'>
          <Button
            variant='outline'
            size='sm'
            className='h-auto min-h-7 max-w-full py-1 whitespace-normal'
            disabled={data.demo}
            onClick={() => select('costs')}
          >
            <CircleDollarSign aria-hidden='true' /> {costs}
          </Button>
          <Button
            variant='outline'
            size='sm'
            disabled={props.busy}
            onClick={props.refresh}
          >
            <RefreshCw
              aria-hidden='true'
              className={props.busy ? 'animate-spin' : undefined}
            />{' '}
            {t('Refresh')}
          </Button>
        </div>
      </div>
      <p className='text-muted-foreground text-xs'>
        {t('Beijing time')} 09:00–02:00 ·{' '}
        {t(
          'Fingerprints every 10 min, Pelican every 30 min. Fingerprints alone cannot identify the model.'
        )}
      </p>
      <div className='grid min-w-0 grid-cols-2 items-center gap-2 @2xl:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto_auto]'>
        <Pick
          compact
          label={t('Upstream')}
          value={upstream}
          onChange={(v) => {
            setUpstream(v)
            setPage(0)
          }}
          items={[
            { value: '*', label: t('All upstreams') },
            ...Array.from(channels, ([value, name]) => ({
              value,
              label: `${name} · #${value}`,
            })),
          ]}
        />
        <Pick
          compact
          label={t('Actual Model')}
          value={model}
          onChange={(v) => {
            setModel(v)
            setPage(0)
          }}
          items={[
            { value: '*', label: t('All models') },
            ...Array.from(models, (value) => ({ value, label: value })),
          ]}
        />
        <Button
          variant={filter === 'attention' ? 'default' : 'outline'}
          className='h-auto min-h-8 min-w-0 py-1 text-xs wrap-anywhere whitespace-normal sm:text-sm'
          aria-pressed={filter === 'attention'}
          onClick={() => toggle('attention')}
        >
          <BellRing aria-hidden='true' />
          {t('Needs attention')}
        </Button>
        <Button
          variant='ghost'
          className='h-auto min-h-8 min-w-0 py-1 text-xs wrap-anywhere whitespace-normal sm:text-sm'
          disabled={!filter && upstream === '*' && model === '*'}
          onClick={clearFilters}
        >
          {t('Clear filters')}
        </Button>
      </div>
      <MonitorOverview
        scores={scores}
        review={scope.scores.filter((row) => row.mode === 'review').length}
        alerts={scope.open_alerts}
        running={scope.in_progress}
        filter={filter}
        toggle={toggle}
      />
      <div className='bg-card [&_thead]:bg-muted/60 rounded-md shadow-xs'>
        <QualityTable
          layout='monitor'
          columns={columns}
          data={visible.slice(currentPage * 12, (currentPage + 1) * 12)}
          getRowKey={(row) => `${row.channel_id}:${row.actual_model}`}
          emptyContent={
            <EmptyState
              title={data.scores.length ? t('No matches') : undefined}
              className='min-h-24'
            />
          }
        />
      </div>
      <Pager
        page={currentPage}
        size={12}
        total={visible.length}
        onChange={setPage}
      />
      {!data.demo && selected && (selected === 'costs' || active) && (
        <Dialog
          open
          onOpenChange={(open) => {
            if (!open) select(undefined)
          }}
          title={selected === 'costs' ? costs : labels[selected.kind]}
          description={active && `${active.name} · ${active.actual_model}`}
          descriptionClassName='break-all'
        >
          {selected === 'costs' ? (
            <Costs userId={props.userId} />
          ) : (
            <Probe
              userId={props.userId}
              id={selected.id}
              kind={selected.kind}
              onRevision={props.onRevision}
            />
          )}
        </Dialog>
      )}
    </div>
  )
}
