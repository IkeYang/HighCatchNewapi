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

import { Button } from '@/components/ui/button'
import { ChartContainer } from '@/components/ui/chart'
import { Slider } from '@/components/ui/slider'

import { Block, Pick } from '../pools/Fields'
import { Events } from './Events'
import { Rounds } from './Rounds'
import {
  chartDefault,
  episodes,
  label,
  nextPelicanIndex,
  points,
  type Metric,
} from './series'
import type { Replay, Snapshot } from './types'
import { useText } from './use-text'

type Props = {
  data: Snapshot
  result: Replay
  zone: string
  focus: string
  example: boolean
}

export const Timeline = memo(function Timeline(props: Props) {
  const { t } = useTranslation()
  const { clock, number } = useText(props.zone)
  const rows = props.result.rows
  const [cursor, setCursor] = useState(0)
  const index = Math.min(cursor, rows.length - 1)
  const [chosen, setView] = useState<Metric>()
  const initial = useMemo(
    () => chartDefault(rows, props.focus),
    [rows, props.focus]
  )
  const view = chosen ?? initial.metric
  const accounts = props.data.accounts ?? []
  const focus = initial.focus || accounts[0]?.id
  const account = accounts.find((a) => a.id === focus)
  const [start, end] = [rows[0].at, rows.at(-1)?.at ?? rows[0].at]
  const chart = useMemo(
    () => points(rows, focus, view, index),
    [rows, focus, view, index]
  )
  const filter = props.focus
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
  const items = [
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
  const accent = (i: number) => `var(--chart-${(i % 5) + 1})`
  return (
    <div className='space-y-3'>
      <Block
        title={t('Per-round comparison')}
        description={
          <span className='break-all'>
            {clock(rows[0].at)} — {clock(rows.at(-1)?.at)} ·{' '}
            {number(rows.length)}{' '}
            {props.data.dual_cadence ? t('Timeline points') : t('Rounds')} ·{' '}
            {props.zone}
          </span>
        }
        actions={
          <Pick
            label={t('Chart metric')}
            compact
            value={view}
            onChange={(value) => setView(value as Metric)}
            items={items}
          />
        }
      >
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
        <ChartContainer config={{}} className='h-56 w-full'>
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
              content={() => null}
              cursor={{ stroke: 'var(--border)' }}
            />
            <CartesianGrid vertical={false} strokeDasharray='3 4' />
            <XAxis
              type='number'
              dataKey='at'
              domain={
                start === end ? [start - 60000, end + 60000] : [start, end]
              }
              ticks={
                rows.length > 1 && rows.length <= 8
                  ? rows.map((row) => row.at)
                  : undefined
              }
              tickFormatter={clock}
              minTickGap={38}
            />
            <YAxis
              width={40}
              domain={view === 'delta' ? ['auto', 'auto'] : [0, 100]}
              tickFormatter={(n) => number(n)}
            />
            {view === 'delta' && <ReferenceLine y={0} stroke='var(--border)' />}
            {stacked ? (
              accounts.map((a, i) => (
                <Area
                  key={a.id}
                  type='stepAfter'
                  dataKey={(point) => point[`share${a.id}`]}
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
                stroke={accent(2)}
                strokeDasharray='5 4'
                dot={false}
                isAnimationActive={false}
              />
            )}
            {showActual && (
              <Line
                dataKey='actual'
                stroke={accent(1)}
                strokeDasharray='2 4'
                dot={{ r: 2 }}
                isAnimationActive={false}
              />
            )}
            {actions.length < 50 &&
              actions.map(
                (i) =>
                  i !== index && (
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
          {props.data.dual_cadence && (
            <Button
              size='sm'
              variant='outline'
              disabled={nextPelican < 0}
              onClick={() => setCursor(nextPelican)}
            >
              {t('Next Pelican probe')}
            </Button>
          )}
          <Button
            size='sm'
            variant='secondary'
            disabled={next == null}
            onClick={() => setCursor(next ?? index)}
          >
            {t('Next pause or recovery')}
          </Button>
        </div>
      </Block>
      <Events {...props} events={events} select={setCursor} />
      <Rounds
        dualCadence={props.data.dual_cadence}
        accounts={accounts}
        rows={rows}
        focus={filter}
        selected={index}
        select={setCursor}
        zone={props.zone}
      />
    </div>
  )
})
