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
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { getServerErrorMessage } from '@/lib/server-error-message'

import {
  getHealthObservation,
  quarantineObservedChannel,
  requestHealthObservationProbe,
  setHealthObservationInterval,
} from '../api'
import type { HealthObservationChannel } from '../health-observation-types'
import { healthObservationReason } from '../lib/health-observation'
import type { SchedulerChannel } from '../types'
import { HealthObservationChannelCard } from './health-observation-channel'
import { HealthObservationGallery } from './health-observation-gallery'
import { HealthObservationSettings } from './health-observation-settings'

export function HealthObservation(props: {
  userId?: number
  autoRefresh: boolean
  canOperate: boolean
  canQuarantine: boolean
  channels?: SchedulerChannel[]
}) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const [quarantining, setQuarantining] =
    useState<HealthObservationChannel | null>(null)
  const query = useQuery({
    queryKey: ['scheduler', props.userId, 'health-observation'],
    queryFn: ({ signal }) => getHealthObservation(signal),
    refetchInterval: props.autoRefresh ? 5000 : false,
    retry: false,
    meta: { errorToast: false },
  })
  const probe = useMutation({
    mutationFn: requestHealthObservationProbe,
    meta: { errorToast: false },
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['scheduler'] })
      toast.success(t('Health probe queued'))
    },
  })
  const quarantine = useMutation({
    mutationFn: quarantineObservedChannel,
    meta: { errorToast: false },
    onSuccess: async () => {
      await Promise.all([
        client.invalidateQueries({ queryKey: ['scheduler'] }),
        client.invalidateQueries({ queryKey: ['channels'] }),
        client.invalidateQueries({ queryKey: ['quarantine'] }),
      ])
      setQuarantining(null)
      toast.success(t('Channel moved to quarantine'))
    },
  })
  const settings = useMutation({
    mutationFn: setHealthObservationInterval,
    meta: { errorToast: false },
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['scheduler'] })
    },
  })
  const data = query.data
  if (!data) {
    if (query.isError)
      return (
        <ErrorState
          title={t('Failed to load health observation')}
          onRetry={() => void query.refetch()}
        />
      )
    return <LoadingState message={t('Loading health observation...')} />
  }
  const canOperate = props.canOperate && !query.isError
  const canQuarantine = props.canQuarantine && !query.isError
  const unavailable =
    data.unavailable_reason ||
    (data.probe_models.length ? '' : 'probe_models_empty')
  const confirmationValid =
    canQuarantine &&
    data.channels.some(
      (channel) => channel.channel_id === quarantining?.channel_id
    )
  const latestIds = new Set(
    data.channels.flatMap((channel) =>
      channel.last_result ? [channel.last_result.id] : []
    )
  )

  return (
    <section
      className='space-y-5'
      aria-label={t('Scheduling pool health observation')}
    >
      <div className='space-y-4 rounded-xl border p-4'>
        <h2 className='text-base font-semibold'>
          {t('Scheduling pool health observation')}
        </h2>
        <p className='text-muted-foreground text-sm'>
          {t(
            'Observe the current top {{count}} eligible accounts with the quarantine Musk bicycle HTML task and low reasoning. The default interval is 120 minutes.',
            { count: data.top_n }
          )}
        </p>
        <p className='text-muted-foreground text-xs'>
          {t(
            'Probes may incur upstream charges and never charge customer quota. Observation alone does not move an account into quarantine.'
          )}
        </p>
        <HealthObservationSettings
          intervalSeconds={data.interval_seconds}
          disabled={!canOperate || settings.isPending}
          onSave={(seconds) => settings.mutateAsync(seconds)}
        />
        <p className='text-muted-foreground text-xs'>
          {t(
            'Probe models use the shared selection above. Times are shown in Beijing time (Asia/Shanghai).'
          )}
        </p>
      </div>
      {query.isError && (
        <Alert variant='destructive'>
          <AlertDescription>
            {t(
              'Refresh failed. Showing the last received snapshot; editing is disabled until refresh succeeds.'
            )}
          </AlertDescription>
        </Alert>
      )}
      {unavailable && (
        <Alert>
          <AlertDescription>
            {healthObservationReason(unavailable, t)}
          </AlertDescription>
        </Alert>
      )}
      {probe.isError && (
        <Alert variant='destructive'>
          <AlertDescription>
            {getServerErrorMessage(
              probe.error,
              t('Failed to queue health probe')
            )}
          </AlertDescription>
        </Alert>
      )}
      {!data.channels.length && (
        <EmptyState
          title={t('No eligible accounts to observe')}
          description={t(
            'The observation pool follows current scheduling eligibility and rank.'
          )}
          className='min-h-40'
        />
      )}
      <div className='grid gap-4 md:grid-cols-2 xl:grid-cols-3'>
        {data.channels.map((channel) => (
          <HealthObservationChannelCard
            key={channel.channel_id}
            channel={channel}
            routingChannel={props.channels?.find(
              (entry) => entry.id === channel.channel_id
            )}
            canSoftExit={canOperate && !quarantine.isPending}
            canProbe={canOperate && !probe.isPending && !quarantine.isPending}
            canQuarantine={canQuarantine && !quarantine.isPending}
            unavailableReason={unavailable}
            submitting={
              probe.isPending && probe.variables === channel.channel_id
            }
            onProbe={() => probe.mutate(channel.channel_id)}
            onQuarantine={() => {
              quarantine.reset()
              setQuarantining(channel)
            }}
          />
        ))}
      </div>
      <HealthObservationGallery results={data.results} latestIds={latestIds} />
      {quarantining && (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open && !quarantine.isPending) setQuarantining(null)
          }}
          title={t('Move {{name}} to quarantine?', {
            name: quarantining.name,
          })}
          desc={t(
            'Move this account into quarantine while preserving its configuration and ID. Manual approval is required to return it to production.'
          )}
          confirmText={t('Move to quarantine')}
          destructive
          isLoading={quarantine.isPending}
          disabled={!confirmationValid}
          handleConfirm={() => {
            if (confirmationValid) quarantine.mutate(quarantining.channel_id)
          }}
        >
          {!confirmationValid && (
            <p role='status' className='text-destructive text-sm'>
              {t(
                'This account is no longer available for this action. Refresh its status before continuing.'
              )}
            </p>
          )}
          {quarantine.isError && (
            <Alert variant='destructive'>
              <AlertDescription>
                {getServerErrorMessage(
                  quarantine.error,
                  t('Could not move channel. Refresh its status and retry.')
                )}
              </AlertDescription>
            </Alert>
          )}
        </ConfirmDialog>
      )}
    </section>
  )
}
