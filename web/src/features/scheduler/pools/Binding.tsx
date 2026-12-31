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
import { CheckCircle2, CircleDashed, KeyRound } from 'lucide-react'
import { useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { z } from 'zod'

import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Field, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'

import { usePoolQuery } from './api'
import { Block, Pick } from './Fields'
import { usePoolText } from './labels'
import type { Options, Panel } from './types'

const bindingSchema = z.object({
  station_id: z.string().regex(/^[A-Za-z0-9][A-Za-z0-9_./:+@-]{0,127}$/),
  sub_group_id: z.number().int().positive().max(9e15),
  token_id: z.number().int().positive(),
})

export function Binding(props: Panel) {
  const { t } = useTranslation()
  if (!props.pool.fixed_gateway) return <StationBinding {...props} />
  const { binding, token_valid } = props.pool
  return (
    <Block
      title={t('Internal routing token')}
      description={
        binding
          ? `${binding.hc_group} · #${binding.sub_group_id}`
          : t('Not configured')
      }
      actions={
        <span className={token_valid ? 'text-sm' : 'text-destructive text-sm'}>
          {token_valid ? t('Token bound') : t('Token missing')}
        </span>
      }
    >
      <p className='text-muted-foreground text-sm'>
        {t(
          'This token only guards the pool. Use a separate fixed-group key for API requests.'
        )}
      </p>
    </Block>
  )
}

function StationBinding(props: Panel) {
  const { t } = useTranslation()
  const { pools } = usePoolText()
  const [open, setOpen] = useState(false)
  const cfg = props.pool
  const bound = cfg.binding
  const options = usePoolQuery<Options>(
    props,
    '/bindings/options',
    open && props.sensitive,
    cfg.version,
    false
  )
  const current = options.data?.tokens.find((x) => x.pool_id === cfg.pool_id)
  const form = useForm<z.infer<typeof bindingSchema>>({
    resolver: zodResolver(bindingSchema),
    mode: 'onChange',
    defaultValues: {
      station_id: bound?.station_id ?? '',
      sub_group_id: bound?.sub_group_id,
      token_id: 0,
    },
  })
  const tokenId = form.watch('token_id')
  const choices = (options.data?.tokens ?? []).filter(
    (opt) => !opt.pool_id || opt.pool_id === cfg.pool_id
  )
  const selected = choices.find((opt) => opt.token_id === tokenId)
  const checks = [
    {
      label: t('Bind group and token'),
      done: Boolean(bound && cfg.token_valid && cfg.trusted_ingress),
      action: () => setOpen(true),
      disabled: !props.sensitive,
    },
    {
      label: t('Choose primary and backup channels'),
      done: Boolean(props.modelSettings?.current),
      action: () => props.change({ tab: 'strategy' }),
      disabled: !bound,
    },
    {
      label: t('Verify traffic and pricing'),
      done: Boolean(cfg.last_request_at && props.summary?.plan?.plan),
      action: () => props.change({ tab: 'integrations' }),
      disabled: false,
    },
  ]
  return (
    <>
      <Block
        title={t('Connection checklist')}
        description={
          bound
            ? [
                bound.station_id,
                bound.hc_group,
                `Sub #${bound.sub_group_id}`,
              ].join(' · ')
            : t(
                'Use an existing fixed-group token. Automatic groups cannot be bound.'
              )
        }
        actions={
          <Button
            variant='outline'
            size='sm'
            disabled={!props.sensitive}
            onClick={() => setOpen(true)}
          >
            <KeyRound aria-hidden='true' />
            {bound ? t('Rotate binding') : t('Bind token')}
          </Button>
        }
      >
        <div className='grid gap-2 sm:grid-cols-3'>
          {checks.map((item, i) => {
            const Icon = item.done ? CheckCircle2 : CircleDashed
            return (
              <Button
                key={item.label}
                variant='secondary'
                className='h-auto min-h-11 justify-start text-start whitespace-normal'
                disabled={item.disabled}
                onClick={item.action}
              >
                <Icon aria-hidden='true' />
                <span className='sr-only'>
                  {item.done ? t('Completed') : t('Pending')}
                </span>
                {i + 1} · {item.label}
              </Button>
            )
          })}
        </div>
      </Block>
      {open && (
        <Dialog
          open
          onOpenChange={setOpen}
          title={t('Bind group and token')}
          description={pools[cfg.pool_id]}
          footer={
            <Button
              type='submit'
              form='binding-form'
              disabled={
                !props.sensitive ||
                !cfg.trusted_ingress ||
                !selected ||
                !form.formState.isValid
              }
            >
              {t('Review changes')}
            </Button>
          }
        >
          <form
            id='binding-form'
            className='flex flex-col gap-4'
            onSubmit={form.handleSubmit((values) => {
              if (!selected) return
              setOpen(false)
              props.confirm({
                title: t('Confirm binding'),
                sensitive: true,
                danger: Boolean(bound),
                detail: [
                  pools[cfg.pool_id],
                  values.station_id,
                  `Sub #${values.sub_group_id}`,
                  selected.hc_group,
                  `#${selected.token_id}`,
                  t(
                    'Rotation revokes the previous token and stops new selection in this pool.'
                  ),
                ].join(' · '),
                url: `/pools/${cfg.pool_id}/binding`,
                body: {
                  ...values,
                  hc_group: selected.hc_group,
                  base_version: cfg.version,
                },
              })
            })}
          >
            {!cfg.trusted_ingress && (
              <Alert variant='destructive'>
                <AlertDescription>
                  {t(
                    'Configure trusted peers and the tenant secret on the server first.'
                  )}
                </AlertDescription>
              </Alert>
            )}
            <Field>
              <FieldLabel htmlFor='station'>{t('Station ID')}</FieldLabel>
              <Input
                id='station'
                maxLength={128}
                autoComplete='off'
                {...form.register('station_id')}
                aria-invalid={Boolean(form.formState.errors.station_id)}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor='subgroup'>{t('Sub group ID')}</FieldLabel>
              <Input
                id='subgroup'
                type='number'
                min={1}
                {...form.register('sub_group_id', { valueAsNumber: true })}
                aria-invalid={Boolean(form.formState.errors.sub_group_id)}
              />
            </Field>
            {options.isError && (
              <ErrorState
                title={t('Failed to load tokens')}
                onRetry={() => void options.refetch()}
              />
            )}
            <Pick
              label={t('Fixed group and token ID')}
              value={tokenId ? String(tokenId) : ''}
              items={choices.map((o) => ({
                value: String(o.token_id),
                label: `${o.hc_group} · #${o.token_id}`,
              }))}
              onChange={(v) =>
                form.setValue('token_id', Number(v), { shouldValidate: true })
              }
            />
            {current && (
              <p className='text-muted-foreground text-xs'>
                {t('Current')} · {current.hc_group} · #{current.token_id}
              </p>
            )}
            {!choices.length && !options.isFetching && (
              <p className='text-muted-foreground text-sm'>
                {t(
                  'Create a non-admin token in Keys. Disable automatic groups and cross-group retries.'
                )}
              </p>
            )}
          </form>
        </Dialog>
      )}
    </>
  )
}
