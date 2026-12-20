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
import { useEffect } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { z } from 'zod'

import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  Field,
  FieldError,
  FieldGroup,
  FieldLabel,
} from '@/components/ui/field'
import { Form, FormField } from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { getServerErrorMessage } from '@/lib/server-error-message'

import type { CircuitBreakerConfig } from '../types'

function draftValues(settings: CircuitBreakerConfig) {
  return {
    consecutive_failure_threshold: String(
      settings.consecutive_failure_threshold
    ),
    error_rate_window: String(settings.error_rate_window),
    error_rate_threshold_percent: String(settings.error_rate_threshold_percent),
    idle_probe_failure_threshold: String(settings.idle_probe_failure_threshold),
  }
}

export function CircuitBreakerSettings(props: {
  settings: CircuitBreakerConfig
  disabled: boolean
  onSave: (settings: CircuitBreakerConfig) => Promise<unknown>
}) {
  const { t } = useTranslation()
  const count = z
    .string()
    .refine(
      (value) =>
        /^\d+$/.test(value.trim()) &&
        Number(value) >= 1 &&
        Number(value) <= 1000,
      t('Enter a whole number from 1 to 1000')
    )
  const percentage = z
    .string()
    .refine(
      (value) =>
        /^\d+$/.test(value.trim()) &&
        Number(value) >= 1 &&
        Number(value) <= 100,
      t('Enter a whole number from 1 to 100 percent')
    )
  const schema = z.object({
    consecutive_failure_threshold: count,
    error_rate_window: count,
    error_rate_threshold_percent: percentage,
    idle_probe_failure_threshold: count,
  })
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: draftValues(props.settings),
  })
  const dirty = form.formState.isDirty
  const blocked = props.disabled || form.formState.isSubmitting
  useEffect(() => {
    if (
      !form.getFieldState('consecutive_failure_threshold').isDirty &&
      !form.getFieldState('error_rate_window').isDirty &&
      !form.getFieldState('error_rate_threshold_percent').isDirty &&
      !form.getFieldState('idle_probe_failure_threshold').isDirty
    ) {
      form.reset(draftValues(props.settings))
    }
  }, [props.settings, form])
  const fields = [
    {
      name: 'consecutive_failure_threshold',
      label: t('Consecutive request failures to open circuit'),
      max: 1000,
    },
    {
      name: 'error_rate_window',
      label: t('Recent request window (count)'),
      max: 1000,
    },
    {
      name: 'error_rate_threshold_percent',
      label: t('Failure rate threshold (at least %)'),
      max: 100,
    },
    {
      name: 'idle_probe_failure_threshold',
      label: t('Consecutive idle probe failures to open circuit'),
      max: 1000,
    },
  ] as const

  return (
    <section
      className='mt-4 space-y-3 border-t pt-4'
      aria-label={t('Circuit breaker conditions')}
    >
      <h3 className='text-sm font-semibold'>
        {t('Circuit breaker conditions')}
      </h3>
      <p className='text-muted-foreground text-xs'>
        {t(
          'Channels are either eligible or circuit-open. Latency and failures below these thresholds do not lower their routing rank.'
        )}
      </p>
      <p className='text-muted-foreground text-xs'>
        {t(
          'Each channel, model and group is counted separately. Any condition opens the circuit. Failure rate requires a full window of real requests; probes and ignored cancellations are excluded.'
        )}
      </p>
      <Form {...form}>
        <form
          noValidate
          className='space-y-3'
          onSubmit={form.handleSubmit(async (values) => {
            if (blocked) return
            form.clearErrors('root')
            try {
              await props.onSave({
                consecutive_failure_threshold: Number(
                  values.consecutive_failure_threshold
                ),
                error_rate_window: Number(values.error_rate_window),
                error_rate_threshold_percent: Number(
                  values.error_rate_threshold_percent
                ),
                idle_probe_failure_threshold: Number(
                  values.idle_probe_failure_threshold
                ),
              })
              form.reset(values)
              toast.success(t('Circuit breaker settings saved'))
            } catch (error) {
              form.setError('root', {
                message: getServerErrorMessage(
                  error,
                  t('Failed to save circuit breaker settings')
                ),
              })
            }
          })}
        >
          <FieldGroup className='grid gap-4 sm:grid-cols-2 xl:grid-cols-4'>
            {fields.map((item) => (
              <FormField
                key={item.name}
                control={form.control}
                name={item.name}
                render={({ field, fieldState }) => (
                  <Field
                    data-invalid={fieldState.invalid}
                    data-disabled={blocked}
                  >
                    <FieldLabel htmlFor={'scheduler-' + item.name}>
                      {item.label}
                    </FieldLabel>
                    <Input
                      {...field}
                      id={'scheduler-' + item.name}
                      type='number'
                      min={1}
                      max={item.max}
                      step={1}
                      disabled={blocked}
                      aria-invalid={fieldState.invalid}
                      aria-describedby={
                        fieldState.error
                          ? 'scheduler-' + item.name + '-error'
                          : undefined
                      }
                    />
                    {fieldState.error && (
                      <FieldError
                        id={'scheduler-' + item.name + '-error'}
                        errors={[fieldState.error]}
                      />
                    )}
                  </Field>
                )}
              />
            ))}
          </FieldGroup>
          <p className='text-muted-foreground text-xs'>
            {t(
              'Saved limits apply to subsequent outcomes and survive restarts. Existing circuits stay open until recovery succeeds. Larger windows need enough new samples.'
            )}
          </p>
          <Button type='submit' disabled={blocked || !dirty}>
            {form.formState.isSubmitting
              ? t('Saving...')
              : t('Save circuit breaker conditions')}
          </Button>
          {form.formState.errors.root && (
            <Alert variant='destructive'>
              <AlertDescription>
                {form.formState.errors.root.message}
              </AlertDescription>
            </Alert>
          )}
        </form>
      </Form>
    </section>
  )
}
