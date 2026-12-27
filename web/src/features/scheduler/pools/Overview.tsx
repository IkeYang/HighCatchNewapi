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
import { ArrowDownRight, ArrowUpRight, Info, MoveRight } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { cn } from '@/lib/utils'

import { Binding } from './Binding'
import { ChannelTable } from './ChannelTable'
import { Pick, State } from './Fields'
import { usePoolText } from './labels'
import type { Panel } from './types'

export function Overview(
  props: Panel & { window: string; setWindow: (v: string) => void }
) {
  const { t } = useTranslation()
  const { pct, number, money, word, clock } = usePoolText()
  const summary = props.summary
  const plan = summary?.plan
  const stats = summary?.stats
  const prior = summary?.previous
  const cfg = props.pool
  const goal = plan?.rules.thresholds ?? cfg.defaults.thresholds
  const check =
    !cfg.binding ||
    !cfg.token_valid ||
    !props.modelSettings?.current ||
    !plan?.plan ||
    !cfg.last_request_at
  if (!cfg.binding || !props.model) return <Binding {...props} />
  if (!stats || !prior) {
    return <LoadingState message={t('Loading scheduler...')} />
  }
  const metric = plan?.plan?.metrics
  const tiles = [
    {
      label: t('Complete delivery'),
      value: pct(stats.final_pct),
      sub: `${number(stats.delivered)} / ${number(stats.accepted)}`,
      goal: pct(goal.final_pct),
      hint: t(
        'Completed deliveries divided by accepted requests with a known outcome.'
      ),
      current: stats.final_pct,
      prior: prior.final_pct,
    },
    {
      label: t('Gross profit'),
      value: money(stats.margin_micros, plan?.currency),
      sub:
        stats.margin_micros == null
          ? `${t('Unsettled attempts')} · ${number(stats.unsettled)}`
          : `${t('Margin')} · ${pct(stats.margin_pct)}`,
      hint: t(
        'Net revenue less confirmed procurement. Probes are shown separately.'
      ),
      current: stats.margin_micros,
      prior: prior.margin_micros,
    },
    {
      label: t('Rolling cache · 60 min'),
      value: pct(stats.rolling_60m_pct),
      sub: word(stats.rolling_scope),
      goal: pct(goal.cache_pct),
      hint: t(
        'Cached input tokens divided by trusted input tokens across this pool in the last hour.'
      ),
    },
    {
      label: t('Expected quality'),
      value: pct(metric?.q),
      goal: pct(goal.q_pct),
      sub: `${t('Valid rounds')} · ${number(
        plan?.lanes.reduce((sum, l) => sum + l.quality_n, 0)
      )}`,
      hint: t(
        'Plan-weighted pass rate. Unknown evidence is excluded from normal selection.'
      ),
    },
    {
      label: t('First attempt'),
      value: pct(stats.first_pct),
      sub: `${number(stats.first_ok)} / ${number(stats.first_judged)}`,
      goal: pct(goal.first_pct),
      hint: t('Requests completed on their first actual dispatch.'),
      current: stats.first_pct,
      prior: prior.first_pct,
    },
    {
      label: t('Abnormal traffic'),
      value: number(stats.sse_interrupted + stats.no_dispatch),
      sub: `${t('Without dispatch')} · ${number(stats.no_dispatch)}`,
      hint: t('Interrupted streams and requests without an upstream dispatch.'),
    },
  ]
  const notices = [
    stats.freeze_reason,
    stats.decision === 'loss' ? 'loss' : '',
    stats.decision === 'no_route' ? 'no_route' : '',
    ...(plan?.warnings ?? []),
    ...(plan?.plan?.alerts ?? []),
  ].filter(Boolean)
  const newest = cfg.catalog.find(
    (c) => c.channel_id === stats.selected_channel_id
  )
  return (
    <div className='flex min-w-0 flex-col gap-4'>
      {check && <Binding {...props} />}
      <div className='flex flex-wrap items-center justify-between gap-2'>
        <div className='flex min-w-0 flex-wrap items-center gap-2'>
          <h3 className='font-semibold'>{t('Performance')}</h3>
          <State value={plan?.status ?? 'waiting'} />
          <span className='text-muted-foreground text-xs'>
            {word(stats.scope)} · {t('Usage coverage')}{' '}
            {pct(stats.usage_coverage_pct)} · {clock(stats.until)} UTC+8
          </span>
        </div>
        <Pick
          compact
          label={t('Time range')}
          value={props.window}
          items={[
            { value: '60m', label: t('Last hour') },
            { value: 'today', label: t('Today') },
            { value: '7d', label: t('Last 7 days') },
          ]}
          onChange={props.setWindow}
        />
      </div>
      <div className='bg-card grid min-w-0 grid-cols-2 overflow-hidden rounded-xl border sm:grid-cols-3 2xl:grid-cols-6'>
        {tiles.map((item) => {
          const delta =
            item.current != null && item.prior != null
              ? item.current - item.prior
              : 0
          const Trend = delta > 0 ? ArrowUpRight : ArrowDownRight
          return (
            <article
              key={item.label}
              className='flex min-w-0 flex-col gap-2 border-e border-b p-3 last:border-e-0 sm:p-4'
            >
              <div className='text-muted-foreground flex items-center gap-1 text-xs'>
                <span>{item.label}</span>
                <Tooltip>
                  <TooltipTrigger
                    render={
                      <Button
                        size='icon'
                        className='size-5'
                        variant='ghost'
                        aria-label={item.label}
                      />
                    }
                  >
                    <Info aria-hidden='true' />
                  </TooltipTrigger>
                  <TooltipContent className='max-w-60'>
                    {item.hint}
                  </TooltipContent>
                </Tooltip>
              </div>
              <div className='flex min-w-0 flex-wrap items-baseline gap-1.5'>
                <strong className='text-xl font-semibold tracking-tight break-all tabular-nums sm:text-2xl'>
                  {item.value}
                </strong>
                {delta !== 0 && (
                  <span className='text-muted-foreground inline-flex items-center gap-0.5 text-xs'>
                    <Trend aria-hidden='true' className='size-3' />
                    {item.label === t('Gross profit')
                      ? money(delta, plan?.currency)
                      : `${number(delta)} pp`}
                  </span>
                )}
              </div>
              <div className='text-muted-foreground flex flex-wrap gap-1 text-[11px] leading-relaxed tabular-nums'>
                {item.sub}
                {item.goal && (
                  <span>
                    · {t('Target')} {item.goal}
                  </span>
                )}
              </div>
            </article>
          )
        })}
      </div>
      {notices.length > 0 && (
        <Alert variant={stats.decision === 'loss' ? 'destructive' : 'default'}>
          <AlertDescription className='flex flex-wrap items-center justify-between gap-2'>
            <span>{[...new Set(notices)].map((v) => word(v)).join(' · ')}</span>
            <Button
              size='sm'
              variant='outline'
              onClick={() => props.change({ tab: 'recovery' })}
            >
              {t('Review incidents')}
              <MoveRight aria-hidden='true' />
            </Button>
          </AlertDescription>
        </Alert>
      )}
      {props.route.pool === 'K' && (
        <div className='bg-muted/45 flex flex-wrap items-center gap-x-6 gap-y-2 rounded-lg px-4 py-3 text-xs'>
          <span>
            {t('Customers')} · {number(stats.customers)}
          </span>
          <span>
            {t('Worst exposure')} · {pct(stats.worst_exposure_pct)}
          </span>
          <span
            className={cn(
              stats.exposed_users_over_limit > 0 && 'text-destructive'
            )}
          >
            {t('Above limit')} · {number(stats.exposed_users_over_limit)}
          </span>
        </div>
      )}
      <ChannelTable {...props} />
      <div className='text-muted-foreground flex flex-wrap items-center gap-x-4 gap-y-2 text-xs'>
        <span>
          {t('Last delivery')} · {newest?.name ?? '—'}
        </span>
        <State value={stats.decision} />
        <span>
          {t('Bound sessions')} · {number(stats.bound)}
        </span>
        <span>
          {t('First token P95')} · {number(stats.ttft_p95_ms)} ms
        </span>
        <span>
          {t('Attempts per delivery')} · {number(stats.attempts_per_delivery)}
        </span>
        <span>
          {t('Plan updated')} · {clock(plan?.data_as_of)} UTC+8
        </span>
        <Button
          variant='link'
          size='sm'
          onClick={() => props.change({ tab: 'history' })}
        >
          {t('View decisions')}
        </Button>
      </div>
    </div>
  )
}
