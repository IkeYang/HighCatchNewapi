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
import { useMutation } from '@tanstack/react-query'
import { useBlocker } from '@tanstack/react-router'
import { useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { StaticDataTable } from '@/components/data-table'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Field, FieldLabel } from '@/components/ui/field'
import { Textarea } from '@/components/ui/textarea'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { preview } from './api'
import { Binding } from './Binding'
import { Block, Numeric, Pick, State } from './Fields'
import { usePoolText } from './labels'
import { Members } from './Members'
import { PolicyRules } from './PolicyRules'
import type { Panel, Policy, Preview } from './types'
import { initialPolicy, policySchema, rowIsCurrent } from './validation'

export default function Strategy(props: Panel) {
  const { t } = useTranslation()
  const { pools, word, pct, money, clock, rate } = usePoolText()
  const cfg = props.pool
  const route = `/pools/${cfg.pool_id}`
  const scope = [pools[cfg.pool_id], props.model].join(' · ')
  const [version, setVersion] = useState(cfg.version)
  const form = useForm<Policy>({
    resolver: zodResolver(policySchema),
    mode: 'onChange',
    defaultValues: initialPolicy(props),
  })
  const policy = form.watch()
  const dirty = form.formState.isDirty
  const valid =
    policySchema.safeParse(policy).success &&
    rowIsCurrent(policy, props.entries)
  const blocker = useBlocker({
    shouldBlockFn: () => dirty,
    enableBeforeUnload: dirty,
    withResolver: true,
  })
  const run = useMutation({
    mutationFn: () =>
      preview<Preview>(`${route}/simulate`, {
        model: props.model,
        base_version: version,
        draft_id: props.modelSettings?.draft_id,
      }),
    retry: false,
    meta: { errorToast: false },
  })
  const stale = version !== cfg.version
  const result =
    run.data?.version === cfg.version && !dirty ? run.data : undefined
  const plan = result?.plan
  const disabled = !props.canOperate || stale
  const update = (patch: Partial<Policy>) => {
    for (const field of Object.keys(patch) as (keyof Policy)[]) {
      const value = patch[field]
      if (value !== undefined) {
        form.setValue(field, value, { shouldDirty: true, shouldValidate: true })
      }
    }
    run.reset()
  }
  const draft = props.modelSettings?.draft_id
  const publish = () =>
    props.confirm({
      title: t('Publish this policy'),
      detail: [
        scope,
        word(policy.strategy),
        t('Publishing does not change the execution mode.'),
        `${t('Source concentration')} ${pct(
          (result?.concentration ?? 0) * 100
        )}`,
      ].join(' · '),
      sensitive: true,
      danger: props.modelSettings?.mode === 'active',
      method: 'post',
      url: `${route}/publish`,
      body: {
        model: props.model,
        draft_id: draft,
        input_digest: result?.input_digest,
        base_version: version,
      },
      onSuccess: (data) => {
        setVersion(data.version)
        run.reset()
        form.reset(policy)
      },
    })
  if (!cfg.binding || !props.model) return <Binding {...props} />
  return (
    <div className='flex flex-col gap-4'>
      {stale && (
        <Alert variant='destructive'>
          <AlertDescription>
            {t(
              'Configuration changed or the preview expired. Reload and compare before retrying.'
            )}
            <Button
              variant='outline'
              onClick={() => {
                setVersion(cfg.version)
                form.reset(initialPolicy(props))
                run.reset()
              }}
            >
              {t('Reload')}
            </Button>
          </AlertDescription>
        </Alert>
      )}
      <form
        className='flex flex-col gap-4'
        onSubmit={form.handleSubmit((values) => {
          props.confirm({
            title: t('Save draft'),
            detail: [scope, t('No traffic changes until you publish.')].join(
              ' · '
            ),
            url: `${route}/draft`,
            body: { ...values, base_version: version },
            onSuccess: (result) => {
              setVersion(result.version)
              form.reset(values)
              run.reset()
            },
          })
        })}
      >
        <PolicyRules {...props} policy={policy} update={update} />
        <Members
          entries={props.entries}
          disabled={disabled}
          policy={policy}
          onChange={(members) => update({ members })}
        />
        {!valid && (
          <Alert variant='destructive'>
            <AlertDescription>
              {t(
                'Check shares, channel roles, weights, targets and cumulative limits.'
              )}
            </AlertDescription>
          </Alert>
        )}
        <div className='bg-card flex flex-wrap items-center justify-between gap-2 rounded-xl border p-3'>
          <span className='text-muted-foreground text-xs'>
            {scope} · v{version} ·{' '}
            {dirty ? t('Unsaved changes') : word(policy.strategy)}
          </span>
          <div className='flex flex-wrap gap-2'>
            <Button
              variant='outline'
              type='submit'
              disabled={disabled || !valid || (Boolean(draft) && !dirty)}
            >
              {t('Save draft')}
            </Button>
            <Button
              type='button'
              variant='secondary'
              disabled={!draft || dirty || stale || run.isPending}
              onClick={() => run.mutate()}
            >
              {t('Preview draft')}
            </Button>
            <Button
              type='button'
              disabled={
                !draft ||
                !props.sensitive ||
                !result ||
                stale ||
                !valid ||
                !plan ||
                plan.status === 'failed' ||
                plan.valid_until <= Date.now() / 1000
              }
              onClick={publish}
            >
              {t('Publish')}
            </Button>
          </div>
        </div>
      </form>
      {run.isError && (
        <Alert variant='destructive'>
          <AlertDescription>
            {getServerErrorMessage(run.error, t('Operation failed'))}
          </AlertDescription>
        </Alert>
      )}
      {plan && result && (
        <Block
          title={t('Change impact')}
          description={`${t('Plan expires')} · ${clock(plan.valid_until)} UTC+8`}
          actions={<State value={plan.status} />}
        >
          <div className='flex flex-wrap gap-4 text-sm tabular-nums'>
            <span>
              {plan.pricing_basis === 'sub_rate_5'
                ? t('Estimated spread')
                : t('Estimated unit profit')}{' '}
              ·{' '}
              {plan.pricing_basis === 'sub_rate_5'
                ? rate(
                    result.margin_micros == null
                      ? null
                      : result.margin_micros / 1e6
                  )
                : money(result.margin_micros, plan.currency)}
            </span>
            <span>
              {t('Source concentration')} · {pct(100 * result.concentration)}
            </span>
            <span>
              {t('Required cache on new input')} ·{' '}
              {pct(plan.plan?.required_pct)}
            </span>
            <span>
              {t('Shortfall')} · {pct(plan.plan?.shortfall_pp)}
            </span>
          </div>
          <StaticDataTable
            data={plan.lanes}
            getRowKey={(r) => r.channel_id}
            columns={[
              {
                id: 'channel',
                header: t('Channel'),
                cell: (r) =>
                  props.entries.find((e) => e.channel_id === r.channel_id)
                    ?.name ?? `#${r.channel_id}`,
              },
              {
                id: 'current',
                header: t('Current'),
                cell: (r) =>
                  pct(
                    (result.current?.lanes.find(
                      (e) => e.channel_id === r.channel_id
                    )?.share ?? 0) * 100
                  ),
              },
              {
                id: 'draft',
                header: t('Draft'),
                cell: (r) => pct(r.share * 100),
              },
              {
                id: 'why',
                header: t('Reason'),
                cell: (r) => <State value={r.reason} />,
              },
            ]}
          />
          {(plan.warnings.length > 0 || !plan.plan) && (
            <Alert>
              <AlertDescription>
                {plan.warnings.map((v) => word(v)).join(' · ') ||
                  t('Insufficient evidence')}
              </AlertDescription>
            </Alert>
          )}
        </Block>
      )}
      <Execution
        {...props}
        onSaved={(n) => {
          setVersion(n)
          run.reset()
        }}
        disabled={dirty || stale}
      />
      <Binding {...props} />
      {blocker.status === 'blocked' && (
        <ConfirmDialog
          open
          onOpenChange={(v) => {
            if (!v) blocker.reset()
          }}
          title={t('Discard unsaved changes?')}
          desc={t('Leaving this view will discard unsaved changes.')}
          confirmText={t('Discard')}
          destructive
          handleConfirm={blocker.proceed}
        />
      )}
    </div>
  )
}

