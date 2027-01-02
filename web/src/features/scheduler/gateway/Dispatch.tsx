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
import {
  ArrowLeft,
  ArrowRight,
  CheckCircle2,
  Database,
  Download,
  Gauge,
  History as HistoryIcon,
  RefreshCw,
  Timer,
  TriangleAlert,
} from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import { IconBadge } from '@/components/ui/icon-badge'
import { Input } from '@/components/ui/input'
import { Slider } from '@/components/ui/slider'
import { downloadCsv, toCsvLine } from '@/lib/csv'

import { read } from '../pools/api'
import { Pick } from '../pools/Fields'
import { usePoolText } from '../pools/labels'
import type { History, HistoryItem, Plan } from '../pools/types'
import { parseTime } from '../quality/time-range'
import { useText } from '../quality/use-text'
import { DispatchChart } from './DispatchChart'
import { Playback } from './Playback'
import { ScoreMeter } from './ScoreMeter'
import type { View, Weight } from './types'

type Event = HistoryItem & {
  selected_plan_id?: string
  quality_move?: {
    from: number
    to: number
    eligible_ms: number
    rebound_ms?: number
  }
  stamp_ms?: number
  as_of_ms?: number
  latency_ms?: number
  ttft_ms?: number
  attempt_result?: {
    stamp_ms: number
    user_outcome: string
    latency_ms?: number
    ttft_ms?: number
    input_tokens?: number
    cache_read_tokens?: number
  }
}
type Range = { start: string; end: string }
type Source = 'plans' | 'decisions' | 'ledger'

function eventTime(record: Event) {
  return record.stamp_ms ?? record.as_of_ms ?? Date.parse(record.recorded_at)
}
function flagged(item: Event) {
  return (
    !!item.quality_move ||
    item.decision === 'retry' ||
    (item.attempt_result?.user_outcome ?? item.user_outcome) === 'failed' ||
    item.status === 'rescue'
  )
}

function purchaseRate(plan: Partial<Plan> | undefined, lane?: Weight) {
  if (
    plan?.pricing_basis !== 'sub_rate_5' ||
    !plan.score_scale_micros ||
    lane?.cost_micros == null
  ) {
    return null
  }
  return lane.cost_micros / plan.score_scale_micros
}

