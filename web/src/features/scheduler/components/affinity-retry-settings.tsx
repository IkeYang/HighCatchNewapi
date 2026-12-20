/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as published by
the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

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
  Form,
  FormControl,
  FormField,
  FormItem,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { getServerErrorMessage } from '@/lib/server-error-message'

export function AffinityRetrySettings(props: {
  retries: number
  disabled: boolean
  onSave: (retries: number) => Promise<unknown>
}) {
  const { t } = useTranslation()
  const schema = z.object({
    retries: z
      .string()
      .refine(
        (value) =>
          /^\d+$/.test(value.trim()) &&
          Number(value) >= 1 &&
          Number(value) <= 10,
        t('Enter a whole number from 1 to 10 retries')
      ),
  })
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { retries: String(props.retries) },
  })
  const dirty = form.formState.isDirty
  const blocked = props.disabled || form.formState.isSubmitting

  useEffect(() => {
    if (!form.getFieldState('retries').isDirty) {
      form.reset({ retries: String(props.retries) })
    }
  }, [props.retries, form])

  return (
    <section
      className='mt-4 space-y-3 border-t pt-4'
      aria-label={t('Affinity retry settings')}
    >
      <h3 className='text-sm font-semibold'>{t('Affinity retry settings')}</h3>
      <p className='text-muted-foreground text-xs'>
        {t(
          'These are additional retries for a bound conversation and stay on the original account to preserve provider state.'
        )}
      </p>
      <p className='text-muted-foreground text-xs'>
        {t(
          'Only safe portable requests before delivery can use a healthy fallback; strict or provider-owned sessions stay on the original account.'
        )}
      </p>
      <Form {...form}>
        <form
          noValidate
          className='flex flex-wrap items-start gap-3'
          onSubmit={form.handleSubmit(async (values) => {
            if (blocked) return
            form.clearErrors('root')
            try {
              await props.onSave(Number(values.retries))
              form.reset(values)
              toast.success(t('Affinity retry limit saved'))
            } catch (error) {
              form.setError('root', {
                message: getServerErrorMessage(
                  error,
                  t('Failed to save affinity retry limit')
                ),
              })
            }
          })}
        >
          <FormField
            control={form.control}
            name='retries'
            render={({ field }) => (
              <FormItem className='w-64'>
                <Label htmlFor='scheduler-affinity-retry-limit'>
                  {t('Additional affinity retries')}
                </Label>
                <FormControl>
                  <Input
                    {...field}
                    id='scheduler-affinity-retry-limit'
                    type='number'
                    min={1}
                    max={10}
                    step={1}
                    disabled={blocked}
                  />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />
          <Button type='submit' className='mt-6' disabled={blocked || !dirty}>
            {form.formState.isSubmitting
              ? t('Saving...')
              : t('Save affinity retry limit')}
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
    </section>
  )
}