function Execution(
  props: Panel & { onSaved: (version: number) => void; disabled: boolean }
) {
  const { t } = useTranslation()
  const { pools, word, pct } = usePoolText()
  const [mode, setMode] = useState<string>(
    props.pool.fixed_gateway && props.modelSettings?.mode === 'active'
      ? 'active'
      : 'shadow'
  )
  const [percent, setPercent] = useState(props.pool.fixed_gateway ? 100 : 5)
  const [allow, setAllow] = useState('')
  const customers = allow.trim() ? allow.trim().split(/\s+/) : []
  const invalid =
    customers.length > 200 || customers.some((s) => !/^[0-9a-f]{64}$/.test(s))
  const manual =
    !props.pool.fixed_gateway && props.pool.pool_id === 'K' && mode === 'active'
  const ready =
    props.sensitive &&
    !props.disabled &&
    Boolean(props.modelSettings?.current) &&
    !props.pool.global_stop &&
    props.pool.engine_mode !== 'observe' &&
    props.pool.leader &&
    props.pool.ledger_ready
  return (
    <Block
      title={t('Execution mode')}
      description={
        props.pool.fixed_gateway
          ? t(
              'Shadow only calculates the plan. Fixed keys can forward requests in active mode with a valid plan.'
            )
          : t(
              'Shadow records a comparison without sending an extra request. Rollout uses a stable customer cohort.'
            )
      }
      actions={
        <State value={props.pool.effective_modes[props.model] ?? 'off'} />
      }
    >
      <div className='flex flex-wrap items-end gap-4'>
        <Pick
          label={t('Mode')}
          value={mode}
          items={['shadow', 'active'].map((v) => ({
            value: v,
            label: word(v),
          }))}
          onChange={setMode}
        />
        {mode === 'active' && !props.pool.fixed_gateway && (
          <div className='w-40'>
            <Numeric
              label={t('Rollout (%)')}
              value={percent}
              disabled={manual && customers.length > 0}
              onChange={setPercent}
            />
          </div>
        )}
        <Button
          disabled={
            !ready ||
            (mode === 'active' &&
              (!props.summary?.plan?.plan ||
                invalid ||
                !(percent > 0 && percent <= 100) ||
                Boolean(props.summary?.stats.freeze_reason)))
          }
          onClick={() =>
            props.confirm({
              title: t('Change execution mode'),
              sensitive: true,
              danger: props.pool.fixed_gateway || mode === 'active',
              detail: [
                pools[props.pool.pool_id],
                props.model,
                word(mode),
                props.pool.fixed_gateway && mode === 'shadow'
                  ? t(
                      'Fixed keys will stop routing this model. They cannot fall back to native routing.'
                    )
                  : '',
                mode === 'active' ? pct(percent) : '',
                manual ? `${t('Customers')} · ${customers.length}` : '',
              ]
                .filter(Boolean)
                .join(' · '),
              url: `/pools/${props.pool.pool_id}/mode`,
              body: {
                model: props.model,
                mode,
                rollout_bp: Math.round(percent * 100),
                customer_allowlist: manual ? customers : [],
                base_version: props.pool.version,
              },
              onSuccess: (data) => props.onSaved(data.version),
            })
          }
        >
          {t('Apply mode')}
        </Button>
      </div>
      {manual && (
        <Field>
          <FieldLabel htmlFor='cohort'>
            {t(
              'Optional anonymous cohort IDs, one per line. Overrides rollout percentage.'
            )}
          </FieldLabel>
          <Textarea
            id='cohort'
            value={allow}
            onChange={(e) => setAllow(e.target.value)}
            aria-invalid={invalid}
          />
        </Field>
      )}
      {props.pool.engine_mode === 'observe' && (
        <p className='text-muted-foreground text-sm'>
          {t(
            'The original scheduler is observing. Only offline simulation is available.'
          )}
        </p>
      )}
    </Block>
  )
}
