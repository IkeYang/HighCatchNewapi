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
  Activity,
  BellRing,
  Boxes,
  CircleCheckBig,
  CircleDollarSign,
  ListFilter,
  History as HistoryIcon,
  Network,
  RefreshCw,
  ScanEye,
} from 'lucide-react'
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'

import type { StaticDataTableColumn } from '@/components/data-table'
import { Dialog } from '@/components/dialog'
import { EmptyState } from '@/components/empty-state'
import { LoadingState } from '@/components/loading-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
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
import { QualityTable } from './QualityTable'
import { useText } from './use-text'

type StatusFilter = 'valid' | 'alerts' | 'review' | 'running' | 'attention'

type Selection = 'costs' | { id: string; kind: ProbeKind }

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
    data = {
      ...data,
      as_of: props.groupAsOf
        ? new Date(props.groupAsOf).toISOString()
        : data.as_of,
      scores,
      channels: new Set(scores.map((s) => s.channel_id)).size,
      combinations: scores.length,
      open_alerts: scores.filter((s) => s.alert || s.mode === 'alert').length,
      in_progress: scores.filter((s) => s.active).length,
    }
  }
  return (
    <>
      {props.group && (
        <div className='mb-3 flex flex-wrap items-center gap-2'>
          <Button
            size='sm'
            variant={global ? 'outline' : 'default'}
            aria-pressed={!global}
            onClick={() => setGlobal(false)}
          >
            {t('Bound accounts in this model')}
          </Button>
          <Button
            size='sm'
            variant={global ? 'default' : 'outline'}
            aria-pressed={global}
            onClick={() => setGlobal(true)}
          >
            {t('All monitored channels')}
          </Button>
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
  const { number } = useText()
  const row = props.row
  const score = props.score
  const open = row.alert || row.mode === 'alert'
  const review = row.mode === 'review'
  const watch = row.mode === 'watch' || row.fingerprint === 'alert'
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
    label = review || open || watch ? t('Score') : t('Passed')
  }
  if (final && score === 0) label = t('Pelican anomaly')
  return (
    <div className='flex flex-col items-start gap-1'>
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
        <span className={score === 0 ? 'text-destructive font-medium' : ''}>
          {label} · {number(score)}
        </span>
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
      default:
        return true
    }
  }
  const channels = new Map(
    data.scores.map((r) => [String(r.channel_id), r.name])
  )
  const models = new Set(data.scores.map((r) => r.actual_model))
  const visible = data.scores
    .filter(
      (r) =>
        (upstream === '*' || String(r.channel_id) === upstream) &&
        (model === '*' || r.actual_model === model) &&
        matches(r)
    )
    .sort((a, b) => priority(a, now) - priority(b, now))
  const lastPage = Math.max(0, Math.ceil(visible.length / 12) - 1)
  function clearFilters() {
    setModel('*')
    setUpstream('*')
    setFilter(undefined)
    setPage(0)
  }
  const currentPage = Math.min(page, lastPage)
  const valid = data.scores.filter((row) => validScore(row, now) != null).length
  const costs = t('Today’s monitoring costs')
  const labels = { fingerprint: t('Fingerprint'), pelican: t('Pelican') }
  const reviews = data.scores.filter((r) => r.mode === 'review').length
  const stats = [
    {
      label: t('All monitored channels'),
      value: number(data.channels),
      icon: Network,
      color: 'text-primary',
    },
    {
      label: t('Models'),
      value: number(models.size),
      icon: Boxes,
      color: 'text-primary',
    },
    {
      label: t('Valid combinations'),
      value: `${number(valid)} / ${number(data.combinations)}`,
      icon: CircleCheckBig,
      color: valid
        ? 'text-teal-700 dark:text-teal-400'
        : 'text-muted-foreground',
      key: 'valid',
    },
    {
      label: t('Open alerts'),
      value: number(data.open_alerts),
      icon: BellRing,
      color: data.open_alerts ? 'text-destructive' : 'text-muted-foreground',
      key: 'alerts',
    },
    {
      label: t('Pending reviews'),
      value: number(reviews),
      icon: ScanEye,
      color: reviews
        ? 'text-amber-700 dark:text-amber-400'
        : 'text-muted-foreground',
      key: 'review',
    },
    {
      label: t('Tests in progress'),
      value: number(data.in_progress),
      icon: Activity,
      color: data.in_progress ? 'text-primary' : 'text-muted-foreground',
      key: 'running',
    },
  ] as const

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
          <div className='space-y-1 text-xs'>
            <Button
              size='xs'
              variant='outline'
              disabled={data.demo || !id}
              onClick={() => {
                if (id) select({ id, kind })
              }}
            >
              <span className='sr-only'>
                {labels[kind]} · {row.name} · {row.actual_model}
              </span>
              <OutcomeText value={row[kind]} />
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
        <div className='max-w-56 break-words whitespace-normal'>
          <strong>{row.name}</strong> #{row.channel_id}
          <div className='text-muted-foreground text-xs'>
            {row.actual_model}
          </div>
        </div>
      ),
    },
    {
      id: 'result',
      header: t('Result'),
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
            <div>{current == null ? t('Unknown') : rate(current)}</div>
            {change && (
              <div className='text-muted-foreground text-xs'>
                {rate(change.from)} → {rate(change.to)}
                <div>{clock(Date.parse(change.observed_at))}</div>
              </div>
            )}
            {props.replay && !data.demo && (
              <Button
                size='xs'
                variant='link'
                className='text-primary w-fit gap-1 px-0'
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
    <div className='space-y-3 py-1 tabular-nums'>
      <div className='grid grid-cols-2 gap-2 sm:grid-cols-3 lg:grid-cols-6'>
        {stats.map((stat) => {
          const Icon = stat.icon
          const key = 'key' in stat ? stat.key : undefined
          const inner = (
            <>
              <span className='text-muted-foreground flex w-full items-center gap-1.5 text-xs leading-4 wrap-anywhere'>
                <Icon
                  aria-hidden='true'
                  className={cn('size-4 shrink-0', stat.color)}
                />
                {stat.label}
                {key && (
                  <ListFilter
                    aria-hidden='true'
                    className='ms-auto hidden size-3 opacity-65 sm:block'
                  />
                )}
              </span>
              <span
                className={cn(
                  'text-xl font-semibold tracking-tight',
                  key && stat.color !== 'text-muted-foreground' && stat.color
                )}
              >
                {stat.value}
              </span>
            </>
          )
          const base =
            'bg-muted/40 flex h-auto min-w-0 flex-col items-start justify-between gap-1.5 rounded-lg border border-transparent p-3 text-start font-medium whitespace-normal sm:p-4'
          return key ? (
            <Button
              key={key}
              variant='ghost'
              className={cn(
                base,
                'hover:border-border aria-pressed:border-primary/60 aria-pressed:bg-primary/5'
              )}
              aria-pressed={filter === key}
              onClick={() => toggle(key)}
            >
              {inner}
            </Button>
          ) : (
            <div key={stat.label} className={base}>
              {inner}
            </div>
          )
        })}
      </div>
      <div className='flex flex-wrap items-center gap-2 text-xs'>
        {data.demo && <Badge variant='warning'>{t('Offline demo')}</Badge>}
        {data.in_monitoring_window === false && (
          <Badge>{t('Overnight break')}</Badge>
        )}
        <span className='me-auto'>
          {t('As of')} {clock(Date.parse(data.as_of))} · {t('Beijing time')}
        </span>
        <Button
          variant='outline'
          size='sm'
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
      <p className='text-muted-foreground text-xs'>
        {t('Beijing time')} 09:00–02:00 ·{' '}
        {t(
          'Fingerprints every 10 min, Pelican every 30 min. Fingerprints alone cannot identify the model.'
        )}
      </p>
      <div className='grid min-w-0 grid-cols-1 items-center gap-2 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto_auto]'>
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
          aria-pressed={filter === 'attention'}
          onClick={() => toggle('attention')}
        >
          <BellRing aria-hidden='true' />
          {t('Needs attention')}
        </Button>
        <Button
          variant='ghost'
          disabled={!filter && upstream === '*' && model === '*'}
          onClick={clearFilters}
        >
          {t('Clear filters')}
        </Button>
      </div>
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
