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

import { EmptyState } from '@/components/empty-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'

import { formatQuarantineTime } from '../lib/time'
import type { QuarantineUpstream } from '../types'

export function UpstreamList(props: {
  items: QuarantineUpstream[]
  selectedId?: number
  onSelect: (id: number) => void
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const labels = {
    pending: t('Awaiting review'),
    paused: t('Probes paused'),
    admitting: t('Approval in progress'),
    importing: t('Moving into quarantine'),
    approved: t('Admitted to production'),
  }
  if (!props.items.length)
    return (
      <EmptyState
        title={t('No quarantined upstreams')}
        description={t('Add an upstream to start scheduled review tasks.')}
        className='min-h-48'
      />
    )
  return (
    <div
      role='group'
      aria-label={t('Quarantine upstreams')}
      className='grid gap-3 sm:grid-cols-2 xl:grid-cols-3'
    >
      {props.items.map((upstream) => (
        <Button
          key={upstream.id}
          variant='outline'
          aria-pressed={upstream.id === props.selectedId}
          onClick={() => props.onSelect(upstream.id)}
          className='aria-pressed:border-primary aria-pressed:bg-primary/5 h-auto min-w-0 justify-start rounded-xl p-4 text-left whitespace-normal'
        >
          <div className='w-full min-w-0 space-y-2'>
            <div className='flex flex-wrap items-center justify-between gap-2'>
              <span className='font-semibold break-all'>{upstream.name}</span>
              <Badge
                variant={upstream.status === 'approved' ? 'default' : 'outline'}
              >
                {labels[upstream.status]}
              </Badge>
            </div>
            <p className='text-muted-foreground text-xs break-all'>
              {upstream.base_url}
            </p>
            <div className='flex flex-wrap gap-2 text-xs'>
              <span className='font-medium tabular-nums'>
                {upstream.multiplier > 0
                  ? new Intl.NumberFormat(locale, {
                      maximumSignificantDigits: 6,
                    }).format(upstream.multiplier) + '×'
                  : t('Price unavailable')}
              </span>
              <span className='break-all'>{upstream.groups.join(' · ')}</span>
              <span>
                {upstream.protocol === 'responses'
                  ? 'Responses'
                  : 'Chat Completions'}
              </span>
            </div>
            <p className='text-xs'>
              {upstream.in_flight
                ? t('Review task running')
                : t('{{count}} review results', {
                    count: upstream.result_count,
                  })}
            </p>
            {upstream.status === 'pending' && (
              <p className='text-muted-foreground text-xs'>
                {upstream.probe_models?.length === 0
                  ? t('Waiting for an eligible selected model')
                  : t('Next review: {{time}}', {
                      time: upstream.next_probe_at
                        ? formatQuarantineTime(
                            upstream.next_probe_at,
                            i18n.resolvedLanguage || i18n.language
                          )
                        : t('Queued'),
                    })}
              </p>
            )}
            {upstream.channel_id && (
              <p className='text-xs'>
                {t('Production channel #{{id}}', { id: upstream.channel_id })}
              </p>
            )}
          </div>
        </Button>
      ))}
    </div>
  )
}
