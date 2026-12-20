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
import { useQuery } from '@tanstack/react-query'
import { ArrowRight } from 'lucide-react'
import { useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatTimestamp } from '@/lib/format'

import { getRoutePlan } from '../api'
import { schedulerLabel } from '../lib/labels'
import type { RouteCandidate, SchedulerChannel } from '../types'
import { SoftAdmissionStatus } from './channel-stability-status'
import { GroupHealth, IdleProbeStatus } from './group-health'
import { ManualProbeButton } from './manual-probe-button'
import { RecoveryStatus } from './recovery-status'
import { SoftExitButton } from './soft-exit-button'

function channelValues(value: string | string[]): string[] {
  return (Array.isArray(value) ? value : value.split(','))
    .map((entry) => entry.trim())
    .filter(Boolean)
}

function RouteCandidateCard(props: {
  candidate: RouteCandidate
  channel?: SchedulerChannel
  canOperate?: boolean
  model: string
  group: string
  onEdit?: (channel: SchedulerChannel) => void
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const candidate = props.candidate
  const channel = props.channel
  let sourceLabel = schedulerLabel(candidate.rate_source, t)
  if (candidate.rate_source === 'manual') sourceLabel = t('Manual rate')
  if (candidate.rate_source === 'unknown') sourceLabel = t('Price unavailable')
  return (
    <Card size='sm' className='min-w-0'>
      <CardHeader>
        <CardTitle className='text-sm break-words'>
          {candidate.name}{' '}
          <span className='text-muted-foreground font-normal'>
            #{candidate.channel_id}
          </span>
        </CardTitle>
        <div className='flex flex-wrap gap-1'>
          <Badge variant='outline'>{schedulerLabel(candidate.health, t)}</Badge>
          <Badge variant='outline'>
            {schedulerLabel(candidate.policy_mode, t)}
          </Badge>
          {candidate.affinity_only && (
            <Badge variant='outline'>{t('Existing sessions only')}</Badge>
          )}
        </div>
      </CardHeader>
      <CardContent className='space-y-2 text-xs'>
        <dl className='grid grid-cols-2 gap-x-3 gap-y-1'>
          <dt className='text-muted-foreground'>{t('Effective priority')}</dt>
          <dd className='text-right font-medium tabular-nums'>
            {formatNumber(candidate.effective_priority, locale)}
          </dd>
          <dt className='text-muted-foreground'>{t('Effective weight')}</dt>
          <dd className='text-right font-medium tabular-nums'>
            {formatNumber(candidate.effective_weight, locale)}
          </dd>
          <dt className='text-muted-foreground'>
            {t('Native priority / weight')}
          </dt>
          <dd className='text-right tabular-nums'>
            {formatNumber(candidate.native_priority, locale)} /{' '}
            {formatNumber(candidate.native_weight, locale)}
          </dd>
          <dt className='text-muted-foreground'>{t('Procurement rate')}</dt>
          <dd className='text-right font-medium tabular-nums'>
            {candidate.rate == null
              ? '—'
              : `${new Intl.NumberFormat(locale, { maximumSignificantDigits: 6 }).format(candidate.rate)}×`}
          </dd>
        </dl>
        <p className='text-muted-foreground'>{sourceLabel}</p>
        {channel && (
          <div className='flex flex-wrap items-center justify-between gap-2 border-t pt-2'>
            <p className='text-muted-foreground'>
              {t(
                'Blank uses the upstream price source. A manual rate overrides it until cleared.'
              )}
            </p>
            <Button
              size='sm'
              variant='outline'
              disabled={
                props.canOperate !== true ||
                channel.status === 4 ||
                !props.onEdit
              }
              onClick={() => {
                if (props.onEdit && channel) props.onEdit(channel)
              }}
            >
              {t('Set manual rate')}
            </Button>
          </div>
        )}
        <p>
          {t('{{count}} in flight', { count: candidate.in_flight })} /{' '}
          {candidate.max_concurrency || t('No limit')}
        </p>
        <p className='border-t pt-2 break-words'>
          {schedulerLabel(candidate.reason, t)}
        </p>
        {(candidate.health === 'open' || candidate.health === 'half_open') && (
          <div className='space-y-2 border-t pt-2'>
            <p className='text-muted-foreground mb-1'>
              {t('Recovery (Beijing time)')}
            </p>
            <RecoveryStatus state={candidate} health={candidate.health} />
            <ManualProbeButton
              channelId={candidate.channel_id}
              model={props.model}
              group={props.group}
              state={candidate}
              canOperate={props.canOperate === true}
            />
          </div>
        )}
        <IdleProbeStatus state={candidate} />
        <SoftAdmissionStatus state={candidate} />
        {props.channel && (
          <SoftExitButton
            channel={props.channel}
            canOperate={props.canOperate === true}
          />
        )}
      </CardContent>
    </Card>
  )
}

export function RouteVisualization(props: {
  channels: SchedulerChannel[]
  autoRefresh: boolean
  userId?: number
  canOperate?: boolean
  onEdit?: (channel: SchedulerChannel) => void
}) {
  const { t } = useTranslation()
  const [model, setModel] = useState('gpt-6-astra')
  const [group, setGroup] = useState('')
  const models = useMemo(
    () =>
      [
        ...new Set(
          props.channels.flatMap((channel) => channelValues(channel.models))
        ),
      ].sort(),
    [props.channels]
  )
  const selectedModel = models.includes(model) ? model : (models[0] ?? '')
  const groups = useMemo(
    () =>
      [
        ...new Set(
          props.channels
            .filter((channel) =>
              channelValues(channel.models).includes(selectedModel)
            )
            .flatMap((channel) => channelValues(channel.groups))
        ),
      ].sort(),
    [props.channels, selectedModel]
  )
  const selectedGroup = groups.includes(group) ? group : (groups[0] ?? '')
  const query = useQuery({
    queryKey: [
      'scheduler',
      props.userId,
      'routes',
      selectedModel,
      selectedGroup,
    ],
    queryFn: ({ signal }) => getRoutePlan(selectedModel, selectedGroup, signal),
    enabled: Boolean(selectedModel && selectedGroup),
    refetchInterval: props.autoRefresh ? 5000 : false,
    retry: false,
    meta: { errorToast: false },
  })
  const plan = query.data
  const routingTiers =
    plan?.groups.filter((tier) => tier.kind !== 'isolated') ?? []
  const isolatedTiers =
    plan?.groups.filter((tier) => tier.kind === 'isolated') ?? []
  const tierLabels = {
    preferred: t('Preferred tier'),
    peer: t('Same-tier candidates'),
    backup: t('Backup tier'),
    isolated: t('Excluded from new-session routing'),
  }

  return (
    <section
      className='space-y-3 rounded-xl border p-4'
      aria-label={t('Route visualization')}
    >
      <div className='flex flex-wrap items-end justify-between gap-3'>
        <div>
          <h3 className='font-semibold'>{t('Route visualization')}</h3>
          <p className='text-muted-foreground mt-1 text-xs'>
            {t(
              'Live server ranking for new sessions; candidates are not reordered by this page.'
            )}
          </p>
        </div>
        <div className='flex max-w-full flex-wrap gap-2'>
          <div className='min-w-0 space-y-1'>
            <Label htmlFor='scheduler-route-model'>{t('Model')}</Label>
            <Select
              value={selectedModel}
              onValueChange={(value) => {
                if (value) {
                  setModel(value)
                  setGroup('')
                }
              }}
              items={models.map((value) => ({ value, label: value }))}
              disabled={!models.length}
            >
              <SelectTrigger
                id='scheduler-route-model'
                className='w-64 max-w-full'
              >
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {models.map((value) => (
                  <SelectItem key={value} value={value}>
                    {value}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className='space-y-1'>
            <Label htmlFor='scheduler-route-group'>{t('Group')}</Label>
            <Select
              value={selectedGroup}
              onValueChange={(value) => {
                if (value) setGroup(value)
              }}
              items={groups.map((value) => ({ value, label: value }))}
              disabled={!groups.length}
            >
              <SelectTrigger id='scheduler-route-group' className='w-40'>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {groups.map((value) => (
                  <SelectItem key={value} value={value}>
                    {value}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
        </div>
      </div>
      {(!selectedModel || !selectedGroup) && (
        <EmptyState
          title={t('No routing models available')}
          className='min-h-32'
        />
      )}
      {selectedModel && selectedGroup && query.isPending && (
        <LoadingState message={t('Loading route plan...')} />
      )}
      {query.isError && !plan && (
        <ErrorState
          title={t('Failed to load route plan')}
          onRetry={() => void query.refetch()}
        />
      )}
      {plan && (
        <>
          <GroupHealth plan={plan} />
          <div className='bg-muted/40 rounded-lg p-3 text-xs'>
            <div className='mb-2 flex flex-wrap items-center justify-between gap-2'>
              <Badge variant='outline'>{schedulerLabel(plan.mode, t)}</Badge>
              <span className='text-muted-foreground'>
                {t('Last refreshed: {{time}}', {
                  time: formatTimestamp(plan.generated_at),
                })}
              </span>
            </div>
            {plan.affinity_first && (
              <p className='font-medium'>
                {t(
                  'Existing healthy sessions follow their binding before this new-session ranking.'
                )}
              </p>
            )}
            {plan.mode === 'auto' && (
              <p className='mt-1'>
                {t(
                  'Automatic mode compares effective priority, then verified rate; weights split only equal tiers.'
                )}
              </p>
            )}
            {plan.mode === 'manual' && (
              <p className='mt-1'>
                {t(
                  'Manual mode compares priorities only. Rates are for reference; weights split the same priority tier.'
                )}
              </p>
            )}
            {plan.mode === 'observe' && (
              <p className='mt-1'>
                {t(
                  'Observation uses native priority order. Native weights are not shown as exact traffic percentages.'
                )}
              </p>
            )}
            <p className='text-muted-foreground mt-1'>
              {t(
                'Preview only: request protocol, capabilities, permissions, live capacity and session bindings are checked again at dispatch.'
              )}
            </p>
            {plan.routing_model && plan.routing_model !== plan.model && (
              <p className='text-muted-foreground mt-1'>
                {t('Routing model: {{model}}', { model: plan.routing_model })}
              </p>
            )}
          </div>
          {query.isError && (
            <Alert variant='destructive'>
              <AlertDescription>
                {t('Route refresh failed. The last received plan is shown.')}
              </AlertDescription>
            </Alert>
          )}
          {plan.groups.length === 0 && (
            <EmptyState
              title={t('No routing candidates for this selection')}
              className='min-h-32'
            />
          )}
          {routingTiers.length > 0 && (
            <div
              role='region'
              aria-label={t(
                'New-session routing flow. Scroll horizontally to see more tiers.'
              )}
              tabIndex={0}
              className='focus-visible:outline-ring w-full min-w-0 overflow-x-auto rounded-lg pb-3 focus-visible:outline-2 focus-visible:outline-offset-2'
            >
              <ol className='flex w-max min-w-full items-start gap-3'>
                {routingTiers.map((tier, index) => (
                  <li
                    key={`${tier.kind}:${tier.rank}`}
                    className='flex shrink-0 items-start gap-3'
                  >
                    {index > 0 && (
                      <ArrowRight
                        aria-hidden='true'
                        className='text-muted-foreground mt-4 size-5 shrink-0'
                      />
                    )}
                    <div className='bg-muted/20 w-56 shrink-0 rounded-xl border p-3'>
                      <div className='mb-3 flex flex-wrap items-center gap-2'>
                        <Badge
                          variant={
                            tier.kind === 'preferred' ? 'default' : 'outline'
                          }
                        >
                          {tierLabels[tier.kind]}
                        </Badge>
                        <span className='text-muted-foreground text-xs'>
                          {t('Tier {{rank}}', { rank: tier.rank })}
                        </span>
                        {tier.candidates.length > 1 && (
                          <span className='text-muted-foreground text-xs'>
                            {t(
                              'Candidates in this tier share selection by weight'
                            )}
                          </span>
                        )}
                      </div>
                      <div className='flex flex-col gap-3'>
                        {tier.candidates.map((candidate) => (
                          <RouteCandidateCard
                            key={candidate.channel_id}
                            candidate={candidate}
                            channel={props.channels.find(
                              (entry) => entry.id === candidate.channel_id
                            )}
                            canOperate={props.canOperate}
                            model={selectedModel}
                            group={selectedGroup}
                            onEdit={props.onEdit}
                          />
                        ))}
                      </div>
                    </div>
                  </li>
                ))}
              </ol>
            </div>
          )}
          {isolatedTiers.map((tier) => (
            <div
              key={`${tier.kind}:${tier.rank}`}
              role='region'
              aria-label={t('Excluded from new-session routing')}
              className='w-full rounded-xl border border-dashed p-3'
            >
              <Badge variant='outline' className='mb-3'>
                {tierLabels.isolated}
              </Badge>
              <div className='grid gap-3 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4'>
                {tier.candidates.map((candidate) => (
                  <RouteCandidateCard
                    key={candidate.channel_id}
                    candidate={candidate}
                    channel={props.channels.find(
                      (entry) => entry.id === candidate.channel_id
                    )}
                    canOperate={props.canOperate}
                    model={selectedModel}
                    group={selectedGroup}
                    onEdit={props.onEdit}
                  />
                ))}
              </div>
            </div>
          ))}
        </>
      )}
    </section>
  )
}
