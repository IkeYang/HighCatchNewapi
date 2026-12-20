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
import type { RecoveryState } from '../types'

export function RecoveryStatus(props: { state: RecoveryState; health: string }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  if (props.health !== 'open' && props.health !== 'half_open') {
    return <span className='text-muted-foreground text-xs'>{t('Not in recovery')}</span>
  }
  const state = props.state
  const stage = Math.min(3, Math.max(0, state.recovery_stage ?? 0))
  const blocked = state.recovery_reason === 'recovery_blocked_cheaper' || state.recovery_reason === 'recovery_waiting_cheaper_confirmation'
  const clock = new Intl.DateTimeFormat(locale, { timeZone: 'Asia/Shanghai', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false })
  return <div className='space-y-1 text-xs'>
    <Badge variant='outline'>{t('Recovery checks: {{stage}}/3', { stage })}</Badge>
    {state.recovery_probe_in_flight && <p>{t('Background Hi probe running')}</p>}
    {state.recovery_reason && <p className='text-muted-foreground'>{schedulerLabel(state.recovery_reason, t)}</p>}
    {!blocked && (state.next_probe_at ?? 0) > 0 && <p>{t('Earliest probe: {{time}}', { time: clock.format((state.next_probe_at ?? 0) * 1000) })}</p>}
    {!blocked && !state.recovery_probe_in_flight && !state.next_probe_at && <p className='text-muted-foreground'>{t('Waiting for probe eligibility')}</p>}
    {(state.last_probe_at ?? 0) > 0 && <p className='text-muted-foreground'>{t('Last probe: {{time}}', { time: clock.format((state.last_probe_at ?? 0) * 1000) })}</p>}
  </div>
}
