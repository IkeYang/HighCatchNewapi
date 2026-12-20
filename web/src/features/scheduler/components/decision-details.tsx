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

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { Dialog } from '@/components/dialog'
import { Badge } from '@/components/ui/badge'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { schedulerLabel, schedulerOutcomeLabel } from '../lib/labels'
import type {
  CandidateDecision,
  SchedulerEvent,
  SelectionDecision,
  UserOutcome,
} from '../types'

export function RoutingDecisionDetails(props: { decision: SelectionDecision }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const decision = props.decision
  const columns: StaticDataTableColumn<CandidateDecision>[] = [
    {
      id: 'channel',
      header: t('Channel'),
      cell: (candidate) => (
        <div className='max-w-64 min-w-40 break-words whitespace-normal'>
          <p className='font-medium'>
            {candidate.name || t('Removed channel')} · #{candidate.channel_id}
          </p>
          <p className='text-muted-foreground text-xs'>
            {candidate.model || '—'} · {candidate.group || '—'}
          </p>
        </div>
      ),
    },
    {
      id: 'decision',
      header: t('Decision / reason'),
      cell: (candidate) => {
        let label = t('Excluded')
        if (candidate.eligible) label = t('Eligible backup')
        if (candidate.selected) label = t('Selected')
        return (
          <div className='max-w-80 min-w-44 space-y-1 break-words whitespace-normal'>
            <Badge variant={candidate.selected ? 'default' : 'outline'}>
              {label}
            </Badge>
            <p>{schedulerLabel(candidate.reason, t)}</p>
          </div>
        )
      },
    },
    {
      id: 'rate',
      header: t('Procurement rate'),
      cell: (candidate) => (
        <div>
          <p>
            {candidate.rate == null
              ? '—'
              : `${new Intl.NumberFormat(locale, { maximumFractionDigits: 6 }).format(candidate.rate)}×`}
          </p>
          <p className='text-muted-foreground text-xs'>
            {candidate.rate_source === 'manual'
              ? t('Manual rate')
              : schedulerLabel(candidate.rate_source, t)}
          </p>
        </div>
      ),
    },
    {
      id: 'rank',
      header: t('Effective priority / weight'),
      cell: (candidate) =>
        candidate.health
          ? `${formatNumber(candidate.priority, locale)} / ${formatNumber(candidate.weight, locale)}`
          : '—',
    },
    {
      id: 'health',
      header: t('Routing health'),
      cell: (candidate) => (
        <div className='min-w-36 space-y-1 whitespace-normal'>
          <p>{schedulerLabel(candidate.health, t)}</p>
          {candidate.health && (
            <p className='text-muted-foreground text-xs'>
              {t('{{count}} in flight', { count: candidate.in_flight })} /{' '}
              {candidate.max_concurrency || t('No limit')}
            </p>
          )}
        </div>
      ),
    },
  ]
  return (
    <div className='min-w-0 space-y-3'>
      <dl className='grid min-w-0 grid-cols-1 gap-3 text-sm sm:grid-cols-2'>
        <div>
          <dt className='text-muted-foreground'>{t('Selection source')}</dt>
          <dd>{schedulerLabel(decision.selection_source, t)}</dd>
        </div>
        <div>
          <dt className='text-muted-foreground'>
            {t('Session binding state')}
          </dt>
          <dd>{schedulerLabel(decision.binding_state, t)}</dd>
        </div>
        {decision.selection_source !== 'session' && (
          <div>
            <dt className='text-muted-foreground'>{t('Replay eligibility')}</dt>
            <dd>
              {decision.replayable
                ? t('Can retry before response commitment')
                : t('Automatic replay blocked')}{' '}
              · {schedulerLabel(decision.replay_reason, t)}
            </dd>
          </div>
        )}
        {decision.attempt > 0 && (
          <div>
            <dt className='text-muted-foreground'>{t('Attempt')}</dt>
            <dd>{formatNumber(decision.attempt, locale)}</dd>
          </div>
        )}
        {decision.request_id && (
          <div className='min-w-0 sm:col-span-2'>
            <dt className='text-muted-foreground'>{t('Request ID')}</dt>
            <dd className='font-mono text-xs break-all'>
              {decision.request_id}
            </dd>
          </div>
        )}
      </dl>
      {decision.selection_source !== 'session' && (
        <>
          <h4 className='text-sm font-semibold'>
            {t('Candidates at dispatch')}
          </h4>
          <p className='text-muted-foreground text-xs'>
            {t(
              'These are the recorded conditions for this attempt, not the current route preview.'
            )}
          </p>
          <StaticDataTable
            columns={columns}
            data={decision.candidates ?? []}
            getRowKey={(candidate, index) =>
              `${candidate.channel_id}:${candidate.group}:${index}`
            }
            emptyContent={t('No candidate details were recorded')}
            containerProps={{
              role: 'region',
              tabIndex: 0,
              'aria-label': t(
                'Dispatch candidates. Scroll horizontally for all columns.'
              ),
            }}
          />
          {decision.truncated && (
            <p role='status' className='text-muted-foreground text-xs'>
              {t(
                'Candidate details were truncated; the list is not exhaustive.'
              )}
            </p>
          )}
        </>
      )}
    </div>
  )
}

