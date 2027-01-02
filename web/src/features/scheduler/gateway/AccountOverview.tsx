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
import { Activity, Brain, Database, PieChart, Users } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { IconBadge } from '@/components/ui/icon-badge'
import { Progress } from '@/components/ui/progress'

import { usePoolText } from '../pools/labels'
import type { Row, View } from './types'

export function AccountOverview(
  props: Pick<View, 'rows' | 'sensitive' | 'summary' | 'directory'>
) {
  const { t } = useTranslation()
  const { number, pct } = usePoolText()
  const supported = props.rows.filter((row) => !row.unsupported)
  const scores = supported.flatMap((row) =>
    row.link && row.remote?.latest.score != null
      ? [row.remote.latest.score]
      : []
  )
  const mean = scores.length
    ? (100 * scores.reduce((sum, score) => sum + score, 0)) / scores.length
    : null
  const leader = supported.reduce<Row | undefined>(
    (best, row) =>
      (row.lane?.share ?? -1) > (best?.lane?.share ?? -1) ? row : best,
    undefined
  )
  const peak = leader?.lane ? 100 * leader.lane.share : null
  let topAccount = '—'
  if (peak === 0) topAccount = t('No normal share')
  else if (leader) {
    topAccount = `#${leader.entry.channel_id} ${leader.entry.name}`
  }
  const stats = props.summary?.stats
  const cards = [
    props.sensitive
      ? {
          label: t('Mean valid score'),
          icon: Brain,
          tone: 'bg-teal-500/10 text-teal-700 dark:text-teal-300',
          meter:
            '[&_[data-slot=progress-indicator]]:bg-teal-600 dark:[&_[data-slot=progress-indicator]]:bg-teal-400',
          value: number(mean),
          progress: mean,
          note: props.directory
            ? `${t('Scored accounts')} ${number(scores.length)} / ${number(supported.length)}`
            : t('Waiting for data'),
        }
      : {
          label: t('Accounts'),
          icon: Users,
          tone: 'bg-teal-500/10 text-teal-700 dark:text-teal-300',
          value: number(props.rows.length),
          note: `${t('Model not supported')} ${number(props.rows.length - supported.length)}`,
        },
    {
      label: t('Largest target share'),
      icon: PieChart,
      tone: 'bg-indigo-500/10 text-indigo-700 dark:text-indigo-300',
      meter:
        '[&_[data-slot=progress-indicator]]:bg-indigo-500 dark:[&_[data-slot=progress-indicator]]:bg-indigo-400',
      value: pct(peak),
      progress: peak,
      note: topAccount,
    },
    {
      label: `V7 · ${t('Success rate')}`,
      icon: Activity,
      tone: 'bg-sky-500/10 text-sky-700 dark:text-sky-300',
      meter:
        '[&_[data-slot=progress-indicator]]:bg-sky-600 dark:[&_[data-slot=progress-indicator]]:bg-sky-400',
      value: pct(stats?.final_pct),
      progress: stats?.final_pct,
      note: `${t('Requests')} ${number(stats?.hc?.accepted)} · P95 ${stats?.latency_p95_ms == null ? '—' : `${number(stats.latency_p95_ms)} ms`}`,
    },
    {
      label: `V7 · ${t('Cache')}`,
      icon: Database,
      tone: 'bg-violet-500/10 text-violet-700 dark:text-violet-300',
      meter:
        '[&_[data-slot=progress-indicator]]:bg-violet-500 dark:[&_[data-slot=progress-indicator]]:bg-violet-400',
      value: pct(stats?.cache_pct),
      progress: stats?.cache_pct,
      note: `${t('Cache samples')} ${number(stats?.trusted)} / ${number(stats?.delivered)}`,
    },
  ]
  return (
    <dl className='grid grid-cols-2 gap-2 tabular-nums sm:gap-3 lg:grid-cols-4'>
      {cards.map((card) => (
        <div
          key={card.label}
          className='bg-card flex min-w-0 flex-col gap-1.5 rounded-2xl border p-3 shadow-xs sm:p-4'
        >
          <dt className='text-muted-foreground flex items-center justify-between gap-1.5 text-xs font-medium'>
            {card.label}
            <IconBadge size='stat' className={card.tone}>
              <card.icon />
            </IconBadge>
          </dt>
          <dd className='mt-auto space-y-1.5'>
            <div className='text-xl leading-tight font-semibold tracking-tight sm:text-2xl'>
              {card.value}
            </div>
            <div
              className='text-muted-foreground line-clamp-2 text-xs wrap-anywhere'
              title={card.note}
            >
              {card.note}
            </div>
            {card.progress != null && (
              <Progress
                aria-hidden='true'
                value={card.progress}
                className={card.meter}
              />
            )}
          </dd>
        </div>
      ))}
    </dl>
  )
}
