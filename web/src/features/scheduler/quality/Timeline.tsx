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
import { ChevronsLeft, ChevronsRight, ZoomIn, ZoomOut } from 'lucide-react'
import { memo, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import {
  Area,
  CartesianGrid,
  ComposedChart,
  Line,
  ReferenceLine,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'

import { EmptyState } from '@/components/empty-state'
import { Button } from '@/components/ui/button'
import { ChartContainer, ChartTooltipContent } from '@/components/ui/chart'
import { Slider } from '@/components/ui/slider'

import { Playback } from '../gateway/Playback'
import { Block, Pick } from '../pools/Fields'
import { Events } from './Events'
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
  const { start, end, left, right, canZoom } = chartInterval(rows, index, zoom)
  const detail = zoom && canZoom
  const chart = useMemo(
    () =>
      points(detail ? rows.slice(left, right) : rows, focus, view, index, left),
    [rows, focus, view, index, left, right, detail]
  )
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
  const items = [
    { value: 'x', label: `${t('Raw score')} x` },
    { value: 'c', label: `${t('Curve weight')} C` },
    { value: 'p', label: t('Target share') },
    { value: 'h', label: `${t('Final weight')} h` },
    { value: 's', label: `${t('Smoothed score')} S` },
    { value: 'feasible', label: t('Feasible share') },
    { value: 'share', label: t('Stacked targets for all accounts') },
    { value: 'delta', label: t('Change (pp)') },
  ]
  const stacked = view === 'share'
  const compare = !stacked && view !== 'delta'
  const showActual =
    (view === 'p' || view === 'feasible') && chart.some((p) => p.actual != null)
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
  const accent = (i: number) => `var(--chart-${(i % 5) + 1})`
  return (
    <div className='space-y-3'>
      <Block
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
        <div className='flex flex-wrap gap-3 text-xs'>
          {stacked ? (
            accounts.map((a, i) => (
              <span key={a.id} className='inline-flex items-center gap-1'>
                <span
                  className='size-2 rounded-full'
                  style={{ background: accent(i) }}
                />
                {label(a)}
              </span>
            ))
          ) : (
            <>
              <span className='max-w-64 truncate font-medium'>
                {account ? label(account) : focus}
              </span>
              {compare && (
                <span className='border-chart-3 border-b-2 border-dashed'>
                  {t('Current group replay')}
                </span>
              )}
              <span className='border-chart-1 border-b-2'>
                {t('Adjusted replay')}
              </span>
              {showActual && (
                <span className='border-chart-2 border-b-2 border-dotted'>
                  {t('Actual new sessions')}
                </span>
              )}
            </>
          )}
        </div>
        {hasValues ? (
          <ChartContainer config={{}} className='h-56 w-full sm:h-64'>
            <ComposedChart
              data={chart}
              margin={{ left: 0, right: 12, top: 8 }}
              onClick={(state) => {
                const selected = Number(state.activeTooltipIndex)
                if (
                  state.activeTooltipIndex != null &&
                  chart[selected]?.index != null
                ) {
                  setCursor(chart[selected].index)
                }
              }}
            >
              <Tooltip
                content={
                  <ChartTooltipContent
                    className='max-w-72 break-words'
                    labelFormatter={(_, items) =>
                      clock(Number(items[0]?.payload?.at))
                    }
                    formatter={(v, name) => (
                      <div className='flex w-full items-start justify-between gap-3'>
                        <span>{name}</span>
                        <strong className='tabular-nums'>
                          {decimal(Number(v))}
                        </strong>
                      </div>
                    )}
                  />
                }
                cursor={{ stroke: 'var(--border)' }}
              />
              <CartesianGrid vertical={false} strokeDasharray='3 4' />
              <XAxis
                type='number'
                dataKey='at'
                allowDataOverflow={detail}
                domain={
                  start === end ? [start - 60000, end + 60000] : [start, end]
                }
                ticks={
                  !detail && rows.length > 1 && rows.length <= 8
                    ? rows.map((row) => row.at)
                    : undefined
                }
                tickFormatter={clock}
                minTickGap={38}
              />
              <YAxis
                width={40}
                domain={
                  view === 'delta'
                    ? ['auto', 'auto']
                    : [0, view === 'p' || view === 'feasible' ? 'auto' : 100]
                }
                tickFormatter={(n) => number(n)}
              />
              {view === 'delta' && (
                <ReferenceLine y={0} stroke='var(--border)' />
              )}
              {stacked ? (
                accounts.map((a, i) => (
                  <Area
                    key={a.id}
                    type='stepAfter'
                    dataKey={`share${a.id}`}
                    name={label(a)}
                    stackId='shares'
                    fill={accent(i)}
                    stroke={accent(i)}
                    isAnimationActive={false}
                    fillOpacity={0.55}
                  />
                ))
              ) : (
                <Line
                  type='stepAfter'
                  dataKey='next'
                  name={t('Adjusted replay')}
                  stroke={accent(0)}
                  strokeWidth={2.5}
                  dot={chart.length < 80}
                  isAnimationActive={false}
                />
              )}
              {compare && (
                <Line
                  type='stepAfter'
                  dataKey='previous'
                  name={t('Current group replay')}
                  stroke={accent(2)}
                  strokeDasharray='5 4'
                  dot={false}
                  isAnimationActive={false}
                />
              )}
              {showActual && (
                <Line
                  dataKey='actual'
                  name={t('Actual new sessions')}
                  stroke={accent(1)}
                  strokeDasharray='2 4'
                  dot={{ r: 2 }}
                  isAnimationActive={false}
                />
              )}
              {actions.length < 50 &&
                actions.map(
                  (i) =>
                    i !== index &&
                    rows[i].at >= start &&
                    rows[i].at <= end && (
                      <ReferenceLine
                        key={i}
                        x={rows[i].at}
                        stroke='var(--destructive)'
                        strokeOpacity={0.35}
                        strokeDasharray='4 4'
                      />
                    )
                )}
              <ReferenceLine x={rows[index].at} stroke='var(--foreground)' />
            </ComposedChart>
          </ChartContainer>
        ) : (
          <EmptyState className='min-h-36' title={missing} />
        )}
        {cursorLane && (
          <div className='bg-muted/45 grid grid-cols-3 gap-x-2 gap-y-3 rounded-lg p-3 text-xs tabular-nums sm:grid-cols-5'>
            {(['x', 's', 'c', 'h', 'p'] as const).map((key) => (
              <div
                key={key}
                className='min-w-0 space-y-1 last:max-sm:col-span-2'
              >
                <span className='text-muted-foreground'>
                  {
                    {
                      x: t('Raw score'),
                      s: t('Smoothed score'),
                      c: t('Curve weight'),
                      h: t('Final weight'),
                      p: t('Target share'),
                    }[key]
                  }
                </span>
                <div className='font-semibold'>
                  {decimal(cursorLane.adjusted[key])}
                  {['c', 'h', 'p'].includes(key) &&
                  cursorLane.adjusted[key] != null
                    ? '%'
                    : ''}
                </div>
                {cursorLane.adjusted[key] !== cursorLane.current[key] && (
                  <span className='text-muted-foreground'>
                    {t('Current group replay')}{' '}
                    {decimal(cursorLane.current[key])}
                  </span>
                )}
              </div>
            ))}
          </div>
        )}
        {rows.length > 1 && (
          <Slider
            value={[index]}
            min={0}
            max={rows.length - 1}
            aria-label={t('Replay cursor')}
            onValueChange={(v) => setCursor(typeof v === 'number' ? v : v[0])}
          />
        )}
        <div className='flex flex-wrap items-center gap-2 text-xs'>
          <span className='mr-auto tabular-nums' aria-live='polite'>
            #{number(index + 1)} · {clock(rows[index].at)}
          </span>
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
