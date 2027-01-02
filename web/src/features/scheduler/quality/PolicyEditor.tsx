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
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Slider } from '@/components/ui/slider'
import { Switch } from '@/components/ui/switch'

import { Numeric, Pick } from '../pools/Fields'
import { poolIds, type PoolId } from '../pools/types'
import { policySchema, type Policy } from './types'

type NumericKey = Exclude<keyof Policy, 'fastOn' | 'stopOn'>
type Knot = 'y0' | 'y50' | 'y80' | 'y90' | 'top'
const knots: Knot[] = ['y0', 'y50', 'y80', 'y90', 'top']
const colors = { R: '#0d9488', F: '#6366f1', K: '#d97706' }

type Props = {
  policy: Policy
  pool: PoolId
  examples: Record<PoolId, Policy>
  edit: (key: keyof Policy, value: number | boolean) => void
  commit: () => void
}

function axes(p: Policy, key: Knot): [number, number] {
  if (key === 'top') return [p.top, 100]
  return [Number(key.slice(1)), p[key]]
}

function bounds(p: Policy, key: Knot): [number, number] {
  switch (key) {
    case 'y0':
      return [1, p.y50]
    case 'y50':
      return [p.y0, p.y80]
    case 'y80':
      return [p.y50, p.y90]
    case 'y90':
      return [p.y80, 99]
    case 'top':
      return [91, 100]
  }
}

// The chart library lacks draggable, keyboard-adjustable control points.
function Curve(props: Props) {
  const { t } = useTranslation()
  const p = props.policy
  const fillId = useId()
  const [activeKnot, setActiveKnot] = useState<Knot>()
  const [dragging, setDragging] = useState<Knot>()
  const x = (value: number) => 32 + value * 2.8
  const y = (value: number) => 165 - value * 1.5
  function move(key: Knot, v: number) {
    const [lo, hi] = bounds(p, key)
    props.edit(key, Math.min(hi, Math.max(lo, Math.round(v))))
  }
  const selected = dragging ?? activeKnot ?? 'top'
  const [score, weight] = axes(p, selected)
  return (
    <div className='min-w-0'>
      <div className='bg-muted/40 mb-3 flex flex-wrap items-center justify-between gap-2 rounded-lg p-2 text-xs tabular-nums'>
        <span>
          {t('Smoothed score')} S <strong className='text-base'>{score}</strong>
        </span>
        <span>
          {t('Curve weight')} C{' '}
          <strong className='text-base text-teal-700 dark:text-teal-300'>
            {weight}%
          </strong>
        </span>
      </div>
      <div className='flex flex-wrap gap-3 text-xs'>
        {poolIds.map((id) => (
          <span key={id} className='inline-flex items-center gap-1'>
            <span
              className='size-2 rounded-full'
              style={{ background: colors[id] }}
            />
            {id} · {id === props.pool ? t('Edited curve') : t('Example')}
          </span>
        ))}
      </div>
      <svg
        viewBox='0 0 336 192'
        className='mt-1 w-full select-none'
        role='group'
        aria-label={t('Smoothing score S to curve weight C')}
      >
        <defs>
          <linearGradient id={fillId} x1='0' y1='0' x2='0' y2='1'>
            <stop
              offset='0%'
              stopColor={colors[props.pool]}
              stopOpacity={0.18}
            />
            <stop
              offset='100%'
              stopColor={colors[props.pool]}
              stopOpacity={0.02}
            />
          </linearGradient>
        </defs>
        <polygon
          points={`32,165 ${knots
            .map((key) => {
              const [a, b] = axes(p, key)
              return `${x(a)},${y(b)}`
            })
            .join(' ')} 312,15 312,165`}
          fill={`url(#${fillId})`}
        />
        {[0, 50, 80, 100].map((v) => (
          <g key={v} fontSize={10} fill='currentColor'>
            <path
              d={`M32 ${y(v)}H312 M${x(v)} 15V165`}
              stroke='var(--border)'
              strokeDasharray='3 4'
            />
            <text x={25} y={y(v) + 3} textAnchor='end'>
              {v}
            </text>
            <text x={x(v)} y={182} textAnchor='middle'>
              {v}
            </text>
          </g>
        ))}
        <text x={4} y={90} fontSize={10} fill='currentColor'>
          C
        </text>
        <text x={324} y={182} fontSize={10} fill='currentColor'>
          S
        </text>
        {poolIds.map((id) => {
          const active = id === props.pool
          const policy = active ? p : props.examples[id]
          const path = knots
            .map((key) => axes(policy, key))
            .map(([a, b]) => `${x(a)},${y(b)}`)
            .join(' ')
          return (
            <polyline
              key={id}
              points={`${path} 312,15`}
              fill='none'
              stroke={colors[id]}
              strokeWidth={active ? 2.8 : 1.5}
              opacity={active ? 1 : 0.65}
              strokeDasharray={active ? undefined : '4 4'}
            />
          )
        })}
        <path
          fill='none'
          d={`M32 ${y(weight)}H${x(score)}V165`}
          stroke={colors[props.pool]}
          strokeDasharray='3 3'
          opacity={0.6}
        />
        {knots.map((key) => {
          const [a, b] = axes(p, key)
          const [lo, hi] = bounds(p, key)
          return (
            <g
              key={key}
              transform={`translate(${x(a)},${y(b)})`}
              role='slider'
              tabIndex={0}
              className='group cursor-grab touch-none outline-none'
              aria-label={
                key === 'top' ? t('Full weight starts at') : `C(${a})`
              }
              aria-valuemin={lo}
              aria-valuemax={hi}
              aria-valuenow={p[key]}
              aria-orientation={key === 'top' ? 'horizontal' : 'vertical'}
              onFocus={() => setActiveKnot(key)}
              onPointerEnter={() => setActiveKnot(key)}
              onKeyDown={(e) => {
                const values: Record<string, number> = {
                  Home: lo,
                  End: hi,
                  ArrowRight: p[key] + 1,
                  ArrowUp: p[key] + 1,
                  ArrowLeft: p[key] - 1,
                  ArrowDown: p[key] - 1,
                }
                if (Object.hasOwn(values, e.key)) {
                  e.preventDefault()
                  move(key, values[e.key])
                }
              }}
              onPointerDown={(e) => {
                e.currentTarget.setPointerCapture(e.pointerId)
                setDragging(key)
              }}
              onPointerMove={(e) => {
                if (dragging !== key) return
                const box =
                  e.currentTarget.ownerSVGElement?.getBoundingClientRect()
                if (!box?.width || !box.height) return
                move(
                  key,
                  key === 'top'
                    ? (((e.clientX - box.left) * 336) / box.width - 32) / 2.8
                    : (165 - ((e.clientY - box.top) * 192) / box.height) / 1.5
                )
              }}
              onLostPointerCapture={() => {
                setDragging(undefined)
                props.commit()
              }}
            >
              <circle
                r={11}
                fill='transparent'
                strokeWidth={2}
                className='group-focus-visible:stroke-ring'
              />
              <circle
                r={selected === key ? 5.5 : 4}
                fill='var(--card)'
                stroke={colors[props.pool]}
                strokeWidth={2.5}
              />
            </g>
          )
        })}
      </svg>
      <p className='text-muted-foreground text-xs'>
        {t(
          'Drag the points or use arrow keys. Alpha and beta change the timeline only.'
        )}
      </p>
    </div>
  )
}

