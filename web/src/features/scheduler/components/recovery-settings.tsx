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
import { useEffect, useRef, useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { z } from 'zod'

import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { getServerErrorMessage } from '@/lib/server-error-message'

export function RecoverySettings(props: {
  minutes: number
  disabled: boolean
  onSave: (minutes: number) => Promise<unknown>
  firstEventSeconds?: number
  onSaveFirstEvent?: (seconds: number) => Promise<unknown>
}) {
  const { t } = useTranslation()
  const schema = z.object({
    minutes: z
      .string()
      .refine(
        (value) =>
          /^\d+$/.test(value.trim()) &&
          Number(value) >= 1 &&
          Number(value) <= 1440,
        t('Enter a whole number from 1 to 1440 minutes')
      ),
  })
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { minutes: String(props.minutes) },
  })
  const dirty = form.formState.isDirty
  const [firstEvent, setFirstEvent] = useState(
    String(props.firstEventSeconds ?? 20)
  )
  const [savingFirstEvent, setSavingFirstEvent] = useState(false)
  const [firstEventError, setFirstEventError] = useState<string>()
  const savedFirstEvent = useRef(props.firstEventSeconds ?? 20)
  const firstEventValid =
    /^\d+$/.test(firstEvent) &&
    Number(firstEvent) >= 1 &&
    Number(firstEvent) <= 60
  useEffect(() => {
    if (!form.getFieldState('minutes').isDirty)
      form.reset({ minutes: String(props.minutes) })
  }, [props.minutes, form])
  useEffect(() => {
    const previous = String(savedFirstEvent.current)
    const next = props.firstEventSeconds ?? 20
    setFirstEvent((value) => (value === previous ? String(next) : value))
    savedFirstEvent.current = next
  }, [props.firstEventSeconds])

  return (
    <section
      className='mt-4 space-y-3 border-t pt-4'
      aria-label={t('Background recovery')}
    >
      <h3 className='text-sm font-semibold'>{t('Background recovery')}</h3>
      <p className='text-muted-foreground text-xs'>
        {t(
          'Recovery uses background Hi probes only. User requests never test a circuit-open channel.'
        )}
      </p>
      <p className='text-muted-foreground text-xs'>
        {t(
          'Prioritize circuit-open channels cheaper than currently available channels.'
        )}
      </p>
      <div className='bg-muted/40 rounded-lg p-3 text-xs'>
        <p>
          {t(
            'Beijing time (Asia/Shanghai): 00:00–09:00 uses a fixed 60-minute interval; 09:00–24:00 uses the peak interval below.'
          )}
        </p>
        <p className='mt-1'>
          {t(
            'After the first success, repeat at +1 and +3 minutes. All three checks must succeed; any failure waits for the current time-band interval.'
          )}
        </p>
      </div>
      <Form {...form}>
        <form
          className='flex flex-wrap items-start gap-3'
          onSubmit={form.handleSubmit(async (values) => {
            if (props.disabled) return
            form.clearErrors('root')
            try {
              await props.onSave(Number(values.minutes))
              form.reset(values)
              toast.success(t('Recovery interval saved'))
            } catch (error) {
              form.setError('root', {
                message: getServerErrorMessage(
                  error,
                  t('Failed to save recovery interval')
                ),
              })
            }
          })}
        >
          <FormField
            control={form.control}
            name='minutes'
            render={({ field }) => (
              <FormItem className='w-64'>
                <FormLabel>{t('Peak recovery interval (minutes)')}</FormLabel>
                <FormControl>
                  <Input
                    {...field}
                    type='number'
                    min={1}
                    max={1440}
                    step={1}
                    disabled={props.disabled || form.formState.isSubmitting}
                  />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />
          <Button
            type='submit'
            className='mt-6'
            disabled={props.disabled || form.formState.isSubmitting || !dirty}
          >
            {form.formState.isSubmitting
              ? t('Saving...')
              : t('Save recovery interval')}
          </Button>
          {form.formState.errors.root && (
            <Alert variant='destructive' className='basis-full'>
              <AlertDescription>
                {form.formState.errors.root.message}
              </AlertDescription>
            </Alert>
          )}
        </form>
      </Form>
      {props.onSaveFirstEvent && (
        <div className='flex flex-wrap items-end gap-3 border-t pt-3'>
          <div className='w-64'>
            <Label htmlFor='scheduler-first-event-timeout'>
              {t('First upstream event timeout (seconds)')}
            </Label>
            <Input
              id='scheduler-first-event-timeout'
              type='number'
              min={1}
              max={60}
              step={1}
              value={firstEvent}
              disabled={props.disabled || savingFirstEvent}
              onChange={(event) => {
                setFirstEvent(event.target.value)
                setFirstEventError(undefined)
              }}
            />
            <p className='text-muted-foreground mt-1 text-xs'>
              {t(
                'Wait up to 60 seconds for the first valid upstream event; this does not limit total stream duration.'
              )}
            </p>
          </div>
          <Button
            type='button'
            className='mb-0.5'
            disabled={
              props.disabled ||
              savingFirstEvent ||
              !firstEventValid ||
              Number(firstEvent) === Number(props.firstEventSeconds ?? 20)
            }
            onClick={async () => {
              if (props.disabled || savingFirstEvent || !firstEventValid) return
              setSavingFirstEvent(true)
              setFirstEventError(undefined)
              try {
                await props.onSaveFirstEvent?.(Number(firstEvent))
                toast.success(t('First event timeout saved'))
              } catch (error) {
                setFirstEventError(
                  getServerErrorMessage(
                    error,
                    t('Failed to save first event timeout')
                  )
                )
              } finally {
                setSavingFirstEvent(false)
              }
            }}
          >
            {savingFirstEvent ? t('Saving...') : t('Save first event timeout')}
          </Button>
          {firstEventError && (
            <Alert variant='destructive' className='basis-full'>
              <AlertDescription>{firstEventError}</AlertDescription>
            </Alert>
          )}
        </div>
      )}
    </section>
  )
}
