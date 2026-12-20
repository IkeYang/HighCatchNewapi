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

import { useTranslation } from 'react-i18next'

import { Badge } from '@/components/ui/badge'
import { toIntlLocale } from '@/i18n/languages'

import { schedulerLabel } from '../lib/labels'
import type { IdleProbeState, RoutePlan } from '../types'

export function GroupHealth(props: { plan: RoutePlan }) {
  const { t } = useTranslation()
  const plan = props.plan
  if (!plan.readiness) return null
  const labels = {
    ready: t('Group has recent successful candidates'),
    degraded: t('Group has limited verified backup'),
    unverified: t('Group availability awaits verification'),
    unavailable: t('No eligible channel in this group'),
    observation: t('Native routing; scheduler protection inactive'),
  }
  return (
    <div className='space-y-2 rounded-lg border p-3 text-xs' role='status'>
      <div className='flex flex-wrap items-center gap-2'>
        <Badge
          variant={plan.readiness === 'unavailable' ? 'destructive' : 'outline'}
        >
          {labels[plan.readiness]}
        </Badge>
        <span>
          {t('{{count}} candidates succeeded within 30 minutes', {
            count: plan.healthy_candidates ?? 0,
          })}
        </span>
      </div>
      <p>
        {t(
          'For selected probe models and their groups, the first {{count}} eligible candidates receive a Hi probe after {{minutes}} minutes without user traffic. {{threshold}} consecutive failed probes open the circuit.',
          {
            count: plan.idle_probe_top_n ?? 2,
            minutes: plan.idle_probe_interval_minutes ?? 30,
            threshold: plan.idle_probe_failure_threshold ?? 3,
          }
        )}
      </p>
      <p className='text-muted-foreground'>
        {t(
          'Recent verification is an observation, not a guarantee. Untested channels are never labelled verified.'
        )}
      </p>
    </div>
  )
}

export function IdleProbeStatus(props: { state: IdleProbeState }) {
  const { t, i18n } = useTranslation()
  const state = props.state
  if (
    !state.idle_probe_monitored &&
    !state.idle_probe_last_at &&
    !state.idle_probe_failures &&
    !state.idle_probe_reason
  )
    return null
  const clock = new Intl.DateTimeFormat(
    toIntlLocale(i18n.resolvedLanguage || i18n.language),
    {
      timeZone: 'Asia/Shanghai',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    }
  )
  return (
    <div className='space-y-1 border-t pt-2 text-xs'>
      <p className='font-medium'>{t('Idle health checks (Beijing time)')}</p>
      {state.idle_probe_monitored ||
      state.idle_probe_last_at ||
      state.idle_probe_failures ? (
        <p>
          {t('Consecutive probe failures: {{count}}/{{threshold}}', {
            count: state.idle_probe_failures ?? 0,
            threshold: state.idle_probe_failure_threshold ?? 3,
          })}
        </p>
      ) : null}
      {state.idle_probe_reason && (
        <p className='text-muted-foreground'>
          {schedulerLabel(state.idle_probe_reason, t)}
        </p>
      )}
      {!!state.idle_probe_next_at && (
        <p>
          {t('Earliest probe: {{time}}', {
            time: clock.format(state.idle_probe_next_at * 1000),
          })}
        </p>
      )}
      {!!state.idle_probe_last_at && (
        <p className='text-muted-foreground'>
          {t('Last probe: {{time}}', {
            time: clock.format(state.idle_probe_last_at * 1000),
          })}
        </p>
      )}
    </div>
  )
}
