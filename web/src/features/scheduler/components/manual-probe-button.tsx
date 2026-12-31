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
import { useTranslation } from 'react-i18next'

import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { useStatus } from '@/hooks/use-status'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { requestChannelProbe } from '../api'
import type { RecoveryState } from '../types'

export function ManualProbeButton(props: {
  channelId: number
  model: string
  group: string
  state: RecoveryState
  canOperate: boolean
}) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const { status } = useStatus()
  const mutationKey = [
    'scheduler',
    'manual-probe',
    props.channelId,
    props.model,
    props.group,
  ]
  const pending = useIsMutating({ mutationKey }) > 0
  const mutation = useMutation({
    mutationKey,
    mutationFn: () =>
      requestChannelProbe(props.channelId, props.model, props.group),
    onSuccess: () => client.invalidateQueries({ queryKey: ['scheduler'] }),
    meta: { errorToast: false },
  })
  if (status?.scheduler_probes_disabled) {
    return (
      <p className='text-muted-foreground text-xs'>
        {t('Paid probes are disabled on this instance.')}
      </p>
    )
  }
  const unselected = props.state.recovery_reason === 'probe_model_not_selected'
  const queued = props.state.recovery_reason === 'manual_probe_requested'
  const running = props.state.recovery_probe_in_flight === true
  const confirming = (props.state.recovery_stage ?? 0) > 0
  let label = t('Detect now')
  if (pending || running) label = t('Detecting...')
  else if (queued) label = t('Detection queued')
  else if (confirming) label = t('Automatic confirmation in progress')

  return (
    <div className='space-y-1'>
      <Button
        size='sm'
        variant='outline'
        disabled={
          !props.canOperate ||
          !props.group ||
          unselected ||
          pending ||
          queued ||
          running ||
          confirming
        }
        aria-label={t('Detect now: {{model}} / {{group}}', {
          model: props.model,
          group: props.group,
        })}
        onClick={() => mutation.mutate()}
      >
        {label}
      </Button>
      {unselected && (
        <p className='text-muted-foreground text-xs'>
          {t('Select this model in Probe model selection to enable detection.')}
        </p>
      )}
      {!props.group && (
        <p className='text-muted-foreground text-xs'>
          {t('Legacy group not recorded')}
        </p>
      )}
      {mutation.isSuccess && (
        <p role='status' className='text-muted-foreground text-xs'>
          {t('Detection queued. Follow recovery progress for the result.')}
        </p>
      )}
      {confirming && (
        <p role='status' className='text-muted-foreground text-xs'>
          {t(
            'Manual success recorded. Two automatic confirmations remain before this account rejoins the pool.'
          )}
        </p>
      )}
      {mutation.isError && (
        <Alert variant='destructive'>
          <AlertDescription>
            {getServerErrorMessage(
              mutation.error,
              t('Failed to request detection')
            )}
          </AlertDescription>
        </Alert>
      )}
    </div>
  )
}
