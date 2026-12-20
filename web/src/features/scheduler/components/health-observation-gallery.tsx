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
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { Dialog } from '@/components/dialog'
import { EmptyState } from '@/components/empty-state'
import { Button } from '@/components/ui/button'
import { HtmlPreview } from '@/features/quarantine/components/html-preview'
import { ResultCard } from '@/features/quarantine/components/result-card'
import { formatQuarantineTime } from '@/features/quarantine/lib/time'

import type { HealthObservationResult } from '../health-observation-types'
import { healthObservationReason } from '../lib/health-observation'

export function HealthObservationGallery(props: {
  results: HealthObservationResult[]
  latestIds: Set<string>
}) {
  const { t, i18n } = useTranslation()
  const [inspecting, setInspecting] = useState<HealthObservationResult | null>(
    null
  )
  const [showSource, setShowSource] = useState(false)
  return (
    <section className='space-y-4' aria-label={t('Health observation results')}>
      <h3 className='text-base font-semibold'>
        {t('Health observation results')}
      </h3>
      <p className='text-muted-foreground text-xs'>
        {t(
          'Previews support HTML, CSS and SVG animation. Scripts and network access are disabled; JavaScript-only output may appear blank. Inspect original source when needed.'
        )}
      </p>
      {!props.results.length && (
        <EmptyState
          title={t('No health observation results yet')}
          description={t(
            'Run a probe now or wait for the next scheduled observation.'
          )}
          className='min-h-40'
        />
      )}
      <div className='grid gap-4 md:grid-cols-2 xl:grid-cols-3'>
        {props.results.map((result) => (
          <div key={result.id} className='min-w-0 space-y-2'>
            <h4 className='text-sm font-medium break-all'>
              {result.channel_name} · #{result.channel_id}
            </h4>
            <ResultCard
              result={result}
              latest={props.latestIds.has(result.id)}
              canApprove={false}
              allowAdmission={false}
              onInspect={() => {
                setInspecting(result)
                setShowSource(false)
              }}
              onApprove={() => {}}
            />
            {!result.success && (
              <p className='text-destructive text-xs'>
                {healthObservationReason(result.reason, t)}
              </p>
            )}
          </div>
        ))}
      </div>
      {inspecting && (
        <Dialog
          open
          onOpenChange={(open) => {
            if (!open) setInspecting(null)
          }}
          title={t('Review result {{time}}', {
            time: formatQuarantineTime(
              inspecting.timestamp,
              i18n.resolvedLanguage || i18n.language
            ),
          })}
          description={inspecting.channel_name}
          contentClassName='sm:max-w-5xl'
          footer={
            <>
              <CopyButton
                value={inspecting.html ?? ''}
                size='sm'
                variant='outline'
                aria-label={t('Copy original HTML')}
              >
                {t('Copy original HTML')}
              </CopyButton>
              <Button
                variant='outline'
                onClick={() => setShowSource((value) => !value)}
              >
                {showSource ? t('Show preview') : t('Show original source')}
              </Button>
              <Button onClick={() => setInspecting(null)}>{t('Close')}</Button>
            </>
          }
        >
          {showSource ? (
            <pre
              tabIndex={0}
              aria-label={t('Original HTML source')}
              className='bg-muted/30 max-h-[60vh] overflow-auto rounded-lg border p-4 text-xs break-all whitespace-pre-wrap'
            >
              {inspecting.html}
            </pre>
          ) : (
            <HtmlPreview
              html={inspecting.html ?? ''}
              title={t('Expanded restricted HTML preview')}
              expanded
            />
          )}
        </Dialog>
      )}
    </section>
  )
}
