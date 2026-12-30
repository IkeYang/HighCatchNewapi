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
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { Dialog } from '@/components/dialog'
import { EmptyState } from '@/components/empty-state'
import { LoadingState } from '@/components/loading-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'

import { Pager } from '../pools/Fields'
import { usePoolText } from '../pools/labels'
import {
  effectiveRate,
  probeId,
  useMonitorData,
  validScore,
  type MonitorSummary,
  type ProbeKind,
  type Reading,
} from './monitor-data'
import { Costs, MonitorError, OutcomeText, Probe } from './MonitorDetails'
import { useText } from './use-text'

type Selection = 'costs' | { id: string; kind: ProbeKind }

export default function Monitor(props: { userId: number }) {
  const query = useMonitorData<MonitorSummary>(props.userId, '/summary')
  const [reloading, setReloading] = useState(false)
  if (query.isPending || reloading) return <LoadingState />
  if (query.isError) {
    return (
      <MonitorError error={query.error} retry={() => void query.refetch()} />
    )
  }
  return (
    <Snapshot
      userId={props.userId}
      data={query.data}
      busy={query.isFetching}
      refresh={() => void query.refetch()}
      onRevision={() => {
        // Unmount the stale table, dialog and image until both reads agree.
        setReloading(true)
        void query.refetch().finally(() => setReloading(false))
      }}
    />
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

function Conclusion(props: { row: Reading; score: number | null }) {
  const { t } = useTranslation()
  const { number } = useText()
  const row = props.row
  const score = props.score
  const open = row.alert || row.mode === 'alert'
  const review = row.mode === 'review'
  const watch = row.mode === 'watch' || row.fingerprint === 'alert'
  const legacy = row.policy_version === 'pelican80-fp20-v1'
  const final = row.policy_version === 'pelican-final-v2'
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
        <span className='text-muted-foreground'>{t('No valid score')}</span>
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
  userId: number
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
  const lastPage = Math.max(0, Math.ceil(data.scores.length / 12) - 1)
  const currentPage = Math.min(page, lastPage)
  const valid = data.scores.filter((row) => validScore(row, now) != null).length
  const costs = t('Today’s monitoring costs')
  const labels = { fingerprint: t('Fingerprint'), pelican: t('Pelican') }
  const stats = [
    [t('All monitored channels'), number(data.channels)],
    [t('Valid combinations'), `${number(valid)} / ${number(data.combinations)}`],
    [t('Open alerts'), number(data.open_alerts)],
    [t('Tests in progress'), number(data.in_progress)],
  ]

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
            <div className='text-muted-foreground'>
              {t('Next check')} · {clock(Date.parse(next ?? ''))}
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
        <div className='max-w-56 min-w-32 break-all whitespace-normal'>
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
      cell: (row) => <Conclusion row={row} score={validScore(row, now)} />,
    },
    testColumn('fingerprint'),
    testColumn('pelican'),
    {
      id: 'rate',
      header: t('Effective key multiplier'),
      cell: (row) => {
        const current = effectiveRate(row, now)
        const change = row.rate_change
        return (
          <div className='space-y-1'>
            <div>{current == null ? t('Unknown') : rate(current)}</div>
            {change && (
              <div className='text-muted-foreground text-xs'>
                {rate(change.from)} → {rate(change.to)}
                <div>{clock(Date.parse(change.observed_at))}</div>
              </div>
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
      <dl className='grid grid-cols-2 gap-2 sm:grid-cols-4'>
        {stats.map(([label, value]) => (
          <div key={label} className='bg-muted/50 rounded-lg p-3'>
            <dt className='text-muted-foreground text-xs'>{label}</dt>
            <dd className='text-lg font-semibold'>{value}</dd>
          </div>
        ))}
      </dl>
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
          {costs}
        </Button>
        <Button
          variant='outline'
          size='sm'
          disabled={props.busy}
          onClick={props.refresh}
        >
          {t('Refresh')}
        </Button>
      </div>
      <p className='text-muted-foreground text-xs'>
        {t('Beijing time')} 09:00–02:00 ·{' '}
        {t(
          'Fingerprints every 10 min, Pelican every 30 min. Fingerprints alone cannot identify the model.'
        )}
      </p>
      <StaticDataTable
        columns={columns}
        data={data.scores.slice(currentPage * 12, (currentPage + 1) * 12)}
        getRowKey={(row) => `${row.channel_id}:${row.actual_model}`}
        emptyContent={<EmptyState className='min-h-24' />}
      />
      <Pager
        page={currentPage}
        size={12}
        total={data.scores.length}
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
