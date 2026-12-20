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
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { formatQuarantineTime } from '../lib/time'
import type { QuarantineResult } from '../types'
import { HtmlPreview } from './html-preview'

export function ResultCard(props: {
  result: QuarantineResult
  latest: boolean
  canApprove: boolean
  allowAdmission?: boolean
  onInspect: () => void
  onApprove: () => void
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const result = props.result
  return (
    <article
      className='min-w-0 overflow-hidden rounded-xl border'
      aria-label={t('Review result {{time}}', {
        time: formatQuarantineTime(
          result.timestamp,
          i18n.resolvedLanguage || i18n.language
        ),
      })}
    >
      {result.html ? (
        <HtmlPreview
          html={result.html}
          title={t('Restricted HTML preview {{id}}', { id: result.id })}
        />
      ) : (
        <div className='text-muted-foreground bg-muted/30 flex h-52 items-center justify-center px-5 text-center text-sm'>
          {t('No HTML result was returned')}
        </div>
      )}
      <div className='space-y-3 p-4'>
        <div className='flex flex-wrap items-center gap-2'>
          <Badge variant={result.success ? 'outline' : 'destructive'}>
            {result.success ? t('Task completed') : t('Task failed')}
          </Badge>
          {props.latest && (
            <Badge variant='secondary'>{t('Latest result')}</Badge>
          )}
        </div>
        <p className='text-sm font-medium'>
          {formatQuarantineTime(
            result.timestamp,
            i18n.resolvedLanguage || i18n.language
          )}
        </p>
        <p className='text-xs font-medium break-all'>
          {t('Probe model: {{model}} · low', {
            model: result.model || 'gpt-6-astra',
          })}
        </p>
        <div className='text-muted-foreground space-y-1 text-xs'>
          <p>
            {t('Duration: {{seconds}} s', {
              seconds: new Intl.NumberFormat(locale, {
                maximumFractionDigits: 1,
              }).format(result.latency_ms / 1000),
            })}
          </p>
          <p>
            {t('Input {{input}} · output {{output}} tokens', {
              input: formatNumber(result.input_tokens, locale),
              output: formatNumber(result.output_tokens, locale),
            })}
          </p>
        </div>
        {!result.success && (
          <p className='text-xs break-words'>
            {props.allowAdmission === false
              ? t(
                  'This observation failed or returned incomplete HTML. Inspect later results or quarantine the account manually.'
                )
              : t(
                  'This task failed or returned incomplete HTML. Review the next result before admission.'
                )}
          </p>
        )}
        <div className='flex flex-wrap gap-2'>
          <Button
            size='sm'
            variant='outline'
            disabled={!result.html}
            onClick={props.onInspect}
          >
            {t('Inspect result')}
          </Button>
          {props.allowAdmission !== false &&
            (props.latest || result.can_approve === true) && (
              <Button
                size='sm'
                disabled={!props.canApprove}
                onClick={props.onApprove}
              >
                {t('Approve admission')}
              </Button>
            )}
        </div>
      </div>
    </article>
  )
}
