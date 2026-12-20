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
import { formatQuarantineTime } from '@/features/quarantine/lib/time'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import type { SchedulerChannel, SoftAdmissionState } from '../types'

export function SoftAdmissionStatus(props: {
  state: SoftAdmissionState
  aggregate?: boolean
}) {
  const { t, i18n } = useTranslation()
  const language = i18n.resolvedLanguage || i18n.language
  const percent = props.state.soft_admission_percent ?? 100
  if (percent >= 100) return null

  return (
    <div className='space-y-1 text-xs'>
      <Badge variant='secondary' className='max-w-full whitespace-normal'>
        {percent === 0 ? t('Automatic soft exit') : t('Admission reduced')}
      </Badge>
      <p>
        {props.aggregate
          ? t('Most restricted model admission: {{percent}}%', {
              percent: formatNumber(percent, toIntlLocale(language)),
            })
          : t('New-session admission: {{percent}}%', {
              percent: formatNumber(percent, toIntlLocale(language)),
            })}
      </p>
      {(props.state.soft_next_recovery_at ?? 0) > 0 && (
        <p className='text-muted-foreground'>
          {t('Earliest admission recovery: {{time}}', {
            time: formatQuarantineTime(
              props.state.soft_next_recovery_at ?? 0,
              language
            ),
          })}
        </p>
      )}
    </div>
  )
}

export function ChannelStabilityStatus(props: { channel: SchedulerChannel }) {
  const { t, i18n } = useTranslation()
  const channel = props.channel
  const bufferActive = (channel.delivery_buffer_ms ?? 0) > 0

  return (
    <div className='max-w-72 space-y-2 text-xs'>
      {channel.policy.mode === 'drain' && (
        <Badge variant='secondary' className='max-w-full whitespace-normal'>
          {t('Manual soft exit')}
        </Badge>
      )}
      <Badge
        variant={bufferActive ? 'secondary' : 'outline'}
        className='max-w-full whitespace-normal'
      >
        {bufferActive
          ? t('1-second delivery buffer')
          : t('No additional buffer')}
      </Badge>
      {bufferActive && (channel.delivery_buffer_until ?? 0) > 0 && (
        <p className='text-muted-foreground'>
          {t('Buffer ends after a quiet period, earliest {{time}}', {
            time: formatQuarantineTime(
              channel.delivery_buffer_until ?? 0,
              i18n.resolvedLanguage || i18n.language
            ),
          })}
        </p>
      )}
      <SoftAdmissionStatus state={channel} aggregate />
    </div>
  )
}
