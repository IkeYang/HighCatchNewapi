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
import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
} from '@/components/ui/accordion'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Field, FieldLabel } from '@/components/ui/field'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { preview, usePoolQuery } from './api'
import { Block, Numeric, Pick, State } from './Fields'
import { parseImportBatch } from './imports'
import { usePoolText } from './labels'
import type { Budget, Connections, Panel, Receipt, Settings } from './types'

export default function Integrations(props: Panel) {
  const { t } = useTranslation()
  const { money, number, word, clock } = usePoolText()
  const budget = usePoolQuery<Budget>(props, '/budget')
  const settings = usePoolQuery<Settings>(props, '/settings')
  const integrations = usePoolQuery<Connections>(props, '/integrations/status')
  const [extra, setExtra] = useState(0)
  const b = budget.data
  const cfg = settings.data
  const links = integrations.data
  if (budget.isError || settings.isError || integrations.isError) {
    return (
      <ErrorState
        title={t('Operation failed')}
        onRetry={() => {
          void budget.refetch()
          void settings.refetch()
          void integrations.refetch()
        }}
      />
    )
  }
  if (!b || !cfg || !links) {
    return <LoadingState message={t('Loading scheduler...')} />
  }
  const changeStop = () =>
    props.confirm({
      sensitive: true,
      danger: true,
      title: cfg.global_stop
        ? t('Release global stop')
        : t('Stop all V7 selection'),
      detail: t(
        'Applies to all pools and models. Existing sessions and pool drains are preserved.'
      ),
      url: '/settings',
      body: { base_version: cfg.version, global_stop: !cfg.global_stop },
    })
  return (
    <div className='flex flex-col gap-4'>
      <Block
        title={t('One shared probe budget')}
        description={`${b.day} · UTC+8 · ${t(
          'The ordinary daily limit is 1% of confirmed business spend.'
        )}`}
        actions={<State value={b.enabled ? 'active' : 'off'} />}
      >
        <div className='grid grid-cols-2 gap-3 sm:grid-cols-3 xl:grid-cols-6'>
          {[
            [t('Business spend'), b.business_paid_micros],
            [t('Daily limit'), b.limit_micros],
            [t('Approved extra'), b.extra_micros],
            [t('Reserved'), b.pending_micros],
            [t('Paid probes'), b.paid_micros],
            [t('Remaining'), b.available_micros],
          ].map(([label, value]) => (
            <div
              key={label}
              className='bg-muted/40 flex min-w-0 flex-col gap-2 rounded-lg p-3'
            >
              <div className='text-muted-foreground text-xs'>{label}</div>
              <strong className='text-lg break-all tabular-nums'>
                {money(Number(value), b.currency)}
              </strong>
            </div>
          ))}
        </div>
        <div className='flex flex-wrap gap-3 text-sm'>
          <span>
            {t('Available rounds')} · {number(b.rounds)}
          </span>
          <span>
            {t('Waiting for budget')} · {number(b.deferred)}
          </span>
          {Object.entries(b.by_category).map(([key, val]) => (
            <span key={key}>
              {word(key)} · {money(val, b.currency)}
            </span>
          ))}
        </div>
        {(!b.enabled || links.probes_disabled || b.overspent) && (
          <Alert variant={b.overspent ? 'destructive' : 'default'}>
            <AlertDescription>
              {links.probes_disabled && (
                <span>{t('Paid probes are disabled on this instance.')}</span>
              )}
              {!b.enabled && !links.probes_disabled && (
                <span>
                  {t(
                    'Budget enforcement is off. The original probe policy remains in effect.'
                  )}
                </span>
              )}
              {b.overspent && (
                <span>
                  {t('Budget exceeded. Nonessential checks are paused.')}
                </span>
              )}
            </AlertDescription>
          </Alert>
        )}
        <div className='flex flex-wrap items-end gap-3'>
          <div className='max-w-52'>
            <Numeric
              label={`${t('Emergency addition')} · ${b.currency}`}
              value={extra}
              min={0}
              max={9e9}
              step={0.01}
              onChange={setExtra}
              disabled={!props.sensitive}
            />
          </div>
          <Button
            variant='outline'
            disabled={
              !props.sensitive || !b.enabled || !(extra > 0 && extra <= 9e9)
            }
            onClick={() =>
              props.confirm({
                title: t('Approve emergency funds'),
                detail: [
                  money(Math.round(extra * 1e6), b.currency),
                  `${b.day} 23:59 UTC+8`,
                  t('Shared by all three pools'),
                ].join(' · '),
                danger: true,
                sensitive: true,
                method: 'post',
                url: '/budget/extra',
                body: {
                  amount_micros: Math.round(extra * 1e6),
                  currency: b.currency,
                  expires_at: new Date(`${b.day}T23:59:59+08:00`).toISOString(),
                  base_version: b.version,
                },
                onSuccess: () => setExtra(0),
              })
            }
          >
            {t('Approve emergency funds')}
          </Button>
        </div>
      </Block>
      <div className='grid items-start gap-4 lg:grid-cols-2'>
        <Block
          title={t('Data connections')}
          description={t('Last accepted batch')}
          actions={<span className='text-muted-foreground text-xs'>UTC+8</span>}
        >
          {links.feeds.map((feed) => (
            <div
              key={feed.name}
              className='flex flex-wrap items-center justify-between gap-2 border-b pb-2 text-sm'
            >
              <div className='flex flex-col gap-1'>
                <strong className='font-medium'>{word(feed.name)}</strong>
                <span className='text-muted-foreground text-xs'>
                  {clock(feed.last)} · {t('Accepted')}{' '}
                  {number(feed.receipt?.accepted)}
                </span>
              </div>
              <State value={feed.available ? 'ready' : 'unavailable'} />
              {feed.receipt?.field_errors?.slice(0, 3).map((issue) => (
                <p className='text-destructive w-full text-xs' key={issue.row}>
                  #{issue.row} · {word(issue.code)}
                </p>
              ))}
            </div>
          ))}
          <p className='text-muted-foreground text-xs'>
            {t('Pending checks')} · {number(links.jobs?.length ?? 0)} ·{' '}
            {t('Journal backlog')} · {number(links.pending)}
          </p>
          {links.jobs?.slice(0, 5).map((j) => (
            <div className='flex justify-between text-xs' key={j.job_id}>
              #{j.channel_id} · {j.actual_model}
              <State value={j.state} />
            </div>
          ))}
        </Block>
        {props.sensitive && (
          <ImportData {...props} settings={cfg} links={links} />
        )}
      </div>
      <Block
        title={t('Site settings')}
        description={t('Shared by all three pools')}
        actions={
          <Button
            variant='destructive'
            disabled={!props.sensitive}
            size='sm'
            onClick={changeStop}
          >
            {cfg.global_stop
              ? t('Release global stop')
              : t('Stop all V7 selection')}
          </Button>
        }
      >
        <SettingsForm key={cfg.version} {...props} settings={cfg} />
      </Block>
    </div>
  )
}

