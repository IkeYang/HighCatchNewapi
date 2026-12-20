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
import {
  useIsMutating,
  useMutation,
  useQueryClient,
} from '@tanstack/react-query'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { restoreChannelAdmission, setChannelSoftExit } from '../api'
import type { SchedulerChannel, SoftAdmissionState } from '../types'

function admissionRestricted(
  state: SoftAdmissionState & { health?: string }
): boolean {
  return (
    (state.soft_admission_percent ?? 100) < 100 ||
    state.health === 'open' ||
    state.health === 'half_open'
  )
}

export function SoftExitButton(props: {
  channel: Pick<
    SchedulerChannel,
    | 'id'
    | 'name'
    | 'status'
    | 'policy'
    | 'health'
    | 'soft_admission_percent'
    | 'model_stats'
  >
  canOperate: boolean
}) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const [confirming, setConfirming] = useState(false)
  const restoreHintId = useId()
  const mutationKey = ['scheduler', 'soft-exit', props.channel.id]
  const pending = useIsMutating({ mutationKey }) > 0
  const draining = props.channel.policy.mode === 'drain'
  const restoreNeeded =
    draining ||
    admissionRestricted(props.channel) ||
    props.channel.model_stats?.some(admissionRestricted) === true
  const available =
    props.canOperate &&
    props.channel.status === 1 &&
    props.channel.policy.mode !== 'paused'
  const confirmationValid = available && !draining
  const mutation = useMutation({
    mutationKey,
    mutationFn: (action: 'exit' | 'restore') => {
      if (action === 'restore') return restoreChannelAdmission(props.channel.id)
      return setChannelSoftExit(props.channel.id, true)
    },
    meta: { errorToast: false },
    onSuccess: async (_version, action) => {
      setConfirming(false)
      toast.success(
        action === 'restore'
          ? t(
              'Full scheduling restored. New failures can trigger protection again.'
            )
          : t('Soft exit enabled')
      )
      await client.invalidateQueries({ queryKey: ['scheduler'] })
    },
    onError: (error, action) => {
      if (action === 'restore') {
        toast.error(
          getServerErrorMessage(
            error,
            t('Could not restore full scheduling. Please retry.')
          )
        )
      }
    },
  })
  return (
    <>
      <div className='max-w-full min-w-0 space-y-1'>
        <div className='flex flex-wrap items-start gap-2'>
          {restoreNeeded && (
            <Button
              size='sm'
              className='h-auto min-h-7 max-w-full whitespace-normal'
              disabled={!available || pending}
              aria-label={t('Restore full scheduling for {{name}}', {
                name: props.channel.name,
              })}
              aria-describedby={restoreHintId}
              onClick={() => {
                if (!available || client.isMutating({ mutationKey }) > 0) return
                mutation.reset()
                mutation.mutate('restore')
              }}
            >
              {pending ? t('Saving...') : t('Restore full scheduling')}
            </Button>
          )}
          {!draining && (
            <Button
              size='sm'
              variant='outline'
              className='h-auto min-h-7 max-w-full whitespace-normal'
              disabled={!available || pending}
              aria-label={t('Soft exit {{name}}', { name: props.channel.name })}
              onClick={() => {
                if (!available || client.isMutating({ mutationKey }) > 0) return
                mutation.reset()
                setConfirming(true)
              }}
            >
              {pending ? t('Saving...') : t('Soft exit')}
            </Button>
          )}
        </div>
        {restoreNeeded && (
          <p
            id={restoreHintId}
            className='text-muted-foreground max-w-64 text-xs'
          >
            {t(
              'Restores 100% new-session admission for all models and groups. New failures can trigger protection again.'
            )}
          </p>
        )}
      </div>
      {confirming && (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open && !pending) setConfirming(false)
          }}
          title={t('Soft exit {{name}}?', { name: props.channel.name })}
          desc={t(
            'Stop accepting new sessions. Existing sessions stay on this channel while it remains enabled and compatible.'
          )}
          confirmText={t('Soft exit')}
          isLoading={pending}
          disabled={!confirmationValid}
          handleConfirm={() => {
            if (confirmationValid && client.isMutating({ mutationKey }) === 0) {
              mutation.mutate('exit')
            }
          }}
        >
          {!confirmationValid && (
            <p role='status' className='text-destructive text-sm'>
              {t(
                'This account is no longer available for this action. Refresh its status before continuing.'
              )}
            </p>
          )}
          {mutation.isError && (
            <Alert variant='destructive'>
              <AlertDescription>
                {getServerErrorMessage(
                  mutation.error,
                  t('Could not update soft exit. Please retry.')
                )}
              </AlertDescription>
            </Alert>
          )}
        </ConfirmDialog>
      )}
    </>
  )
}
