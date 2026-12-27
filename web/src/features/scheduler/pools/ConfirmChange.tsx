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
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { z } from 'zod'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Field, FieldLabel } from '@/components/ui/field'
import { Textarea } from '@/components/ui/textarea'
import {
  getServerErrorMessage,
  getServerErrorStatus,
} from '@/lib/server-error-message'

import { change, operationKey } from './api'
import type { Action } from './types'

const schema = z.object({ reason: z.string().trim().min(1).max(160) })

export function ConfirmChange(props: {
  action: Action
  close: () => void
  allowed: boolean
}) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const [operation, setOperation] = useState(operationKey)
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    mode: 'onChange',
    defaultValues: { reason: props.action.defaultReason ?? '' },
  })
  const mutation = useMutation({
    mutationFn: (reason: string) =>
      change(
        props.action.url,
        props.action.method ?? 'put',
        { ...props.action.body, reason },
        operation
      ),
    retry: false,
    meta: { errorToast: false },
    onSuccess: async (data) => {
      await client.invalidateQueries({ queryKey: ['scheduler'] })
      props.action.onSuccess?.(data)
      props.close()
      toast.success(t('Changes saved'))
    },
  })
  const conflict = getServerErrorStatus(mutation.error) === 409
  return (
    <ConfirmDialog
      open
      onOpenChange={(open) => {
        if (!open && !mutation.isPending) props.close()
      }}
      title={props.action.title}
      desc={props.action.detail}
      destructive={props.action.danger}
      confirmText={t('Confirm')}
      disabled={!props.allowed || !form.formState.isValid || conflict}
      isLoading={mutation.isPending}
      handleConfirm={() =>
        void form.handleSubmit((data) => mutation.mutate(data.reason))()
      }
    >
      <Field>
        <FieldLabel htmlFor='pool-reason'>{t('Reason for change')}</FieldLabel>
        <Textarea
          id='pool-reason'
          disabled={mutation.isPending}
          autoComplete='off'
          maxLength={160}
          placeholder={t(
            'Briefly explain this change. Do not enter credentials.'
          )}
          {...form.register('reason', {
            onChange: () => setOperation(operationKey()),
          })}
        />
      </Field>
      {mutation.isError && (
        <Alert variant='destructive'>
          <AlertDescription>
            {conflict
              ? t(
                  'Configuration changed or the preview expired. Reload and compare before retrying.'
                )
              : getServerErrorMessage(mutation.error, t('Operation failed'))}
            {conflict && (
              <Button
                size='sm'
                variant='outline'
                onClick={() => {
                  void client.invalidateQueries({ queryKey: ['scheduler'] })
                  props.action.onConflict?.()
                  props.close()
                }}
              >
                {t('Reload')}
              </Button>
            )}
          </AlertDescription>
        </Alert>
      )}
    </ConfirmDialog>
  )
}
