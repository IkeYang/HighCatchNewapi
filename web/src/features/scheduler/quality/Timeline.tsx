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
  ChartNoAxesCombined,
  ChevronsLeft,
  ChevronsRight,
  Clock3,
  ZoomIn,
  ZoomOut,
} from 'lucide-react'
import { memo, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { EmptyState } from '@/components/empty-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Slider } from '@/components/ui/slider'
import { cn } from '@/lib/utils'

import { Playback } from '../gateway/Playback'
import { Block, Pick } from '../pools/Fields'
import { Events } from './Events'
import { ReplayChart } from './ReplayChart'
import { Rounds } from './Rounds'
import {
  chartDefault,
  chartInterval,
  compareTargets,
  isAnomaly,
  episodes,
  label,
  nextPelicanIndex,
  nextAnomalyIndex,
  points,
  type Metric,
} from './series'
import type { Replay, Snapshot, PlanReference } from './types'
import { useText } from './use-text'

type Props = {
  data: Snapshot
  result: Replay
  zone: string
  focus: string
  example: boolean
  onHighlight?: (id: string) => void
  initialIndex?: number
  onPlan?: (plan: PlanReference) => void
}

export const Timeline = memo(function Timeline(props: Props) {
  const { t } = useTranslation()
  const { clock, number, decimal, describe, pct } = useText(props.zone)
  const rows = props.result.rows
  const [cursor, setCursor] = useState(() => {
    if (props.initialIndex != null && props.initialIndex >= 0) {
      return props.initialIndex
    }
    const round = props.data.location
    if (!round || round.id !== props.focus) return 0
    return Math.max(
      0,
      rows.findIndex(
        (row) =>
          row.at === round.at &&
          row.lanes.some((l) => l.id === round.id && l.observed)
      )
    )
  })
  const index = Math.min(cursor, rows.length - 1)
  const [chosen, setView] = useState<Metric>()
  const initial = useMemo(
    () => chartDefault(rows, props.focus),
    [rows, props.focus]
  )
  const view = chosen ?? initial.metric
  const accounts = props.data.accounts ?? []
  const [peek, setPeek] = useState<string>()
  const focus = props.focus || peek || initial.focus || accounts[0]?.id
  function jump(target: number, id?: string) {
    setPeek(id)
    setCursor(target)
  }
  const account = accounts.find((a) => a.id === focus)
  const [zoom, setZoom] = useState(false)
  const { start, end, left, right, canZoom, detail, chart } = useMemo(() => {
    const interval = chartInterval(rows, index, zoom)
    const detail = zoom && interval.canZoom
    const visible = detail ? rows.slice(interval.left, interval.right) : rows
    return {
      ...interval,
      detail,
      chart: points(visible, focus, view, index, interval.left),
    }
  }, [rows, focus, view, index, zoom])
  const filter = props.focus
  const handovers = useMemo(
    () =>
      rows.flatMap((row, i) =>
        row.overlap?.some((part) => !filter || part.id === filter) ? [i] : []
      ),
    [rows, filter]
  )
  const nextHandover = handovers.find((i) => i > index)
  const events = useMemo(() => episodes(rows, filter), [rows, filter])
  const actions = [
    ...new Set(
      events
        .flatMap((event) => [
          event.continued ? undefined : event.stop,
          event.open,
          event.full,
        ])
        .filter((v): v is number => v != null)
    ),
  ]
  const next = actions.reduce<number | undefined>(
    (best, i) => (i > index && (best == null || i < best) ? i : best),
    undefined
  )
  const nextPelican = props.data.dual_cadence
    ? nextPelicanIndex(rows, filter, index)
    : -1
  const anomaly = nextAnomalyIndex(rows, filter, index)
  const metrics = [
    { value: 'x', label: t('Raw score'), symbol: 'x' },
    { value: 's', label: t('Smoothed score'), symbol: 'S' },
    { value: 'c', label: t('Curve weight'), symbol: 'C' },
    { value: 'h', label: t('Final weight'), symbol: 'h' },
    { value: 'p', label: t('Target share'), symbol: 'p' },
  ] as const
  const items = [
    ...metrics.map(({ value, label, symbol }) => ({
      value,
      label: value === 'p' ? label : `${label} ${symbol}`,
    })),
    { value: 'feasible', label: t('Feasible share') },
    { value: 'share', label: t('Stacked targets for all accounts') },
    { value: 'delta', label: t('Change (pp)') },
  ]
  const hasValues = chart.some((point) =>
    Object.entries(point).some(
      ([k, v]) => k !== 'index' && k !== 'at' && v != null
    )
  )
  let missing = t('No valid score')
  if (view === 'feasible') missing = describe('constraints_unavailable')
  else if (['share', 'p', 'delta'].includes(view)) {
    if (props.data.source === 'lab_estimate') {
      missing = describe('limited_coverage')
    } else missing = describe('missing_plan')
  }
  const { source, synced_ms: synced, to_ms: until } = props.data
  const risk = useMemo(
    () =>
      source === 'lab_estimate'
        ? compareTargets(rows, Math.min(until, synced))
        : undefined,
    [rows, source, synced, until]
  )
  const cursorLane = rows[index].lanes.find((l) => l.id === focus)
  let observation = t('No new probe')
  if (cursorLane?.observed) {
    observation = props.data.dual_cadence ? t('Pelican') : t('New probe')
  } else if (cursorLane?.fp_observed) observation = t('Fingerprint only')
  else if (cursorLane?.state_observed) observation = t('Status update')
  return (
    <div className='space-y-3'>
      <Block
        className='@container rounded-2xl shadow-xs'
        title={t('Per-round comparison')}
        description={
          <span className='break-words'>
            {clock(start)} — {clock(end)} ·{' '}
            {detail &&
              `${number(right - left - Number(rows[left].at < start) - Number(rows[right - 1].at > end))} / `}
            {number(rows.length)}{' '}
            {props.data.dual_cadence ? t('Timeline points') : t('Rounds')} ·{' '}
            <span className='inline-block'>
              {props.zone === 'Asia/Shanghai' ? t('Beijing time') : props.zone}
            </span>
          </span>
        }
        actions={
          <div className='flex max-w-full flex-wrap items-center gap-2'>
            <Playback total={rows.length} index={index} seek={setCursor} />
            {canZoom && (
              <Button
                variant={detail ? 'secondary' : 'outline'}
                size='sm'
                onClick={() => setZoom(!zoom)}
                aria-pressed={detail}
              >
                {detail ? (
                  <ZoomOut aria-hidden='true' />
                ) : (
                  <ZoomIn aria-hidden='true' />
                )}
                {detail ? t('Full timeline') : t('Zoom to one hour')}
              </Button>
            )}
            <Pick
              label={t('Chart metric')}
              compact
              value={view}
              onChange={(value) => setView(value as Metric)}
              items={items}
            />
          </div>
        }
      >
        <div className='flex flex-wrap items-center gap-2 text-xs'>
          <span
            className='inline-flex items-center gap-1.5 font-semibold text-teal-800 tabular-nums dark:text-teal-300'
            aria-live='polite'
          >
            <Clock3 className='size-3.5' aria-hidden='true' />#
            {number(index + 1)} · {clock(rows[index].at)}
          </span>
          <strong className='min-w-0 wrap-anywhere'>
            {account ? label(account) : focus}
          </strong>
          {cursorLane ? (
            <>
              <span className='text-muted-foreground'>{observation}</span>
              <Badge
                className='ms-auto h-auto max-w-full whitespace-normal'
                variant={
                  cursorLane.adjusted.mode === 'stop'
                    ? 'destructive'
                    : 'secondary'
                }
              >
                {describe(cursorLane.adjusted.mode)} ·{' '}
                {describe(cursorLane.adjusted.why)}
              </Badge>
            </>
          ) : (
            <Badge variant='outline'>{t('Evidence gap')}</Badge>
          )}
        </div>
        <div
          role='group'
          aria-label={t('Adjusted replay')}
          className='grid grid-cols-2 gap-2 @lg:grid-cols-5'
        >
          {metrics.map(({ value, label, symbol }) => {
            const adjusted = cursorLane?.adjusted[value]
            const previous = cursorLane?.current[value]
            const format = value === 'x' || value === 's' ? decimal : pct
            const selected = view === value
            return (
              <Button
                key={value}
                type='button'
                variant='ghost'
                aria-pressed={selected}
                title={`${t('Chart metric')} · ${label}`}
                onClick={() => setView(value)}
                className={cn(
                  'h-auto min-w-0 flex-col items-stretch justify-start gap-1.5 rounded-xl border p-2.5 text-start whitespace-normal tabular-nums last:col-span-2 @lg:last:col-span-1 @2xl:p-3',
                  selected
                    ? 'border-teal-600/60 bg-teal-600/5 ring-1 ring-teal-600/30 hover:bg-teal-600/10 dark:bg-teal-400/10'
                    : 'border-border hover:border-teal-600/40'
                )}
              >
                <span className='text-muted-foreground flex items-center gap-1 text-xs wrap-anywhere'>
                  {label} <span className='font-mono'>{symbol}</span>
                  {selected && (
                    <ChartNoAxesCombined
                      aria-hidden='true'
                      className='ms-auto size-3.5 text-teal-700 dark:text-teal-300'
                    />
                  )}
                </span>
                <strong
                  className={cn(
                    'text-base font-semibold tracking-tight @2xl:text-xl',
                    selected && 'text-teal-800 dark:text-teal-300'
                  )}
                >
                  {format(adjusted)}
                </strong>
                <span
                  aria-hidden='true'
                  className='bg-muted relative h-1.5 rounded-full'
                >
                  {adjusted != null && (
                    <span
                      className={cn(
                        'block h-full rounded-full',
                        selected
                          ? 'bg-teal-600 dark:bg-teal-400'
                          : 'bg-teal-600/55 dark:bg-teal-400/60'
                      )}
                      style={{ width: `${adjusted}%` }}
                    />
                  )}
                  {previous != null && previous !== adjusted && (
                    <span
                      className='absolute -top-0.5 h-2.5 w-0.5 rounded bg-indigo-600 dark:bg-indigo-300'
                      style={{ insetInlineStart: `${previous}%` }}
                    />
                  )}
                </span>
                {previous !== adjusted && (
                  <span className='text-xs wrap-anywhere text-indigo-700 dark:text-indigo-300'>
                    {t('Current group replay')} {format(previous)}
                  </span>
                )}
              </Button>
            )
          })}
        </div>
        {hasValues ? (
          <ReplayChart
            chart={chart}
            title={
              items.find((item) => item.value === view)?.label ??
              t('Chart metric')
            }
            accounts={accounts}
            rows={rows}
            view={view}
            focus={focus}
            zone={props.zone}
            events={events}
            index={index}
            start={start}
            end={end}
            detail={detail}
            seek={setCursor}
          />
        ) : (
          <EmptyState className='min-h-36' title={missing} />
        )}
        {rows.length > 1 && (
          <Slider
            className='py-1 [--primary:var(--color-teal-600)] dark:[--primary:var(--color-teal-400)]'
            value={[index]}
            min={0}
            max={rows.length - 1}
            aria-label={t('Replay cursor')}
            onValueChange={(v) => setCursor(typeof v === 'number' ? v : v[0])}
          />
        )}
        <div className='flex flex-wrap items-center gap-2 text-xs'>
          {handovers.length > 0 && (
            <Button
              size='sm'
              variant='outline'
              disabled={nextHandover == null}
              onClick={() => {
                if (nextHandover != null) jump(nextHandover)
              }}
            >
              {t('Next plan handover')}
            </Button>
          )}
          {props.onPlan && rows[index].plan_id && (
            <Button
              variant='outline'
              size='sm'
              onClick={() => {
                const r = rows[index]
                if (r.plan_id) props.onPlan?.({ id: r.plan_id, at: r.at })
              }}
            >
              {t('Open this dispatch plan')}
            </Button>
          )}
          <Button
            size='icon-sm'
            variant='ghost'
            aria-label={t('First round')}
            disabled={!index}
            onClick={() => jump(0)}
          >
            <ChevronsLeft aria-hidden='true' />
          </Button>
          <Button
            size='sm'
            variant='outline'
            disabled={!index}
            onClick={() => setCursor(index - 1)}
          >
            {t('Previous round')}
          </Button>
          <Button
            size='sm'
            variant='outline'
            disabled={index >= rows.length - 1}
            onClick={() => setCursor(index + 1)}
          >
            {t('Next round')}
          </Button>
          <Button
            size='icon-sm'
            variant='ghost'
            aria-label={t('Last round')}
            disabled={index >= rows.length - 1}
            onClick={() => jump(rows.length - 1)}
          >
            <ChevronsRight aria-hidden='true' />
          </Button>
          <Button
            size='sm'
            variant='outline'
            disabled={anomaly < 0}
            onClick={() =>
              jump(anomaly, rows[anomaly].lanes.find(isAnomaly)?.id)
            }
          >
            {t('Next anomaly')}
          </Button>
          {props.data.dual_cadence && (
            <Button
              size='sm'
              variant='outline'
              disabled={nextPelican < 0}
              onClick={() =>
                jump(
                  nextPelican,
                  rows[nextPelican].lanes.find((l) => l.observed)?.id
                )
              }
            >
              {t('Next Pelican probe')}
            </Button>
          )}
          <Button
            size='sm'
            variant='secondary'
            disabled={next == null}
            onClick={() => {
              if (next != null) {
                jump(
                  next,
                  events.find(
                    (e) => e.stop === next || e.open === next || e.full === next
                  )?.id
                )
              }
            }}
          >
            {t('Next pause or recovery')}
          </Button>
        </div>
        {risk && (
          <div className='space-y-2 rounded-lg border border-teal-700/20 bg-teal-600/5 p-3 text-xs tabular-nums'>
            <dl className='grid grid-cols-2 items-start gap-3 sm:grid-cols-[1fr_1.6fr_1fr]'>
              <div>
                <dt className='text-muted-foreground'>
                  {t('Comparable time')}
                </dt>
                <dd className='mt-1 font-semibold'>
                  {decimal(risk.covered / 60000)} {t('min')}
                </dd>
              </div>
              <div className='order-last col-span-2 sm:order-none sm:col-span-1'>
                <dt className='text-muted-foreground'>
                  {t('Average target share during low scores')}
                </dt>
                <dd className='mt-1 flex flex-wrap items-center gap-1.5 font-semibold'>
                  {pct(risk.before)} →{' '}
                  <span className='text-primary'>{pct(risk.after)}</span>
                  <span className='text-muted-foreground font-normal'>
                    · {decimal(risk.low / 60000)} {t('min')}
                  </span>
                </dd>
              </div>
              <div>
                <dt className='text-muted-foreground'>
                  {t('Largest target shift (pp)')}
                </dt>
                <dd className='mt-1 font-semibold'>
                  {risk.peak ? (
                    <Button
                      size='xs'
                      variant='link'
                      className='h-auto p-0'
                      onClick={() => {
                        const row = rows[risk.peakIndex]
                        const id = row.lanes.find(
                          (l) =>
                            Math.abs(
                              (l.adjusted.p ?? 0) - (l.current.p ?? 0)
                            ) === risk.peak
                        )?.id
                        if (id && props.focus && props.focus !== id) {
                          props.onHighlight?.(id)
                        }
                        setView('p')
                        if (canZoom) setZoom(true)
                        jump(risk.peakIndex, id)
                      }}
                    >
                      {decimal(risk.peak)} · {clock(rows[risk.peakIndex].at)}
                    </Button>
                  ) : (
                    decimal(risk.peak)
                  )}
                </dd>
              </div>
            </dl>
            <p className='text-muted-foreground leading-relaxed'>
              {detail && (
                <span className='font-medium'>{t('Frozen window')} · </span>
              )}
              {t(
                'Whole model pool, active hours only. Low-score share sums targets for x below 100, weighted by time. Missing intervals are excluded.'
              )}
            </p>
          </div>
        )}
      </Block>
      <Events {...props} events={events} select={jump} />
      <Rounds
        onPlan={props.onPlan}
        dualCadence={props.data.dual_cadence}
        accounts={accounts}
        rows={rows}
        focus={filter}
        highlighted={focus}
        selected={index}
        select={setCursor}
        zone={props.zone}
      />
    </div>
  )
})
