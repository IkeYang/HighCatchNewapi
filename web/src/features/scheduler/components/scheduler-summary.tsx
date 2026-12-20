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

import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { schedulerPercent } from '../lib/labels'
import type { SchedulerSnapshot } from '../types'

export function SchedulerSummary(props: { summary: SchedulerSnapshot['summary'] }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const summary = props.summary
  const completed = summary.successes + summary.failures
  const metrics = [
    { title: t('Enabled channels'), value: `${formatNumber(summary.enabled, locale)} / ${formatNumber(summary.channels, locale)}`, detail: t('Availability is checked for each request') },
    { title: t('In-flight requests'), value: formatNumber(summary.in_flight, locale), detail: t('Live upstream attempts') },
    { title: t('Attempt success rate'), value: schedulerPercent(completed ? summary.successes / completed : null, locale), detail: t('{{success}} succeeded · {{failure}} failed', { success: formatNumber(summary.successes, locale), failure: formatNumber(summary.failures, locale) }) },
    { title: t('Cached input ratio'), value: schedulerPercent(summary.input_tokens > 0 ? summary.cache_token_rate : null, locale), detail: t('{{cached}} cached / {{total}} input tokens', { cached: formatNumber(summary.cache_read_tokens, locale), total: formatNumber(summary.input_tokens, locale) }) },
  ]
  return (
    <div className='grid gap-3 sm:grid-cols-2 xl:grid-cols-4'>
      {metrics.map((metric) => <Card key={metric.title} size='sm'>
        <CardHeader><CardTitle className='text-muted-foreground text-sm font-medium'>{metric.title}</CardTitle></CardHeader>
        <CardContent><p className='text-2xl font-semibold tabular-nums'>{metric.value}</p><p className='text-muted-foreground mt-1 text-xs'>{metric.detail}</p></CardContent>
      </Card>)}
    </div>
  )
}
