import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import {
  RoutingDecisionDetails,
  SchedulerOutcomeDetails,
} from '@/features/scheduler/components/decision-details'
import { formatTokens } from '@/lib/format'

import type { PolicyEvent } from './api'
import { policyLabel } from './policy-label'
import { displayedPolicyReason, recoverySummary } from './recovery'

export function PolicyDecisionRecord(props: {
  events: PolicyEvent[] | null
  channelNames?: Record<number, string>
}) {
  const { t } = useTranslation()
  const [selected, setSelected] = useState<PolicyEvent | null>(null)
  const recovery = recoverySummary(props.events ?? undefined)
  return (
    <>
      {recovery && (
        <div className='mb-4 space-y-2'>
          <StatusBadge
            label={t(recovery)}
            variant={
              props.events?.at(-1)?.decision.action === 'success'
                ? 'green'
                : 'orange'
            }
            copyable={false}
          />
          <p className='text-muted-foreground text-sm'>
            {t(
              'Recovery details below show the failed channel, cause, retry decision and final result. Failed attempts before delivery are not added to the customer charge; provider costs may still apply.'
            )}
          </p>
        </div>
      )}
      <ol aria-label={t('Request decision flow')} className='space-y-0 text-sm'>
        {(props.events ?? []).map((event, index) => (
          <li
            key={`${event.attempt}:${event.channel_id ?? 0}:${event.decision.action}:${event.decision.reason}:${event.rule ?? ''}`}
            className='border-border relative ml-3 min-w-0 border-l pb-5 pl-6 last:border-transparent last:pb-1'
          >
            <span
              aria-hidden='true'
              className='border-border bg-background absolute -left-3 flex size-6 items-center justify-center rounded-full border text-xs'
            >
              {index + 1}
            </span>
            <p
              className={
                event.decision.action === 'stop'
                  ? 'font-medium text-amber-700 dark:text-amber-400'
                  : 'font-medium'
              }
            >
              {policyLabel(t, displayedPolicyReason(event, props.events ?? []))}
              {event.channel_id
                ? ` · ${props.channelNames?.[event.channel_id] ?? `#${event.channel_id}`}`
                : ''}
              {event.status && event.decision.action === 'failure'
                ? ` · HTTP ${event.status}`
                : ''}
            </p>
            <p className='text-muted-foreground text-xs break-words'>
              {event.attempt > 0 ? `${t('Attempt')} ${event.attempt} · ` : ''}
              {event.elapsed_ms} ms
              {event.group ? ` · ${event.group}` : ''}
              {event.model ? ` · ${event.model}` : ''}
              {event.rule ? ` · ${event.rule}` : ''}
              {event.status ? ` · HTTP ${event.status}` : ''}
              {event.error_code ? ` · ${event.error_code}` : ''}
            </p>
            {(event.routing || event.outcome) && (
              <Button
                size='sm'
                variant='outline'
                className='mt-2'
                onClick={() => setSelected(event)}
                aria-label={t('View decision details for attempt {{attempt}}', {
                  attempt: event.attempt,
                })}
              >
                {t('View decision details')}
              </Button>
            )}
            {event.diagnostic && (
              <div className='text-muted-foreground mt-1 space-y-1 text-xs break-words'>
                <p>
                  {t('Failure origin')}:{' '}
                  {policyLabel(t, event.diagnostic.origin)}
                </p>
                <p>
                  {t('Error code')}: {event.diagnostic.code} · {t('Error type')}
                  : {event.diagnostic.type}
                </p>
                {event.diagnostic.event && (
                  <p>
                    {t('Failure event')}: {event.diagnostic.event}
                  </p>
                )}
                {event.diagnostic.cancellation && (
                  <p>
                    {t('Cancellation source')}:{' '}
                    {policyLabel(t, event.diagnostic.cancellation)}
                  </p>
                )}
                {event.diagnostic.message_class && (
                  <p>
                    {t('Error classification')}:{' '}
                    {policyLabel(t, event.diagnostic.message_class)}
                  </p>
                )}
                {event.diagnostic.fingerprint && (
                  <p>
                    {t('Error fingerprint')}: {event.diagnostic.fingerprint}
                  </p>
                )}
                {event.diagnostic.details_redacted && (
                  <p>
                    {t(
                      'Raw error details are withheld to protect credentials and request content.'
                    )}
                  </p>
                )}
              </div>
            )}
            {event.delivery && (
              <div className='text-muted-foreground mt-1 space-y-1 text-xs'>
                <p>
                  {event.delivery.phase === 'before_delivery'
                    ? t(
                        'Failure before delivery; buffered events were withheld'
                      )
                    : t(
                        'Output already delivered; automatic switching stopped'
                      )}
                </p>
                {event.delivery.first_content_event && (
                  <p>
                    {t('First deliverable event')}:{' '}
                    {event.delivery.first_content_event}
                  </p>
                )}
                <p>
                  {t('Response Status')}:{' '}
                  {event.delivery.response_status || 'unknown'} ·{' '}
                  {t('End Reason')}: {event.delivery.end_reason || 'unknown'}
                </p>
                <p>
                  {t('Attempt usage')}:{' '}
                  {formatTokens(event.delivery.input_tokens)} /{' '}
                  {formatTokens(event.delivery.output_tokens)} ·{' '}
                  {event.delivery.usage_estimated
                    ? t('Estimated or partial usage')
                    : t('Upstream reported usage')}
                </p>
                {event.delivery.phase === 'after_delivery' && (
                  <p>
                    {t(
                      'Review received output and tool results before retrying to avoid duplicate actions.'
                    )}
                  </p>
                )}
              </div>
            )}
            <p className='text-muted-foreground text-xs'>
              {t('Source')}: {policyLabel(t, event.decision.source)}
              {event.health ? ` · ${policyLabel(t, event.health)}` : ''}
            </p>
          </li>
        ))}
      </ol>
      {selected && (
        <Dialog
          open
          onOpenChange={(open) => {
            if (!open) setSelected(null)
          }}
          title={t('Scheduling event details')}
          contentClassName='sm:max-w-5xl'
          bodyClassName='space-y-5'
        >
          {selected.routing && (
            <RoutingDecisionDetails decision={selected.routing} />
          )}
          {selected.outcome && (
            <SchedulerOutcomeDetails outcome={selected.outcome} />
          )}
        </Dialog>
      )}
    </>
  )
}