export function PolicyEditor(props: Props) {
  const { t } = useTranslation()
  const p = props.policy
  const valid = policySchema.safeParse(p).success
  const control = (
    key: NumericKey,
    label: string,
    min: number,
    max: number,
    step = 1,
    range?: [number, number]
  ) => (
    <div className='grid grid-cols-[1fr_5rem] items-center gap-3' key={key}>
      <div className='space-y-2'>
        <p className='text-xs'>{label}</p>
        <Slider
          value={[Number.isFinite(p[key]) ? p[key] : min]}
          min={range && range[0] < range[1] ? range[0] : min}
          max={range && range[0] < range[1] ? range[1] : max}
          disabled={range !== undefined && range[0] === range[1]}
          step={step}
          aria-label={key === 'top' ? `Top · ${label}` : label}
          onValueChange={(v) =>
            props.edit(key, typeof v === 'number' ? v : v[0])
          }
          onValueCommitted={props.commit}
        />
      </div>
      <Numeric
        compact
        value={p[key]}
        label={label}
        onChange={(v) => props.edit(key, v)}
        min={range?.[0] ?? min}
        max={range?.[1] ?? max}
        step={step}
      />
    </div>
  )
  function rule(quick: boolean) {
    const toggle = quick ? 'fastOn' : 'stopOn'
    const limit = quick ? 'fastX' : 'stopX'
    const count = quick ? 'fastN' : 'stopN'
    const title = quick ? t('Fast reduction') : t('Severe pause')
    return (
      <div className='bg-muted/25 space-y-3 rounded-xl border p-3'>
        <div className='flex items-center justify-between text-sm font-medium'>
          {title}
          <Switch
            aria-label={title}
            checked={p[toggle]}
            onCheckedChange={(v) => props.edit(toggle, v)}
          />
        </div>
        {p[toggle] && (
          <>
            <Pick
              label={t('Raw score at or below')}
              value={String(p[limit])}
              items={[0, 20, 80].map((n) => ({
                value: String(n),
                label: `x ≤ ${n}`,
              }))}
              onChange={(v) => props.edit(limit, Number(v))}
            />
            {control(count, t('Consecutive hits'), 1, 5)}
            {quick && control('fastCap', t('Weight ceiling (%)'), 1, 99)}
          </>
        )}
      </div>
    )
  }
  return (
    <div className='space-y-3'>
      {valid && <Curve {...props} />}
      {control('alpha', `α · ${t('Below 100')}`, 0.05, 1, 0.01)}
      {control('up', `β · ${t('Perfect score')}`, 0.05, 1, 0.01)}
      {knots.map((key) => {
        if (key === 'top') {
          return control(key, t('Full weight starts at'), 91, 100)
        }
        // While typing a precise value the input can be empty or invalid.
        // Keep it editable without passing NaN or a reversed range to Base UI.
        return control(
          key,
          `C(${key.slice(1)}) %`,
          1,
          99,
          1,
          valid ? bounds(p, key) : undefined
        )
      })}
      <p className='text-muted-foreground text-xs'>
        {t(
          'Each new valid score counts once. The timeline shows the actual time between matches.'
        )}
      </p>
      {rule(true)}
      {rule(false)}
      {control('openN', t('Perfect scores to reopen'), 1, 5)}
      {control('step', t('Recovery step (pp)'), 1, 100)}
      {!valid && (
        <p role='alert' className='text-destructive text-xs'>
          {t('Check limits and ensure curve values never decrease.')}
        </p>
      )}
      {p.top === 100 && (
        <p role='status' className='text-xs'>
          {t('A threshold of 100 may take many perfect scores to reach.')}
        </p>
      )}
      {p.fastOn && p.stopOn && (
        <p className='text-muted-foreground text-xs'>
          {t('If both rules trigger, the pause takes priority.')}
        </p>
      )}
    </div>
  )
}
