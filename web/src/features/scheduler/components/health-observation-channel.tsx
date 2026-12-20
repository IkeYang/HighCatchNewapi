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
import { Button } from '@/components/ui/button'
import { formatQuarantineTime } from '@/features/quarantine/lib/time'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import type { HealthObservationChannel } from '../health-observation-types'
import { healthObservationReason } from '../lib/health-observation'
import type { SchedulerChannel } from '../types'
import { ChannelStabilityStatus } from './channel-stability-status'
import { SoftExitButton } from './soft-exit-button'

export function HealthObservationChannelCard(props: {
  channel: HealthObservationChannel
  routingChannel?: SchedulerChannel
  canSoftExit?: boolean
  canProbe: boolean
  canQuarantine: boolean
  submitting: boolean
  unavailableReason: string
  onProbe: () => void
  onQuarantine: () => void
}) {
  const { t, i18n } = useTranslation()
  const channel = props.channel
  const language = i18n.resolvedLanguage || i18n.language
  const locale = toIntlLocale(language)
  const reason = channel.unavailable_reason || props.unavailableReason
  let status = t('Waiting for next probe')
  if (channel.last_result)
    status = healthObservationReason(channel.last_result.reason, t)
  if (channel.queued) status = t('Queued')
  if (channel.in_flight) status = t('Health probe running')

  return (
    <article
      className='min-w-0 space-y-3 rounded-xl border p-4'
      aria-label={t('Observed account {{name}}', { name: channel.name })}
    >
      <div className='flex flex-wrap items-center justify-between gap-2'>
        <h3 className='min-w-0 text-sm font-semibold break-all'>
          {channel.name}
        </h3>
        <Badge variant='secondary'>
          {t('Scheduling rank {{rank}}', {
            rank: formatNumber(channel.rank, locale),
          })}
        </Badge>
      </div>
      <p className='text-muted-foreground text-xs break-all'>
        #{channel.channel_id} · {channel.models.join(', ')} ·{' '}
        {channel.groups.join(', ')}
      </p>
      <Badge
        variant={
          channel.last_result?.success === false &&
          !channel.in_flight &&
          !channel.queued
            ? 'destructive'
            : 'outline'
        }
      >
        {status}
      </Badge>
      <dl className='space-y-1 text-xs'>
        <div className='flex flex-wrap justify-between gap-x-3'>
          <dt>{t('Last health probe')}</dt>
          <dd>{formatQuarantineTime(channel.last_probe_at, language)}</dd>
        </div>
        <div className='flex flex-wrap justify-between gap-x-3'>
          <dt>{t('Next health probe')}</dt>
          <dd>
            {channel.next_probe_at
              ? formatQuarantineTime(channel.next_probe_at, language)
              : '—'}
          </dd>
        </div>
      </dl>
      {reason && (
        <p className='text-muted-foreground text-xs' role='status'>
          {healthObservationReason(reason, t)}
        </p>
      )}
      <div className='flex flex-wrap gap-2'>
        {props.routingChannel && (
          <SoftExitButton
            channel={props.routingChannel}
            canOperate={props.canSoftExit === true}
          />
        )}
        <Button
          size='sm'
          disabled={
            !props.canProbe ||
            props.submitting ||
            channel.in_flight ||
            channel.queued ||
            Boolean(reason)
          }
          aria-label={t('Probe {{name}} now', { name: channel.name })}
          onClick={props.onProbe}
        >
          {props.submitting ? t('Submitting...') : t('Run health probe now')}
        </Button>
        <Button
          size='sm'
          variant='outline'
          disabled={!props.canQuarantine}
          aria-label={t('Quarantine {{name}}', { name: channel.name })}
          onClick={props.onQuarantine}
        >
          {t('Move to quarantine')}
        </Button>
      </div>
      {props.routingChannel && (
        <ChannelStabilityStatus channel={props.routingChannel} />
      )}
    </article>
  )
}
