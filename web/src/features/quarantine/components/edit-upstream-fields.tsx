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
import type { Control } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { MultiSelect } from '@/components/multi-select'
import { PasswordInput } from '@/components/password-input'
import { Field, FieldGroup, FieldLegend, FieldSet } from '@/components/ui/field'
import {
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
import { Textarea } from '@/components/ui/textarea'

import type { QuarantineEditFormValues } from '../lib/edit-form'
import type { QuarantineEditConfig } from '../types'

type TextFieldName = Exclude<
  keyof QuarantineEditFormValues,
  'groups' | 'protocol' | 'proxy_enabled' | 'proxy_protocol'
>
function EditTextField(props: {
  control: Control<QuarantineEditFormValues>
  name: TextFieldName
  label: string
  disabled: boolean
  description?: string
  multiline?: boolean
  secret?: boolean
  numeric?: boolean
}) {
  return (
    <FormField
      control={props.control}
      name={props.name}
      render={({ field, fieldState }) => {
        let input = (
          <Input
            {...field}
            disabled={props.disabled}
            autoComplete='off'
            spellCheck={false}
            inputMode={props.numeric ? 'decimal' : undefined}
          />
        )
        if (props.multiline) {
          input = (
            <Textarea
              {...field}
              disabled={props.disabled}
              rows={4}
              spellCheck={false}
              autoComplete='off'
              className='min-h-24 resize-y font-mono text-xs'
            />
          )
        } else if (props.secret) {
          input = (
            <PasswordInput
              {...field}
              disabled={props.disabled}
              autoComplete='new-password'
              spellCheck={false}
            />
          )
        }
        return (
          <Field
            data-invalid={fieldState.invalid}
            data-disabled={props.disabled}
          >
            <FormItem>
              <FormLabel>{props.label}</FormLabel>
              <FormControl>{input}</FormControl>
              {props.description && (
                <FormDescription>{props.description}</FormDescription>
              )}
              <FormMessage />
            </FormItem>
          </Field>
        )
      }}
    />
  )
}

export function EditAccountFields(props: {
  control: Control<QuarantineEditFormValues>
  config: QuarantineEditConfig
  groups: string[]
  disabled: boolean
}) {
  const { t } = useTranslation()
  return (
    <FieldGroup>
      <FieldSet>
        <FieldLegend>{t('Account settings')}</FieldLegend>
        <EditTextField
          control={props.control}
          name='name'
          label={t('Upstream name')}
          disabled={props.disabled}
        />
        <EditTextField
          control={props.control}
          name='base_url'
          label={t('Base URL')}
          disabled={props.disabled}
        />
        <FieldGroup className='grid gap-4 sm:grid-cols-2'>
          <FormField
            control={props.control}
            name='groups'
            render={({ field }) => (
              <Field data-disabled={props.disabled}>
                <FormItem>
                  <FormLabel>{t('Target groups')}</FormLabel>
                  <FormControl>
                    <MultiSelect
                      options={props.groups.map((value) => ({
                        label: value,
                        value,
                      }))}
                      selected={field.value}
                      onChange={field.onChange}
                      allowCreate
                      disabled={props.disabled}
                      placeholder={t('Select or enter target groups')}
                    />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              </Field>
            )}
          />
          <FormField
            control={props.control}
            name='protocol'
            render={({ field }) => (
              <Field
                data-disabled={
                  props.disabled || props.config.credential_kind === 'oauth'
                }
              >
                <FormItem>
                  <FormLabel>{t('Upstream protocol')}</FormLabel>
                  <Select
                    value={field.value}
                    onValueChange={(value) => {
                      if (value) field.onChange(value)
                    }}
                    disabled={
                      props.disabled || props.config.credential_kind === 'oauth'
                    }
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
              </Field>
            )}
          />
          <EditTextField
            control={props.control}
            name='multiplier'
            label={t('Procurement multiplier')}
            description={
              props.config.multiplier === 0
                ? t('Price is unknown. Leave zero unchanged to preserve it.')
                : undefined
            }
            disabled={props.disabled}
            numeric
          />
          <EditTextField
            control={props.control}
            name='max_concurrency'
            label={t('Maximum concurrency')}
            description={t('Zero means no channel concurrency limit.')}
            disabled={props.disabled}
            numeric
          />
          <EditTextField
            control={props.control}
            name='priority'
            label={t('Priority')}
            disabled={props.disabled}
            numeric
          />
          <EditTextField
            control={props.control}
            name='weight'
            label={t('Weight')}
            disabled={props.disabled}
            numeric
          />
        </FieldGroup>
        <EditTextField
          control={props.control}
          name='models_text'
          label={t('Model names')}
          description={t('Separate model names with commas or new lines.')}
          disabled={props.disabled}
          multiline
        />
        <EditTextField
          control={props.control}
          name='mapping_text'
          label={t('Model mapping (JSON)')}
          disabled={props.disabled}
          multiline
        />
      </FieldSet>
      <FieldSet>
        <FieldLegend>{t('Account credentials')}</FieldLegend>
        <EditTextField
          control={props.control}
          name='key'
          label={
            props.config.credential_kind === 'oauth'
              ? t('Replacement OAuth credentials (JSON)')
              : t('Replacement API key')
          }
          disabled={
            props.disabled || props.config.credential_kind === 'unsupported'
          }
          multiline={props.config.credential_kind === 'oauth'}
          secret={props.config.credential_kind !== 'oauth'}
          description={t(
            'Existing credentials are not displayed. Leave this field blank to keep them.'
          )}
        />
      </FieldSet>
    </FieldGroup>
  )
}

export function EditProxyFields(props: {
  control: Control<QuarantineEditFormValues>
  enabled: boolean
  disabled: boolean
  hasPassword: boolean
  onEnabledChange: (enabled: boolean) => void
}) {
  const { t } = useTranslation()
  const disabled = props.disabled || !props.enabled
  return (
    <FieldSet>
      <FieldLegend>{t('Proxy settings')}</FieldLegend>
      <FormField
        control={props.control}
        name='proxy_enabled'
        render={({ field }) => (
          <Field data-disabled={props.disabled}>
            <FormItem className='flex items-center justify-between gap-3 rounded-lg border p-3'>
              <div>
                <FormLabel>{t('Use proxy')}</FormLabel>
                <FormDescription>
                  {t(
                    'Turning this off removes the account proxy when you save.'
                  )}
                </FormDescription>
              </div>
              <FormControl>
                <Switch
                  checked={field.value}
                  disabled={props.disabled}
                  onCheckedChange={(enabled) => {
                    field.onChange(enabled)
                    props.onEnabledChange(enabled)
                  }}
                />
              </FormControl>
            </FormItem>
          </Field>
        )}
      />
      <FieldGroup className='grid gap-4 sm:grid-cols-2'>
        <FormField
          control={props.control}
          name='proxy_protocol'
          render={({ field }) => (
            <Field data-disabled={disabled}>
              <FormItem>
                <FormLabel>{t('Proxy protocol')}</FormLabel>
                <Select
                  value={field.value}
                  onValueChange={(value) => {
                    if (value) field.onChange(value)
                  }}
                  disabled={disabled}
                  items={['http', 'https', 'socks5', 'socks5h'].map(
                    (value) => ({ value, label: value.toUpperCase() })
                  )}
                >
                  <FormControl>
                    <SelectTrigger className='w-full'>
                      <SelectValue />
                    </SelectTrigger>
                  </FormControl>
                  <SelectContent>
                    {['http', 'https', 'socks5', 'socks5h'].map((value) => (
                      <SelectItem key={value} value={value}>
                        {value.toUpperCase()}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                <FormMessage />
              </FormItem>
            </Field>
          )}
        />
        <EditTextField
          control={props.control}
          name='proxy_host'
          label={t('Proxy host')}
          disabled={disabled}
        />
        <EditTextField
          control={props.control}
          name='proxy_port'
          label={t('Proxy port')}
          disabled={disabled}
          numeric
        />
        <EditTextField
          control={props.control}
          name='proxy_username'
          label={t('Proxy username')}
          disabled={disabled}
        />
        <EditTextField
          control={props.control}
          name='proxy_password'
          label={t('Proxy password')}
          disabled={disabled}
          secret
          description={
            props.hasPassword
              ? t('A proxy password is stored. Leave blank to keep it.')
              : t('No proxy password is currently stored.')
          }
        />
      </FieldGroup>
    </FieldSet>
  )
}