export function SchedulerOutcomeDetails(props: { outcome: UserOutcome }) {
  const { t } = useTranslation()
  const outcome = props.outcome
  return (
    <dl className='grid gap-3 text-sm sm:grid-cols-2'>
      {outcome.request_id && (
        <div className='min-w-0 sm:col-span-2'>
          <dt className='text-muted-foreground'>{t('Request ID')}</dt>
          <dd className='font-mono text-xs break-all'>{outcome.request_id}</dd>
        </div>
      )}
      {outcome.attempt != null && outcome.attempt > 0 && (
        <div>
          <dt className='text-muted-foreground'>{t('Attempt')}</dt>
          <dd>{outcome.attempt}</dd>
        </div>
      )}
      <div>
        <dt className='text-muted-foreground'>{t('User outcome')}</dt>
        <dd>{schedulerOutcomeLabel(outcome.user_outcome, t)}</dd>
      </div>
      <div>
        <dt className='text-muted-foreground'>
          {t('Upstream health outcome')}
        </dt>
        <dd>{schedulerLabel(outcome.health_outcome, t)}</dd>
      </div>
      <div>
        <dt className='text-muted-foreground'>{t('Outcome attribution')}</dt>
        <dd>{schedulerOutcomeLabel(outcome.attribution, t)}</dd>
      </div>
      <div>
        <dt className='text-muted-foreground'>{t('Decision / reason')}</dt>
        <dd className='break-words'>{schedulerLabel(outcome.reason, t)}</dd>
      </div>
      {outcome.response_status && (
        <div>
          <dt className='text-muted-foreground'>{t('Response status')}</dt>
          <dd>{schedulerOutcomeLabel(outcome.response_status, t)}</dd>
        </div>
      )}
      {outcome.end_reason && (
        <div>
          <dt className='text-muted-foreground'>{t('Stream end reason')}</dt>
          <dd>{schedulerOutcomeLabel(outcome.end_reason, t)}</dd>
        </div>
      )}
    </dl>
  )
}

export function SchedulerEventDetails(props: {
  event: SchedulerEvent
  onClose: () => void
}) {
  const { t } = useTranslation()
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) props.onClose()
      }}
      title={t('Scheduling event details')}
      description={`${props.event.channel_name || '—'} · ${props.event.model || '—'} · ${props.event.group || '—'}`}
      contentClassName='sm:max-w-5xl'
      bodyClassName='space-y-5'
    >
      <p className='text-sm'>{schedulerLabel(props.event.reason, t)}</p>
      {props.event.decision && (
        <RoutingDecisionDetails decision={props.event.decision} />
      )}
      {props.event.outcome && (
        <SchedulerOutcomeDetails outcome={props.event.outcome} />
      )}
    </Dialog>
  )
}
