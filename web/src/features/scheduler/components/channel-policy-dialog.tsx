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
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Dialog } from '@/components/dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Form, FormControl, FormDescription, FormField, FormItem, FormLabel, FormMessage } from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Textarea } from '@/components/ui/textarea'
import { handleServerError } from '@/lib/handle-server-error'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { setChannelPolicy } from '../api'
import { schedulerLabel } from '../lib/labels'
import { policyFormDefaults, policyFormSchema, toChannelPolicy, type PolicyFormValues } from '../lib/policy-form'
import type { ChannelPolicyMode, SchedulerChannel, SchedulerMode } from '../types'

interface ChannelPolicyDialogProps {
  channel: SchedulerChannel
  channelExists: boolean
  canOperate: boolean
  schedulerMode?: SchedulerMode
  onClose: () => void
}

export function ChannelPolicyDialog(props: ChannelPolicyDialogProps) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  // Defaults are captured on opening. Polling never resets an operator's draft.
  const form = useForm<PolicyFormValues>({
    resolver: zodResolver(policyFormSchema(t)),
    defaultValues: policyFormDefaults(props.channel.policy),
  })
  const mutation = useMutation({
    mutationFn: (values: PolicyFormValues) => setChannelPolicy(props.channel.id, toChannelPolicy(values)),
    onSuccess: async () => {
      toast.success(t('Channel routing policy saved'))
      await queryClient.invalidateQueries({ queryKey: ['scheduler'] })
      props.onClose()
    },
    onError: (error) => {
      form.setError('root', { message: getServerErrorMessage(error, t('Failed to save routing policy')) })
      handleServerError(error)
    },
  })
  const modes: ChannelPolicyMode[] = ['auto', 'manual', 'paused', 'drain']
  const fields: { name: 'priority' | 'weight' | 'max_concurrency' | 'manual_rate'; label: string; description: string }[] = [
    { name: 'priority', label: t('Priority override'), description: t('Manual routing uses this override, or the channel priority when blank.') },
    { name: 'weight', label: t('Weight override'), description: t('Blank inherits channel weight. Zero stops new sessions, not existing affinity.') },
    { name: 'max_concurrency', label: t('Maximum in-flight requests'), description: t('Zero means no scheduler concurrency limit. Shared upstream limits still apply.') },
    { name: 'manual_rate', label: t('Manual procurement rate'), description: t('Blank uses the upstream price source. A manual rate overrides it until cleared.') },
  ]
  const disabled = mutation.isPending || !props.channelExists || !props.canOperate
  const manualRouting = props.schedulerMode === 'manual' || form.watch('mode') === 'manual'

  return (
    <Dialog
      open
      onOpenChange={(open) => { if (!open && !mutation.isPending) props.onClose() }}
      title={t('Routing policy · {{name}}', { name: props.channel.name })}
      description={t('Changes affect new routing decisions. Requests already in flight continue.')}
      footer={
        <>
          <Button variant='outline' disabled={mutation.isPending} onClick={props.onClose}>{t('Cancel')}</Button>
          <Button type='submit' form='scheduler-policy-form' disabled={disabled}>
            {mutation.isPending ? t('Saving...') : t('Save policy')}
          </Button>
        </>
      }
    >
      <Form {...form}>
        <form id='scheduler-policy-form' className='space-y-4' onSubmit={form.handleSubmit((values) => {
          if (!disabled) mutation.mutate(values)
        })}>
          {!props.channelExists && <Alert variant='destructive'><AlertDescription>{t('This channel was deleted. Its history is retained; this policy can no longer be saved.')}</AlertDescription></Alert>}
          {props.schedulerMode === 'observe' && <Alert><AlertDescription>{t('Observation mode leaves routing unchanged. Saved channel policies take effect in automatic or manual mode.')}</AlertDescription></Alert>}
          {!manualRouting && <Alert><AlertDescription>{t('Priority and weight overrides are retained but inactive in automatic mode. Choose manual routing to edit or apply them.')}</AlertDescription></Alert>}
          {form.formState.errors.root && <Alert variant='destructive'><AlertDescription>{form.formState.errors.root.message}</AlertDescription></Alert>}
          <FormField control={form.control} name='mode' render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Channel routing mode')}</FormLabel>
              <Select value={field.value} onValueChange={(value) => { if (value) field.onChange(value) }} items={modes.map((value) => ({ value, label: schedulerLabel(value, t) }))} disabled={disabled}>
                <FormControl><SelectTrigger className='w-full'><SelectValue /></SelectTrigger></FormControl>
                <SelectContent>{modes.map((value) => <SelectItem key={value} value={value}>{schedulerLabel(value, t)}</SelectItem>)}</SelectContent>
              </Select>
              <FormDescription>{t('Paused blocks all new attempts. Existing sessions only keeps healthy session bindings and admits no new sessions.')}</FormDescription>
              <FormMessage />
            </FormItem>
          )} />
          <div className='grid gap-4 sm:grid-cols-2'>
            {fields.map((item) => <FormField key={item.name} control={form.control} name={item.name} render={({ field }) => (
              <FormItem>
                <FormLabel>{item.label}</FormLabel>
                <FormControl><Input {...field} inputMode={item.name === 'manual_rate' ? 'decimal' : 'numeric'} disabled={disabled || ((item.name === 'priority' || item.name === 'weight') && !manualRouting)} autoComplete='off' /></FormControl>
                <FormDescription>{item.description}</FormDescription>
                <FormMessage />
              </FormItem>
            )} />)}
          </div>
          <FormField control={form.control} name='reason' render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Operator note')}</FormLabel>
              <FormControl><Textarea {...field} maxLength={160} disabled={disabled} /></FormControl>
              <FormDescription>{t('Optional, up to 160 characters. Do not include credentials or session contents.')}</FormDescription>
              <FormMessage />
            </FormItem>
          )} />
        </form>
      </Form>
    </Dialog>
  )
}
