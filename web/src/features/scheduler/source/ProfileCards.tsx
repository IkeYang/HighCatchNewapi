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
import { Scale, ShieldCheck, Zap } from 'lucide-react'
import { useId } from 'react'
import { useTranslation } from 'react-i18next'

import { Badge } from '@/components/ui/badge'
import { Label } from '@/components/ui/label'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import { cn } from '@/lib/utils'

import { usePoolText } from '../pools/labels'
import {
  channelColors,
  colors,
  pieces,
  useAllocation,
  type Allocation,
  type Profile,
} from './allocation'

type CardsProps = {
  data: Allocation
  pick: (key: Profile) => void
  selected: Profile | ''
  currentCustom?: boolean
  disabled: boolean
}

const icons = {
  original: Scale,
  conservative: ShieldCheck,
  balanced: Scale,
  aggressive: Zap,
}

export function ProfileCards(props: CardsProps) {
  const { t } = useTranslation()
  const { number, pct } = usePoolText()
  const { names, descriptions, legend, amount, percent } = useAllocation()
  const groupID = useId()
  const current = props.data.selected
  const preview = props.data.profiles.filter((p) => p.name !== 'original')
  return (
    <section className='flex min-w-0 flex-col gap-2.5'>
      <header className='flex flex-wrap items-center justify-between gap-2'>
        <h3 className='text-sm font-semibold'>
          {t('Compare three strategies')}
        </h3>
        <span className='text-muted-foreground text-xs'>
          {t('Previewing a strategy does not change traffic.')}
        </span>
      </header>
      <RadioGroup
        aria-label={t('Compare three strategies')}
        value={props.selected}
        disabled={props.disabled}
        onValueChange={(name) => {
          const found = preview.find((p) => p.name === name)
          if (found) props.pick(found.name)
        }}
        className='grid gap-3 lg:grid-cols-3'
      >
        {preview.map((profile) => {
          const Icon = icons[profile.name]
          const chosen = props.selected === profile.name
          const id = groupID + profile.name
          const top = (profile.shares ?? [])
            .map((share, i) => ({
              share,
              i,
              channel: props.data.plan?.lanes[i]?.channel_id,
            }))
            .filter((x) => x.channel && x.share > 1e-9)
            .sort((a, b) => b.share - a.share)
          return (
            <Label
              key={profile.name}
              htmlFor={id}
              className={cn(
                'bg-card flex min-w-0 cursor-pointer flex-col items-stretch gap-3 rounded-xl border p-4 transition-colors hover:border-primary/70',
                chosen &&
                  'border-primary bg-primary/[0.035] ring-primary/15 ring-2'
              )}
            >
              <span className='flex items-center gap-2'>
                <Icon
                  aria-hidden='true'
                  className={cn(
                    'size-4',
                    chosen ? 'text-primary' : 'text-muted-foreground'
                  )}
                />
                <span id={`${id}-title`} className='text-base font-semibold'>
                  {names[profile.name]}
                </span>
                {current === profile.name && (
                  <Badge variant='secondary'>
                    {props.currentCustom ? t('Custom') : t('Configured')}
                  </Badge>
                )}
                <RadioGroupItem
                  className='ml-auto'
                  value={profile.name}
                  id={id}
                  aria-labelledby={`${id}-title`}
                  aria-describedby={`${id}-description`}
                />
              </span>
              <span
                id={`${id}-description`}
                className='text-muted-foreground text-xs leading-relaxed'
              >
                {descriptions[profile.name]}
              </span>
              <span
                className='flex h-2.5 overflow-hidden rounded-md'
                aria-hidden='true'
              >
                {pieces.map((k, i) => (
                  <span
                    key={k}
                    style={{
                      width: `${profile.weights[k]}%`,
                      backgroundColor: colors[i],
                    }}
                  />
                ))}
              </span>
              <span className='flex flex-wrap justify-between gap-1.5 text-xs leading-relaxed'>
                {pieces.map((k, i) => (
                  <span key={k} className='inline-flex items-center gap-1.5'>
                    <span
                      className='size-2 shrink-0 rounded-sm'
                      style={{ backgroundColor: colors[i] }}
                      aria-hidden='true'
                    />
                    <span className='text-muted-foreground'>{legend[k]}</span>
                    <b className='font-semibold tabular-nums'>
                      {pct(profile.weights[k])}
                    </b>
                  </span>
                ))}
              </span>
              {profile.metrics ? (
                <span className='grid grid-cols-3 gap-2 border-t pt-3'>
                  {[
                    [
                      props.data.plan?.pricing_basis === 'sub_rate_5'
                        ? t('Purchase rate')
                        : t('Projected purchase cost'),
                      amount(props.data.plan, profile.metrics.cost),
                    ],
                    [t('Projected intelligence'), pct(profile.metrics.q)],
                    [
                      t('Projected cache hit rate'),
                      props.data.plan?.warnings.includes('cold_lower_bound')
                        ? '—'
                        : pct(profile.metrics.cache),
                    ],
                  ].map(([label, value]) => (
                    <span key={label} className='flex flex-col gap-1.5'>
                      <span className='text-muted-foreground text-[11px] leading-snug'>
                        {label}
                      </span>
                      <span className='text-sm font-semibold tabular-nums'>
                        {value}
                      </span>
                    </span>
                  ))}
                </span>
              ) : (
                <span className='text-muted-foreground border-t pt-3 text-xs'>
                  {t('Waiting for data')}
                </span>
              )}
              {profile.metrics && (
                <span className='mt-auto flex flex-wrap items-center justify-between gap-1.5 text-xs'>
                  <span
                    className='flex flex-wrap items-center gap-2 tabular-nums'
                    title={top
                      .map((x) => `#${x.channel} ${percent(x.share)}`)
                      .join('  ·  ')}
                  >
                    {top.slice(0, 2).map((x) => (
                      <span
                        key={x.channel}
                        className='inline-flex items-center gap-1'
                      >
                        <span
                          className='size-2 rounded-sm'
                          aria-hidden='true'
                          style={{
                            backgroundColor:
                              channelColors[x.i % channelColors.length],
                          }}
                        />
                        <span className='text-muted-foreground'>
                          #{x.channel}
                        </span>
                        <b className='font-semibold'>{percent(x.share)}</b>
                      </span>
                    ))}
                    {top.length > 2 && <span>+{number(top.length - 2)}</span>}
                  </span>
                  <span
                    className='text-muted-foreground'
                    title={`${t('Largest channel')} · ${pct(100 * profile.peak)}`}
                  >
                    {t('Sources')} · {number(profile.sources)}
                  </span>
                </span>
              )}
            </Label>
          )
        })}
      </RadioGroup>
    </section>
  )
}