function ImportData(props: Panel & { settings: Settings; links: Connections }) {
  const { t } = useTranslation()
  const { word, number } = usePoolText()
  const [kind, setKind] = useState('quality-events')
  const [text, setText] = useState('')
  const batch = parseImportBatch(text)
  const validate = useMutation({
    mutationFn: () => preview<Receipt>('/imports/validate', { kind, batch }),
    retry: false,
    meta: { errorToast: false },
  })
  const result = validate.data
  return (
    <Block
      title={t('Validate and import')}
      description={t(
        'Paste one batch. Do not include API keys or customer content.'
      )}
    >
      <Pick
        label={t('Data source')}
        value={kind}
        items={props.links.feeds.map((f) => ({
          value: f.name,
          label: word(f.name),
        }))}
        onChange={(v) => {
          setKind(v)
          setText('')
          validate.reset()
        }}
      />
      <Textarea
        rows={6}
        aria-label={t('JSON batch')}
        value={text}
        spellCheck={false}
        autoComplete='off'
        className='max-h-72 font-mono text-xs'
        placeholder='{"producer":"…","events":[]}'
        onChange={(e) => {
          setText(e.target.value)
          validate.reset()
        }}
      />
      {text && !batch && (
        <p className='text-destructive text-xs'>
          {t('Invalid or sensitive batch. Limit 500 events and 1 MiB.')}
        </p>
      )}
      <div className='flex flex-wrap gap-2'>
        <Button
          size='sm'
          variant='outline'
          disabled={!batch || validate.isPending}
          onClick={() => validate.mutate()}
        >
          {t('Validate')}
        </Button>
        <Button
          size='sm'
          disabled={
            !batch || !result || result.rejected > 0 || result.accepted === 0
          }
          onClick={() =>
            props.confirm({
              title: t('Import data'),
              sensitive: true,
              method: 'post',
              detail: `${word(kind)} · ${number(result?.accepted)}`,
              url: '/imports/commit',
              body: {
                kind,
                batch,
                digest: result?.digest,
                base_version: props.settings.version,
              },
              onSuccess: () => {
                setText('')
                validate.reset()
              },
            })
          }
        >
          {t('Import data')}
        </Button>
      </div>
      {result && (
        <p role='status' className='text-xs'>
          {t('Accepted')} {result.accepted} · {t('Duplicates')}{' '}
          {result.duplicate} · {t('Quarantined')} {result.quarantined} ·{' '}
          {t('Rejected')} {result.rejected}
        </p>
      )}
      {result?.field_errors.slice(0, 10).map((row) => (
        <p key={row.row} className='text-destructive text-xs'>
          #{row.row} · {word(row.code)}
        </p>
      ))}
      {validate.isError && (
        <p role='alert'>
          {getServerErrorMessage(validate.error, t('Operation failed'))}
        </p>
      )}
    </Block>
  )
}

