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

import { MultiSelect } from '@/components/multi-select'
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { getServerErrorMessage } from '@/lib/server-error-message'

import type { HighCachePoolConfig, SchedulerChannel } from '../types'

const defaults: HighCachePoolConfig = {
  channel_ids: [],
  probability_percent: 30,
  selection: 'effective_cost',
}

export function HighCachePoolSettings(props: {
  config?: HighCachePoolConfig
  channels: Pick<SchedulerChannel, 'id' | 'name'>[]
  disabled: boolean
  onSave: (config: HighCachePoolConfig) => Promise<unknown>
}) {
  const { t } = useTranslation()
  const config = props.config ?? defaults
  const schema = z.object({
    channels: z.array(z.string().regex(/^[1-9]\d*$/)).max(1024),
    probability: z
      .string()
      .refine(
        (value) =>
          value.trim() !== '' &&
          Number.isFinite(Number(value)) &&
          Number(value) >= 0 &&
          Number(value) <= 100,
        t('Enter a probability from 0 to 100 percent')
      ),
    selection: z.enum(['effective_cost', 'random']),
  })
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: {
      channels: config.channel_ids.map(String),
      probability: String(config.probability_percent),
      selection: config.selection,
    },
  })
  const dirty = form.formState.isDirty
  const blocked = props.disabled || form.formState.isSubmitting
  const selected = form.watch('channels')
  const options = props.channels.map((channel) => ({
    value: String(channel.id),
    label: `#${channel.id} ${channel.name}`,
  }))
  for (const id of selected) {
    if (!options.some((option) => option.value === id)) {
      options.push({
        value: id,
        label: t('Unavailable account #{{id}}', { id }),
      })
    }
  }
  const modes = [
    {
      value: 'effective_cost',
      label: t('Lowest multiplier × (1 − cache hit rate) with soft admission'),
    },
    { value: 'random', label: t('Uniform random with soft admission') },
  ]

  useEffect(() => {
    if (!form.formState.isDirty) {
      form.reset({
        channels: config.channel_ids.map(String),
        probability: String(config.probability_percent),
        selection: config.selection,
      })
    }
  }, [config, form])

  return (
    <section
      className='space-y-3 rounded-xl border p-4'
      aria-label={t('High cache account pool')}
    >
      <h3 className='text-sm font-semibold'>{t('High cache account pool')}</h3>
      <p className='text-muted-foreground text-xs'>
        {t(
          'New conversations enter this pool with probability a; the remaining traffic uses the original route. Existing conversations keep their current routing.'
        )}
      </p>
      <p className='text-muted-foreground text-xs'>
        {t(
          'Soft admission and availability still apply. If no pool account can accept the conversation, use the original route. Cache hit rate uses this model and group; missing history counts as zero.'
        )}
      </p>
      <Form {...form}>
        <form
          noValidate
          className='space-y-4'
          onSubmit={form.handleSubmit(async (values) => {
            if (blocked) return
            form.clearErrors('root')
            try {
              await props.onSave({
                channel_ids: values.channels.map(Number),
                probability_percent: Number(values.probability),
                selection: values.selection,
              })
              form.reset(values)
              toast.success(t('High cache pool saved'))
            } catch (error) {
              form.setError('root', {
                message: getServerErrorMessage(
                  error,
                  t('Failed to save high cache pool')
                ),
              })
            }
          })}
        >
          <FormField
            control={form.control}
            name='channels'
            render={({ field }) => (
              <FormItem>
                <Label htmlFor='high-cache-accounts'>
                  {t('High cache account selection')}
                </Label>
                <MultiSelect
                  id='high-cache-accounts'
                  ariaLabel={t('High cache account selection')}
                  options={options}
                  selected={field.value}
                  onChange={field.onChange}
                  disabled={blocked}
                  maxVisibleChips={6}
                />
                <FormMessage />
              </FormItem>
            )}
          />
          <div className='grid gap-4 md:grid-cols-[12rem_minmax(0,1fr)]'>
            <FormField
              control={form.control}
              name='probability'
              render={({ field }) => (
                <FormItem>
                  <Label htmlFor='high-cache-probability'>
                    {t('Pool probability a (%)')}
                  </Label>
                  <FormControl>
                    <Input
                      {...field}
                      id='high-cache-probability'
                      type='number'
                      min={0}
                      max={100}
                      step='any'
                      disabled={blocked}
                    />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
            <FormField
              control={form.control}
              name='selection'
              render={({ field }) => (
                <FormItem className='min-w-0'>
                  <Label htmlFor='high-cache-selection'>
                    {t('Pool allocation mode')}
                  </Label>
                  <Select
                    value={field.value}
                    onValueChange={field.onChange}
                    items={modes}
                    disabled={blocked}
                  >
                    <FormControl>
                      <SelectTrigger
                        id='high-cache-selection'
                        className='w-full'
                      >
                        <SelectValue />
                      </SelectTrigger>
                    </FormControl>
                    <SelectContent>
                      {modes.map((mode) => (
                        <SelectItem key={mode.value} value={mode.value}>
                          {mode.label}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                  <FormMessage />
                </FormItem>
              )}
            />
          </div>
          <p className='text-muted-foreground text-xs'>
            {t('Set a to 0% or clear the pool to use only the original route.')}
          </p>
          <Button type='submit' disabled={blocked || !dirty}>
            {form.formState.isSubmitting
              ? t('Saving...')
              : t('Save high cache pool')}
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
