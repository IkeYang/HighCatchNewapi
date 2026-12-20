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
import { MultiSelect } from '@/components/multi-select'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { getGroups } from '@/features/channels/api'

import { addQuarantineUpstream } from '../api'
import {
  quarantineFormDefaults,
  quarantineFormSchema,
  type QuarantineFormValues,
} from '../lib/form'
import type { QuarantineUpstream } from '../types'

export function AddUpstreamDialog(props: {
  canAdd: boolean
  probeModels?: string[]
  onClose: () => void
  onAdded: (upstream: QuarantineUpstream) => void
}) {
  const { t } = useTranslation()
  const [submitting, setSubmitting] = useState(false)
  const form = useForm<QuarantineFormValues>({
    resolver: zodResolver(quarantineFormSchema(t)),
    defaultValues: quarantineFormDefaults,
  })
  const groupsQuery = useQuery({
    queryKey: ['quarantine', 'available-groups'],
    queryFn: getGroups,
    retry: false,
    meta: { errorToast: false },
  })
  const disabled = submitting || !props.canAdd
  const fields: {
    name: 'name' | 'base_url' | 'key' | 'multiplier'
    label: string
    type?: string
    placeholder?: string
  }[] = [
    { name: 'name', label: t('Upstream name') },
    {
      name: 'base_url',
      label: t('Base URL'),
      placeholder: 'https://api.example.com',
    },
    { name: 'key', label: t('Upstream API key'), type: 'password' },
    {
      name: 'multiplier',
      label: t('Procurement multiplier'),
      placeholder: '0.135',
    },
  ]
  async function submit(values: QuarantineFormValues) {
    if (disabled) return
    setSubmitting(true)
    form.clearErrors('root')
    try {
      // Keep credentials out of TanStack mutation variables and its cache.
      const upstream = await addQuarantineUpstream({
        ...values,
        multiplier: Number(values.multiplier),
      })
      form.reset(quarantineFormDefaults)
      props.onAdded(upstream)
    } catch {
      form.setError('root', {
        message: t(
          'Could not add upstream. Check the address, groups, credentials and multiplier, then retry.'
        ),
      })
    } finally {
      setSubmitting(false)
    }
  }
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !submitting) props.onClose()
      }}
      title={t('Add upstream to quarantine')}
      description={t(
        'This upstream receives only background review tasks until you approve a result.'
      )}
      footer={
        <>
          <Button
            variant='outline'
            disabled={submitting}
            onClick={props.onClose}
          >
            {t('Cancel')}
          </Button>
          <Button
            type='submit'
            form='quarantine-upstream-form'
            disabled={disabled}
          >
            {submitting ? t('Saving...') : t('Add to quarantine')}
          </Button>
        </>
      }
    >
      <Form {...form}>
        <form
          id='quarantine-upstream-form'
          onSubmit={form.handleSubmit(submit)}
          className='space-y-4'
        >
          {form.formState.errors.root && (
            <Alert variant='destructive'>
              <AlertDescription>
                {form.formState.errors.root.message}
              </AlertDescription>
            </Alert>
          )}
          {fields.map((item) => (
            <FormField
              key={item.name}
              control={form.control}
              name={item.name}
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{item.label}</FormLabel>
                  <FormControl>
                    <Input
                      {...field}
                      type={item.type ?? 'text'}
                      disabled={disabled}
                      autoComplete={
                        item.name === 'key' ? 'new-password' : 'off'
                      }
                      spellCheck={false}
                      placeholder={item.placeholder}
                      inputMode={
                        item.name === 'multiplier' ? 'decimal' : undefined
                      }
                    />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
          ))}
          <FormField
            control={form.control}
            name='groups'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Target groups')}</FormLabel>
                <FormControl>
                  <MultiSelect
                    options={(groupsQuery.data?.data ?? ['default']).map(
                      (value) => ({ label: value, value })
                    )}
                    selected={field.value}
                    onChange={field.onChange}
                    allowCreate
                    disabled={disabled}
                    placeholder={t('Select or enter target groups')}
                  />
                </FormControl>
                <FormDescription>
                  {t(
                    'Groups take effect only after approval. The server validates that each group exists.'
                  )}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />
          <FormField
            control={form.control}
            name='protocol'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Upstream protocol')}</FormLabel>
                <Select
                  value={field.value}
                  onValueChange={(value) => {
                    if (value) field.onChange(value)
                  }}
                  disabled={disabled}
                  items={[
                    { value: 'responses', label: 'Responses' },
                    { value: 'chat_completions', label: 'Chat Completions' },
                  ]}
                >
                  <FormControl>
                    <SelectTrigger className='w-full'>
                      <SelectValue />
                    </SelectTrigger>
                  </FormControl>
                  <SelectContent>
                    <SelectItem value='responses'>Responses</SelectItem>
                    <SelectItem value='chat_completions'>
                      Chat Completions
                    </SelectItem>
                  </SelectContent>
                </Select>
                <FormMessage />
              </FormItem>
            )}
          />
          <p className='text-muted-foreground text-xs break-words'>
            {t('Shared probe selection: {{models}} · reasoning: low', {
              models:
                (props.probeModels ?? ['gpt-6-astra']).join(', ') ||
                t('No models selected'),
            })}
          </p>
          <p className='text-muted-foreground text-xs'>
            {t(
              'Only the reviewed result model is admitted for a new upstream. Other selected models are not certified by this result.'
            )}
          </p>
          <FormField
            control={form.control}
            name='monitoring_enabled'
            render={({ field }) => (
              <FormItem className='flex items-center justify-between gap-3 rounded-lg border p-3'>
                <div>
                  <FormLabel>{t('Start background monitoring')}</FormLabel>
                  <FormDescription>
                    {t(
                      'Monitoring is independent of admission. Turning it on never sends customer traffic.'
                    )}
                  </FormDescription>
                </div>
                <FormControl>
                  <Switch
                    checked={field.value}
                    onCheckedChange={field.onChange}
                    disabled={disabled}
                  />
                </FormControl>
              </FormItem>
            )}
          />
        </form>
      </Form>
    </Dialog>
  )
}
