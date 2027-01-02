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
import { Activity, BellRing, ListFilter, ScanEye } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { IconBadge } from '@/components/ui/icon-badge'
import { cn } from '@/lib/utils'

import { usePoolText } from '../pools/labels'

export type ScoreBand = 'perfect' | 'partial' | 'zero' | 'unavailable'
export type StatusFilter =
  | ScoreBand
  | 'valid'
  | 'alerts'
  | 'review'
  | 'running'
  | 'attention'

type Props = {
  scores: Record<ScoreBand, number>
  review: number
  alerts: number
  running: number
  filter?: StatusFilter
  toggle: (key: StatusFilter) => void
}

const selectedStyle =
  'aria-pressed:border-teal-600 aria-pressed:bg-teal-600/10 dark:aria-pressed:border-teal-400'

export function MonitorOverview(props: Props) {
  const { t } = useTranslation()
  const { number } = usePoolText()
  const counts = props.scores
  const valid = counts.perfect + counts.partial + counts.zero
  const total = valid + counts.unavailable
  const bands = [
    {
      key: 'perfect',
      label: t('Perfect score'),
      color: 'var(--color-teal-500, #14b8a6)',
    },
    {
      key: 'partial',
      label: t('Partial score'),
      color: 'var(--color-amber-500, #f59e0b)',
    },
    {
      key: 'zero',
      label: t('Zero score'),
      color: 'var(--color-rose-500, #f43f5e)',
    },
    {
      key: 'unavailable',
      label: t('Unavailable scores'),
      color: 'var(--color-slate-400, #94a3b8)',
    },
  ] as const
  let end = 0
  const slices = bands.map(({ key, color }) => {
    const start = end
    end += counts[key] / (total || 1)
    return `${color} ${start}turn ${end}turn`
  })
  const states = [
    {
      key: 'alerts',
      label: t('Open alerts'),
      icon: BellRing,
      tone: 'destructive',
      color: 'text-rose-700 dark:text-rose-300',
    },
    {
      key: 'review',
      label: t('Pending reviews'),
      icon: ScanEye,
      tone: 'warning',
      color: 'text-amber-700 dark:text-amber-300',
    },
    {
      key: 'running',
      label: t('Tests in progress'),
      icon: Activity,
      tone: 'info',
      color: 'text-sky-700 dark:text-sky-300',
    },
  ] as const

  return (
    <div className='grid min-w-0 gap-3 @2xl:grid-cols-[minmax(0,5fr)_minmax(0,6fr)]'>
      <section
        aria-label={t('Score distribution')}
        className='bg-card @container/breakdown grid min-w-0 grid-cols-[minmax(6rem,1fr)_minmax(0,2fr)] items-center gap-2 rounded-2xl border p-2 shadow-xs @lg:p-3'
      >
        <Button
          variant='ghost'
          className={cn(
            'h-auto min-w-0 flex-col rounded-xl px-1 py-2 text-xs whitespace-normal',
            selectedStyle
          )}
          aria-label={`${t('Valid combinations')} ${number(valid)} / ${number(total)}`}
          aria-pressed={props.filter === 'valid'}
          onClick={() => props.toggle('valid')}
        >
          <span
            className='bg-muted flex size-20 items-center justify-center rounded-full p-2'
            style={{
              backgroundImage: total
                ? `conic-gradient(${slices.join(',')})`
                : undefined,
            }}
          >
            <span className='bg-card flex size-full flex-col items-center justify-center rounded-full'>
              <strong className='text-xl leading-5 tracking-tight'>
                {number(valid)}
              </strong>
              <span className='text-muted-foreground text-xs'>
                / {number(total)}
              </span>
            </span>
          </span>
          {t('Valid combinations')}
        </Button>
        <div className='min-w-0'>
          <h3 className='mb-1 px-2 text-sm font-semibold'>
            {t('Score distribution')}
          </h3>
          <div className='grid min-w-0 gap-x-2 @md/breakdown:grid-cols-2'>
            {bands.map(({ key, color, label }) => (
              <Button
                key={key}
                size='sm'
                variant='ghost'
                className={cn(
                  'h-auto min-h-7 min-w-0 justify-start gap-2 px-2 py-1 text-start text-xs wrap-anywhere whitespace-normal @md/breakdown:bg-muted/40 @md/breakdown:my-0.5',
                  selectedStyle
                )}
                aria-label={`${label} ${number(counts[key])}`}
                onClick={() => props.toggle(key)}
                aria-pressed={props.filter === key}
              >
                <span
                  className='size-2 shrink-0 rounded-full'
                  aria-hidden
                  style={{ backgroundColor: color }}
                />
                {label}
                <strong className='ms-auto text-sm'>
                  {number(counts[key])}
                </strong>
              </Button>
            ))}
          </div>
        </div>
      </section>
      <div className='grid grid-cols-3 gap-2 @lg:gap-3'>
        {states.map((state) => {
          const Icon = state.icon
          const count = props[state.key]
          return (
            <Button
              key={state.key}
              variant='ghost'
              className={cn(
                'bg-card border-border h-auto min-w-0 flex-col items-start justify-between gap-2 rounded-2xl p-3 text-start whitespace-normal shadow-xs @lg:p-4',
                selectedStyle
              )}
              aria-label={`${state.label} ${number(count)}`}
              aria-pressed={props.filter === state.key}
              onClick={() => props.toggle(state.key)}
            >
              <span className='flex w-full items-center justify-between'>
                <IconBadge tone={count ? state.tone : 'neutral'} size='sm'>
                  <Icon />
                </IconBadge>
                <ListFilter
                  aria-hidden
                  className='text-muted-foreground size-3.5'
                />
              </span>
              <span
                className={cn(
                  'text-2xl font-semibold tracking-tight @lg:text-3xl',
                  count > 0 && state.color
                )}
              >
                {number(count)}
              </span>
              <span className='text-muted-foreground w-full text-xs leading-4 wrap-anywhere'>
                {state.label}
              </span>
            </Button>
          )
        })}
      </div>
    </div>
  )
}