export default function Dispatch(props: View) {
  const { t } = useTranslation()
  const { word, clock, pct, rate, number } = usePoolText()
  const { describe, clock: clockMs } = useText('Asia/Shanghai')
  const replay = props.tab === 'replay'
  const [span, setSpan] = useState('24')
  const [custom, range] = useState<Range>({ start: '', end: '' })
  const [until, refresh] = useState(() => Date.now())
  const [cursor, setCursor] = useState('')
  const [trail, setTrail] = useState<string[]>([])
  const [channel, select] = useState(props.channel?.toString() ?? '*')
  const [pin, focus] = useState('')
  const [request, editRequest] = useState('')
  const receipt = request.trim()
  const searchable =
    /^(?:\d{23}[A-Za-z0-9]{16}|[a-fA-F\d]{8}-(?:[a-fA-F\d]{4}-){3}[a-fA-F\d]{12})$/.test(
      receipt
    )
  const [index, seek] = useState(0)
  const [linked, link] = useState(props.linkedPlan)
  const defaultEvents = replay ? 'decisions' : 'ledger'
  const [type, setType] = useState<Source>(linked ? 'plans' : defaultEvents)
  const path = type === 'plans' ? 'plans' : 'decisions'
  const end =
    span === 'custom'
      ? (parseTime(custom.end, 'Asia/Shanghai')?.getTime() ?? Number.NaN)
      : until
  const start =
    span === 'custom'
      ? (parseTime(custom.start, 'Asia/Shanghai')?.getTime() ?? Number.NaN)
      : until - Number(span) * 3600000
  const valid =
    !!linked || !!pin || (start < end && end - start <= 7 * 86400000)
  const query = new URLSearchParams({ model: props.name, limit: '80' })
  if (linked) query.set('plan_id', linked.id)
  else if (valid && !pin) {
    query.set('start', new Date(start).toISOString())
    query.set('end', new Date(end).toISOString())
  }
  if (cursor) query.set('cursor', cursor)
  if (type === 'decisions') query.set('phase', 'dispatch')
  if (channel !== '*' && type !== 'plans') query.set('channel_id', channel)
  if (pin && type !== 'plans') query.set('request_id', pin)
  const base = `/pools/${props.id}`
  const data = useQuery({
    queryKey: [
      'scheduler',
      props.userId,
      'v7',
      props.id,
      type,
      query.toString(),
    ],
    queryFn: ({ signal }) => read<History>(`${base}/${path}?${query}`, signal),
    enabled: valid,
    retry: false,
  })
  const list: Event[] = (data.data?.items ?? []).filter(
    (r) =>
      type !== 'plans' ||
      channel === '*' ||
      r.lanes?.some((l) => String(l.channel_id) === channel)
  )
  const items = replay ? [...list].reverse() : list
  const row = items[index]
  const result = row?.attempt_result
  const detail = useQuery({
    queryKey: [
      'scheduler',
      props.userId,
      'v7',
      props.id,
      'by-plan',
      row?.plan_id,
    ],
    enabled: replay && type !== 'plans' && !!row?.plan_id,
    queryFn: ({ signal }) =>
      read<History>(
        `${base}/plans?limit=1&plan_id=${encodeURIComponent(
          row?.plan_id ?? ''
        )}`,
        signal
      ),
    retry: false,
    staleTime: 60000,
  })
  const plan: Partial<Plan> | undefined =
    type === 'plans' ? row : detail.data?.items[0]
  function reset(next = '', back = false) {
    if (back) setTrail(trail.slice(0, -1))
    else setTrail(next ? [...trail, cursor] : [])
    setCursor(next)
    seek(0)
  }
  function openRequest(id: string) {
    link(undefined)
    setType('ledger')
    focus(id)
    editRequest('')
    select('*')
    reset()
  }
  function exportPage() {
    // Per-export aliases retain linkage without including account names,
    // provider response IDs, user sessions, raw revisions or operator text.
    const ids = new Map<string, number>()
    function ref(id?: string | number) {
      if (!id) return ''
      const key = String(id)
      if (!ids.has(key)) ids.set(key, ids.size + 1)
      return String(ids.get(key))
    }
    const rows = [
      toCsvLine([
        'group',
        'kind',
        'at_ms',
        'version',
        'plan',
        'request',
        'attempt',
        'mode',
        'decision',
        'account',
        'from',
        'to',
        'rebound',
        'event_outcome',
        'attempt_result_ms',
        'attempt_outcome',
        'latency_ms',
        'ttft_ms',
        'input_tokens',
        'cache_read_tokens',
        'base',
        'H',
        'share',
        'reason',
        'cost_rate',
        'cache_pct',
        'cache_source',
        'sub_cache_status',
        'sub_cache_pct',
        'sub_cache_model_count',
        'sub_cache_requests',
        'sub_cache_as_of',
        'sub_cache_scope',
        'sub_group_cache_pct',
        'sub_group_model_count',
        'sub_group_requests',
        'sub_group_cached_tokens',
        'sub_group_input_tokens',
      ]),
    ]
    for (const item of items) {
      const move = item.quality_move
      const metrics = item.attempt_result ?? item
      const list: (Weight | undefined)[] = item.lanes ?? [undefined]
      for (const l of list) {
        if (l && channel !== '*' && String(l.channel_id) !== channel) continue
        const modelRate = purchaseRate(item, l)
        rows.push(
          toCsvLine(
            [
              props.id,
              item.record_kind,
              eventTime(item),
              item.record_version,
              ref(item.plan_id),
              ref(item.request_id),
              item.attempt_no,
              item.mode,
              item.decision,
              ref(l?.channel_id ?? item.channel_id),
              ref(move?.from),
              ref(move?.to),
              move?.rebound_ms,
              item.user_outcome,
              item.attempt_result?.stamp_ms,
              item.attempt_result?.user_outcome,
              metrics.latency_ms || undefined,
              metrics.ttft_ms || undefined,
              metrics.input_tokens || undefined,
              metrics.input_tokens ? metrics.cache_read_tokens : undefined,
              l?.short_quality?.base ?? l?.share,
              l?.short_quality?.state?.h,
              l?.share,
              l?.short_quality?.standby
                ? 'quality_standby'
                : (l?.reason ?? item.reason_code),
              modelRate,
              l?.cache_pct,
              l?.cache_source,
              l?.sub_cache_status,
              l?.sub_cache?.cache_pct,
              l?.sub_cache?.model_count,
              l?.sub_cache?.requests,
              l?.sub_cache?.as_of,
              l?.sub_cache?.scope,
              l?.sub_cache?.group_hour?.cache_pct,
              l?.sub_cache?.group_hour?.model_count,
              l?.sub_cache?.group_hour?.requests,
              l?.sub_cache?.group_hour?.cached,
              l?.sub_cache?.group_hour?.input,
            ].map((x) => (x == null ? '' : String(x)))
          )
        )
      }
    }
    downloadCsv(`v7-${props.id}-${type}-${until}.csv`, rows)
  }
  const cols: StaticDataTableColumn<Event>[] = [
    {
      id: 'time',
      header: t('Time'),
      cell: (r, i) => (
        <Button size='xs' variant='link' onClick={() => seek(i)}>
          {clockMs(eventTime(r))}
        </Button>
      ),
    },
    { id: 'model', header: t('Model'), cell: (r) => r.record_model },
    { id: 'account', header: t('Channel'), cell: (r) => r.channel_id || '—' },
    {
      id: 'actual',
      header: t('Actual model'),
      cell: (r) => r.actual_model || '—',
    },
    { id: 'attempt', header: t('Attempt'), cell: (r) => r.attempt_no || '—' },
    {
      id: 'action',
      header: t('Decision'),
      cell: (r) => (
        <span className='inline-flex items-center gap-1.5'>
          {flagged(r) && (
            <TriangleAlert
              aria-label={t('Flagged events')}
              className='size-3.5 text-amber-700 dark:text-amber-300'
            />
          )}
          {word(r.decision ?? r.status)}
        </span>
      ),
    },
    { id: 'mode', header: t('Mode'), cell: (r) => word(r.mode) },
    { id: 'reason', header: t('Reason'), cell: (r) => word(r.reason_code) },
    {
      id: 'migration',
      header: t('Session migration'),
      cell: (r) =>
        r.quality_move ? (
          <span>
            #{r.quality_move.from} → #{r.quality_move.to} ·{' '}
            {r.quality_move.rebound_ms ? t('Confirmed') : t('Pending')}
          </span>
        ) : (
          '—'
        ),
    },
    {
      id: 'latency',
      header: t('Latency'),
      cell: (r) => {
        const latency = (r.attempt_result ?? r).latency_ms
        return latency != null && latency > 0 ? `${number(latency)} ms` : '—'
      },
    },
    { id: 'kind', header: t('Event'), cell: (r) => word(r.record_kind) },
    {
      id: 'status',
      header: type === 'decisions' ? t('Attempt outcome') : t('Outcome'),
      cell: (r) => word(r.attempt_result?.user_outcome ?? r.user_outcome),
    },
    {
      id: 'plan',
      header: 'PlanID',
      cell: (r) => <span title={r.plan_id}>{r.plan_id?.slice(0, 12)}</span>,
    },
    {
      id: 'request',
      header: t('Request ID'),
      cell: (r) =>
        r.request_id && (
          <Button
            variant='link'
            size='xs'
            title={r.request_id}
            onClick={() => openRequest(r.request_id ?? '')}
          >
            {r.request_id.slice(-12)}
          </Button>
        ),
    },
  ]
  const lanes: StaticDataTableColumn<Weight>[] = [
    { id: 'channel', header: t('Channel'), cell: (l) => `#${l.channel_id}` },
    { id: 'model', header: t('Actual model'), cell: (l) => l.actual_model },
    {
      id: 'rate',
      header: t('Purchase rate'),
      cell: (l) => rate(purchaseRate(plan, l)),
    },
    {
      id: 'q',
      header: 'Q',
      cell: (l) => <ScoreMeter label='Q' value={l.q_pct} />,
    },
    {
      id: 'base',
      header: t('Base'),
      cell: (l) => pct((l.short_quality?.base ?? l.share) * 100),
    },
    {
      id: 'h',
      header: 'H',
      cell: (l) => (
        <ScoreMeter tone='weight' label='H' value={l.short_quality?.state?.h} />
      ),
    },
    {
      id: 'effective',
      header: t('Target share'),
      cell: (l) => (
        <ScoreMeter label={t('Target share')} percent value={l.share * 100} />
      ),
    },
    {
      id: 'why',
      header: t('Reason'),
      cell: (l) => {
        if (l.short_quality?.standby) return word('quality_standby')
        const why = l.short_quality?.state?.why
        return why && why !== 'full' ? describe(why) : word(l.reason)
      },
    },
  ]
  const stats = props.summary?.stats
  const jump = items.findIndex((r, i) => i > index && flagged(r))
  const period = stats?.window === '60m' ? t('Last hour') : t('Last 24 hours')
  const metrics = stats && [
    {
      title: t('Requests'),
      icon: Gauge,
      value: number(stats.hc.accepted),
      note: period,
    },
    {
      title: t('Success'),
      icon: CheckCircle2,
      value: pct(stats.final_pct),
      note: period,
    },
    {
      title: t('Cache'),
      icon: Database,
      value: pct(stats.cache_pct),
      note:
        stats.delivered > 0 && stats.trusted != null ? (
          <span title={t('Deliveries with cache data / Total deliveries')}>
            {t('Cache samples')} {number(stats.trusted)} /{' '}
            {number(stats.delivered)}
          </span>
        ) : (
          period
        ),
    },
    {
      title: 'P95',
      icon: Timer,
      value:
        stats.latency_p95_ms == null
          ? '—'
          : `${number(stats.latency_p95_ms)} ms`,
      note: period,
    },
  ]
  return (
    <div className='@container min-w-0 space-y-4 text-sm'>
      {!replay && metrics && (
        <dl className='grid grid-cols-2 gap-3 @3xl:grid-cols-4'>
          {metrics.map(({ title, icon: Icon, value, note }) => (
            <div
              key={title}
              className='bg-card relative flex min-w-0 flex-col gap-1 rounded-2xl border p-3 shadow-xs sm:p-4'
            >
              <dt className='text-muted-foreground flex items-center justify-between gap-1 text-xs font-medium'>
                {title}
                <IconBadge
                  className='bg-teal-600/10 text-teal-700 dark:text-teal-300'
                  size='sm'
                >
                  <Icon />
                </IconBadge>
              </dt>
              <dd className='text-xl font-semibold tracking-tight wrap-anywhere tabular-nums sm:text-2xl'>
                {value}
              </dd>
              <dd className='text-muted-foreground text-xs tabular-nums'>
                {note}
              </dd>
            </div>
          ))}
        </dl>
      )}
      <div className='bg-card flex min-w-0 flex-wrap items-center gap-2 rounded-2xl border p-3 shadow-xs'>
        <Pick
          compact
          label={t('Event')}
          value={type}
          items={[
            { value: 'decisions', label: t('Actual dispatches') },
            { value: 'ledger', label: t('All request events') },
            { value: 'plans', label: t('Published plans') },
          ]}
          onChange={(v) => {
            setType(v as Source)
            focus('')
            reset()
          }}
        />
        <Pick
          compact
          label={t('Channel')}
          value={channel}
          items={[
            { label: t('All channels'), value: '*' },
            ...props.group.catalog.map((c) => ({
              value: String(c.channel_id),
              label: `#${c.channel_id} ${c.name}`,
            })),
          ]}
          onChange={(v) => {
            select(v)
            reset()
          }}
        />
        <Pick
          compact
          label={t('Time range')}
          disabled={!!linked || !!pin}
          value={linked || pin ? 'exact' : span}
          items={[
            ...(linked || pin
              ? [{ value: 'exact', label: t('Exact match') }]
              : []),
            { value: '24', label: t('Last 24 hours') },
            { value: '72', label: t('Last 3 days') },
            { value: '168', label: t('Last 7 days') },
            { value: 'custom', label: t('Custom') },
          ]}
          onChange={(v) => {
            link(undefined)
            setSpan(v)
            reset()
          }}
        />
        {span === 'custom' &&
          !linked &&
          !pin &&
          (['start', 'end'] as const).map((key) => (
            <Input
              type='datetime-local'
              step={1}
              key={key}
              className='w-52'
              aria-label={key === 'start' ? t('Start time') : t('End time')}
              value={custom[key]}
              onChange={(e) => {
                range({ ...custom, [key]: e.target.value })
                reset()
              }}
            />
          ))}
        <Button
          variant='outline'
          onClick={() => {
            if (!cursor && (linked || pin || span === 'custom')) {
              void data.refetch()
            }
            refresh(Date.now())
            reset()
          }}
        >
          <RefreshCw aria-hidden />
          {t('Refresh')}
        </Button>
        <Button
          className='h-auto min-h-8 whitespace-normal'
          variant='outline'
          disabled={!items.length}
          onClick={exportPage}
        >
          <Download aria-hidden />
          {t('Export this page without identifiers')}
        </Button>
        <span className='text-muted-foreground text-xs'>
          {t('Beijing time')}
        </span>
        {type !== 'plans' && (
          <form
            className='flex min-w-0 items-center gap-2'
            onSubmit={(e) => {
              e.preventDefault()
              if (searchable) openRequest(receipt)
            }}
          >
            <Input
              aria-label={t('Request ID')}
              className='w-48 min-w-0'
              autoComplete='off'
              placeholder={t('Request ID')}
              maxLength={64}
              value={request}
              aria-invalid={!!receipt && !searchable}
              onChange={(e) => editRequest(e.target.value)}
            />
            <Button variant='outline' type='submit' disabled={!searchable}>
              {t('Search')}
            </Button>
          </form>
        )}
        {pin && (
          <span className='flex min-w-0 items-center gap-1 font-mono text-xs break-all'>
            {t('Request ID')} {pin}
            <CopyButton
              value={pin}
              size='sm'
              aria-label={t('Copy request ID')}
            />
          </span>
        )}
        {linked && (
          <span className='font-mono text-xs'>
            PlanID {linked.id.slice(0, 12)}
          </span>
        )}
        {(pin || linked) && (
          <Button
            variant='outline'
            onClick={() => {
              focus('')
              link(undefined)
              select('*')
              reset()
            }}
          >
            {t('Clear filters')}
          </Button>
        )}
      </div>
      {type === 'ledger' && (
        <p className='text-muted-foreground text-xs'>
          {t(
            'One request can have multiple events. Only dispatch events count as upstream attempts.'
          )}
        </p>
      )}
      {data.isLoading && <LoadingState inline />}
      {!valid && (
        <span role='alert'>{t('Choose a range of up to seven days.')}</span>
      )}
      {data.data?.complete === false && (
        <span role='status'>{t('Waiting for the dispatch ledger')}</span>
      )}
      {data.isError && (
        <Button onClick={() => void data.refetch()}>{t('Retry')}</Button>
      )}
      {replay && row && (
        <div className='bg-card min-w-0 space-y-4 rounded-2xl border p-3 shadow-xs sm:p-5'>
          <div className='flex flex-wrap items-center gap-3 border-b pb-3 tabular-nums'>
            <IconBadge className='bg-teal-600/10 text-teal-700 dark:text-teal-300'>
              <HistoryIcon />
            </IconBadge>
            <strong>{clockMs(eventTime(row))}</strong>
            <span className='text-muted-foreground'>{row.record_model}</span>
            {row.channel_id != null && (
              <span>
                {t('Channel')} #{row.channel_id}
              </span>
            )}
            <span className='ms-auto inline-flex items-center gap-1.5 font-medium'>
              {flagged(row) && (
                <TriangleAlert
                  aria-label={t('Flagged events')}
                  className='size-4 text-amber-700 dark:text-amber-300'
                />
              )}
              {word(row.decision ?? row.status)}
            </span>
          </div>
          {type === 'decisions' && (
            <DispatchChart
              index={index}
              seek={seek}
              samples={items.map((item) => ({
                at: eventTime(item),
                latency: (item.attempt_result ?? item).latency_ms,
                ttft: (item.attempt_result ?? item).ttft_ms,
                anomaly: flagged(item),
              }))}
            />
          )}
          <div className='flex flex-wrap items-center gap-2'>
            <Playback
              key={query.toString()}
              index={index}
              total={items.length}
              seek={seek}
            />
            <Button
              variant='outline'
              disabled={jump < 0}
              onClick={() => seek(jump)}
            >
              <TriangleAlert aria-hidden />
              {t('Next anomaly')}
            </Button>
            <span>
              {number(index + 1)} / {number(items.length)}
            </span>
            {row.plan_id && (
              <Button
                size='sm'
                onClick={() => {
                  if (row.plan_id) {
                    props.followPlan(
                      'quality',
                      { id: row.plan_id, at: eventTime(row) },
                      row.channel_id ??
                        (channel === '*' ? undefined : Number(channel))
                    )
                  }
                }}
              >
                {t('Intelligence history and tuning')}
              </Button>
            )}
            {type === 'plans' && row.plan_id && (
              <Button
                variant='outline'
                size='sm'
                onClick={() => {
                  if (!row.plan_id) return
                  link({ id: row.plan_id, at: eventTime(row) })
                  setType('decisions')
                  focus('')
                  reset()
                }}
              >
                {t('Dispatches for this plan')}
              </Button>
            )}
          </div>
          <Slider
            min={0}
            max={Math.max(1, items.length - 1)}
            value={[index]}
            disabled={items.length === 1}
            aria-label={t('Event')}
            onValueChange={(v) => seek(typeof v === 'number' ? v : v[0])}
          />
          <p className='bg-muted/50 text-muted-foreground rounded-lg px-3 py-2 font-mono text-xs break-all'>
            PlanID {row.plan_id ?? '—'} · v{row.record_version} ·{' '}
            {row.request_id}
          </p>
          {row.selected_plan_id && row.selected_plan_id !== row.plan_id && (
            <div className='text-muted-foreground flex flex-wrap items-center gap-2 text-xs'>
              {t('Same account confirmed after a plan refresh')}
              <Button
                size='sm'
                variant='outline'
                title={row.selected_plan_id}
                onClick={() => {
                  if (row.selected_plan_id) {
                    props.followPlan(
                      'quality',
                      { id: row.selected_plan_id, at: eventTime(row) },
                      row.channel_id
                    )
                  }
                }}
              >
                {t('Initial plan')} · {row.selected_plan_id.slice(0, 12)}
              </Button>
            </div>
          )}
          {result && (
            <p className='text-muted-foreground flex flex-wrap gap-x-3 gap-y-1 text-xs tabular-nums'>
              <span>
                {t('Attempt outcome')} · {clockMs(result.stamp_ms)} ·{' '}
                {word(result.user_outcome)}
              </span>
              {result.ttft_ms != null && (
                <span>TTFT · {number(result.ttft_ms)} ms</span>
              )}
              {result.input_tokens != null &&
                result.cache_read_tokens != null && (
                  <span>
                    {t('{{cached}} cached / {{total}} input tokens', {
                      cached: number(result.cache_read_tokens),
                      total: number(result.input_tokens),
                    })}
                  </span>
                )}
            </p>
          )}
          {row.quality_move && (
            <p className='text-sm'>
              {t('Session migration')} · #{row.quality_move.from} → #
              {row.quality_move.to} ·{' '}
              {clock(row.quality_move.eligible_ms / 1000)} ·{' '}
              {row.quality_move.rebound_ms
                ? clock(row.quality_move.rebound_ms / 1000)
                : t('Pending')}
            </p>
          )}
          {detail.isFetching && <LoadingState inline />}
          {detail.isError && type !== 'plans' && (
            <Button
              variant='outline'
              size='sm'
              onClick={() => void detail.refetch()}
            >
              {t('Retry')}
            </Button>
          )}
          {type !== 'plans' && row.plan_id && detail.isSuccess && !plan && (
            <p role='status'>
              {t('Missing plan. Historical shares cannot be reconstructed.')}
            </p>
          )}
          {plan?.lanes && (
            <StaticDataTable
              columns={lanes}
              data={plan.lanes.filter(
                (l) => channel === '*' || String(l.channel_id) === channel
              )}
              getRowKey={(l) => l.channel_id}
            />
          )}
        </div>
      )}
      {data.isSuccess &&
        (items.length > 0 ? (
          <StaticDataTable
            data={items}
            columns={cols}
            getRowKey={(r) => r.record_id}
            getRowClassName={(r) =>
              r === row ? 'bg-teal-600/10 hover:bg-teal-600/15' : undefined
            }
          />
        ) : (
          <p
            role='status'
            className='text-muted-foreground rounded-xl border p-6 text-center'
          >
            {type === 'plans' && t('No plans in this period')}
            {type === 'decisions' && t('No real dispatches in this period')}
            {type === 'ledger' && t('No request events in this period')}
          </p>
        ))}
      <div className='flex flex-wrap gap-2'>
        <Button
          variant='outline'
          disabled={!trail.length}
          onClick={() => reset(trail.at(-1) ?? '', true)}
        >
          <ArrowLeft aria-hidden />
          {t('Newer records')}
        </Button>
        <Button
          variant='outline'
          disabled={!data.data?.next_cursor}
          onClick={() => reset(data.data?.next_cursor)}
        >
          {t('Older records')}
          <ArrowRight aria-hidden />
        </Button>
      </div>
    </div>
  )
}
