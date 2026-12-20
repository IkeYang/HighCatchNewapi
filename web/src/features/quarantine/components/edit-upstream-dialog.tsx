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
import { zodResolver } from '@hookform/resolvers/zod'
import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { FieldGroup } from '@/components/ui/field'
import { Form } from '@/components/ui/form'
import { getGroups } from '@/features/channels/api'

import {
  getQuarantineConfig,
  QuarantineEditConflictError,
  updateQuarantineConfig,
} from '../api'
import {
  quarantineEditDefaults,
  quarantineEditPayload,
  quarantineEditSchema,
  type QuarantineEditFormValues,
} from '../lib/edit-form'
import type { QuarantineEditConfig, QuarantineUpstream } from '../types'
import { EditAccountFields, EditProxyFields } from './edit-upstream-fields'

type EditorProps = {
  upstreamId: number
  userId?: number
  canManage: boolean
  onClose: () => void
  onSaved: (upstream: QuarantineUpstream) => void | Promise<void>
}

export function EditUpstreamDialog(props: EditorProps) {
  const { t } = useTranslation()
  const query = useQuery({
    queryKey: ['quarantine', props.userId, 'config', props.upstreamId],
    queryFn: ({ signal }) => getQuarantineConfig(props.upstreamId, signal),
    enabled: props.canManage,
    retry: false,
    gcTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    meta: { errorToast: false },
  })
  if (props.canManage && query.data && !query.isError) {
    return (
      <EditAccountForm
        key={`${query.data.revision}:${query.dataUpdatedAt}`}
        {...props}
        config={query.data}
        reloading={query.isFetching}
        onReload={() => void query.refetch()}
      />
    )
  }
  let content = (
    <ErrorState
      title={t('Could not load account configuration')}
      onRetry={() => void query.refetch()}
    />
  )
  if (!props.canManage) {
    content = (
      <Alert>
        <AlertDescription>
          {t(
            'Channel sensitive-write permission is required to edit this account.'
          )}
        </AlertDescription>
      </Alert>
    )
  } else if (query.isPending) {
    content = <LoadingState message={t('Loading account configuration...')} />
  }
  return (
    <Dialog
      open
      title={t('Edit account')}
      onOpenChange={(open) => {
        if (!open) props.onClose()
      }}
      footer={
        <Button variant='outline' onClick={props.onClose}>
          {t('Close')}
        </Button>
      }
    >
      {content}
    </Dialog>
  )
}

function EditAccountForm(
  props: EditorProps & {
    config: QuarantineEditConfig
    reloading: boolean
    onReload: () => void
  }
) {
  const { t } = useTranslation()
  const [submitting, setSubmitting] = useState(false)
  const [stale, setStale] = useState(false)
  const form = useForm<QuarantineEditFormValues>({
    resolver: zodResolver(
      quarantineEditSchema(
        t,
        props.config.credential_kind,
        props.config.multiplier === 0
      )
    ),
    defaultValues: quarantineEditDefaults(props.config),
  })
  const groupsQuery = useQuery({
    queryKey: ['quarantine', 'available-groups'],
    queryFn: getGroups,
    retry: false,
    meta: { errorToast: false },
  })
  const disabled = submitting || stale || props.reloading || !props.canManage
  const proxyEnabled = form.watch('proxy_enabled')
  function close() {
    if (submitting) return
    form.reset(quarantineEditDefaults(props.config))
    props.onClose()
  }
  async function submit(values: QuarantineEditFormValues) {
    if (disabled) return
    setSubmitting(true)
    form.clearErrors('root')
    try {
      // Submit transient credentials directly: no TanStack mutation variables,
      // persistent storage, cached errors or logs may retain the request body.
      const saved = await updateQuarantineConfig(
        props.upstreamId,
        quarantineEditPayload(props.config, values)
      )
      form.reset(quarantineEditDefaults(props.config))
      await props.onSaved(saved)
    } catch (error) {
      if (error instanceof QuarantineEditConflictError) {
        setStale(true)
        form.setError('root', {
          message: t(
            'This account changed while you were editing. Reload its configuration before saving again.'
          ),
        })
      } else {
        form.setError('root', {
          message: t(
            'Could not save account changes. Check the fields and your permissions, then retry.'
          ),
        })
      }
    } finally {
      setSubmitting(false)
    }
  }
  return (
    <Dialog
      open
      title={t('Edit account')}
      description={props.config.name}
      onOpenChange={(open) => {
        if (!open) close()
      }}
      showCloseButton={!submitting}
      contentClassName='sm:max-w-3xl'
      contentHeight='min(68vh, 42rem)'
      footer={
        <>
          <Button variant='outline' disabled={submitting} onClick={close}>
            {t('Cancel')}
          </Button>
          <Button
            type='submit'
            form='quarantine-account-edit'
            disabled={disabled}
          >
            {submitting ? t('Saving...') : t('Save changes')}
          </Button>
        </>
      }
    >
      <Form {...form}>
        <form id='quarantine-account-edit' onSubmit={form.handleSubmit(submit)}>
          <FieldGroup>
            <Alert>
              <AlertDescription>
                {t(
                  'Saving changes keeps this account isolated, cancels its running probe and invalidates earlier approval results. Its monitoring switch is preserved.'
                )}
              </AlertDescription>
            </Alert>
            {form.formState.errors.root && (
              <Alert variant='destructive'>
                <AlertDescription>
                  {form.formState.errors.root.message}
                  {stale && (
                    <Button
                      type='button'
                      variant='outline'
                      size='sm'
                      disabled={props.reloading}
                      className='mt-3'
                      onClick={() => {
                        form.setValue('key', '')
                        form.setValue('proxy_password', '')
                        props.onReload()
                      }}
                    >
                      {t('Reload configuration')}
                    </Button>
                  )}
                </AlertDescription>
              </Alert>
            )}
            <EditAccountFields
              control={form.control}
              config={props.config}
              groups={[
                ...new Set([
                  ...(groupsQuery.data?.data ?? []),
                  ...props.config.groups,
                ]),
              ]}
              disabled={disabled}
            />
            <EditProxyFields
              control={form.control}
              enabled={proxyEnabled}
              disabled={disabled}
              hasPassword={props.config.proxy.has_password}
              onEnabledChange={(enabled) => {
                if (!enabled) form.setValue('proxy_password', '')
              }}
            />
          </FieldGroup>
        </form>
      </Form>
    </Dialog>
  )
}