function SettingsForm(props: Panel & { settings: Settings }) {
  const { t } = useTranslation()
  const [draft, setDraft] = useState(props.settings)
  const field = (
    key: keyof Settings,
    label: string,
    max: number,
    min = 1,
    step = 1
  ) => (
    <Numeric
      label={label}
      min={min}
      max={max}
      step={step}
      disabled={!props.sensitive}
      value={Number(draft[key])}
      onChange={(v) => setDraft({ ...draft, [key]: v })}
    />
  )
  return (
    <form
      className='flex flex-col gap-3'
      onSubmit={(e) => {
        e.preventDefault()
        props.confirm({
          sensitive: true,
          title: t('Save site settings'),
          detail: t(
            'Applies to all pools and models. Existing sessions and pool drains are preserved.'
          ),
          url: '/settings',
          body: { ...draft, base_version: props.settings.version },
        })
      }}
    >
      <Field orientation='horizontal'>
        <Switch
          id='budget'
          checked={draft.budget_enabled}
          disabled={!props.sensitive}
          onCheckedChange={(v) => setDraft({ ...draft, budget_enabled: v })}
        />
        <FieldLabel htmlFor='budget'>
          {t('Enforce the shared budget')}
        </FieldLabel>
      </Field>
      <Accordion>
        <AccordionItem value='global'>
          <AccordionTrigger>
            {t('Planning and evidence windows')}
          </AccordionTrigger>
          <AccordionContent>
            <div className='grid gap-3 px-1 py-2 sm:grid-cols-3 xl:grid-cols-4'>
              {field('probe_upper_micros', t('Maximum micros per check'), 9e15)}
              {field('plan_minutes', t('Replan interval (min)'), 60)}
              {field('ttl_minutes', t('Plan lifetime (min)'), 1440)}
              {field('quality_days', t('Quality window (days)'), 90)}
              {field('fresh_hours', t('Evidence lifetime (hours)'), 2160)}
              {field('min_quality', t('Minimum quality rounds'), 10000)}
              {field('min_delivery', t('Minimum deliveries'), 10000)}
              {field('exposure_window', t('Exposure window (requests)'), 1000)}
              {field('exposure_days', t('Exposure window (days)'), 90)}
              {field('delivery_drop_pp', t('Delivery drop (pp)'), 100, 0, 0.01)}
              {field(
                'ttft_rise_pct',
                t('First token increase (%)'),
                1000,
                0,
                0.01
              )}
              {field('detail_days', t('Detail retention (days)'), 3650)}
              {field('archive_days', t('Audit retention (days)'), 3650)}
            </div>
          </AccordionContent>
        </AccordionItem>
      </Accordion>
      <div>
        <Button
          type='submit'
          disabled={
            !props.sensitive ||
            JSON.stringify(draft) === JSON.stringify(props.settings) ||
            draft.ttl_minutes < draft.plan_minutes ||
            draft.fresh_hours > draft.quality_days * 24 ||
            draft.detail_days <
              Math.max(draft.exposure_days, draft.quality_days) ||
            draft.archive_days < draft.detail_days
          }
        >
          {t('Save site settings')}
        </Button>
      </div>
    </form>
  )
}
