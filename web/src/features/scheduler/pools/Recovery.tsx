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
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { EmptyState } from '@/components/empty-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'

import { SoftAdmissionStatus } from '../components/channel-stability-status'
import { ManualProbeButton } from '../components/manual-probe-button'
import { RecoveryStatus } from '../components/recovery-status'
import { Drain, Recheck } from './ChannelTable'
import { Block, Pick, State } from './Fields'
import { usePoolText } from './labels'
import { poolMetric } from './metric'
import type { Panel } from './types'

export default function Recovery(props: Panel) {
  const { t } = useTranslation()
  const { word, clock, number, pct, money, pools } = usePoolText()
  const [chosen, setChosen] = useState(0)
  const entry =
    props.entries.find((e) => e.channel_id === chosen) ?? props.entries[0]
  if (!entry) return <EmptyState title={t('No matching channels')} />
  const current = props.native.channels.find((c) => c.id === entry.channel_id)
  const technical = poolMetric(props, entry)
  const summary = props.summary
  const plan = summary?.plan
  const lane = plan?.lanes.find((l) => l.channel_id === entry.channel_id)
  const cfg = props.pool
  const stats = summary?.stats
  const affected = props.pools
    .filter((p) => p.binding && entry.groups.includes(p.binding.hc_group))
    .map((p) => pools[p.pool_id])
  const area = [
    entry.name,
    affected.join(' / '),
    entry.groups.join(' / '),
    entry.models.join(' / '),
  ].join(' · ')
  const globalChange = (
    action: 'restore-admission' | 'soft-exit',
    enabled: boolean
  ) => {
    const restore = action === 'restore-admission'
    let title = t('Revoke global soft exit')
    if (restore) title = t('Restore full scheduling')
    else if (enabled) title = t('Global soft exit')
    props.confirm({
      title,
      detail: `${area} · ${
        restore
          ? t(
              'Restores 100% new-session admission for all models and groups. New failures can trigger protection again.'
            )
          : t('This change affects every group and model on this channel.')
      }`,
      danger: true,
      url: `/api/channel/scheduler/channels/${entry.channel_id}/${action}`,
      body: { enabled, scope: 'global', confirmed: true },
    })
  }
  const warning =
    stats?.freeze_reason ||
    (['loss', 'no_route', 'thin', 'relax'].includes(stats?.decision ?? '')
      ? stats?.decision
      : '')
  const config = props.native.config ?? props.native
  const limit = technical?.soft_next_recovery_at ?? 0
  const left = Math.max(0, limit - Math.floor(Date.now() / 1000))
  const blocked =
    technical?.health === 'open' || technical?.health === 'half_open'
  const disabled =
    !props.canOperate ||
    current?.status !== 1 ||
    current.policy.mode === 'paused'
  return (
    <div className='flex flex-col gap-4'>
      {warning && (
        <Alert variant='destructive'>
          <AlertDescription className='flex flex-wrap items-center justify-between gap-3'>
            <span>
              {word(warning)} · {t('Last delivery')} #
              {stats?.selected_channel_id} ·{' '}
              {money(stats?.estimated_loss_micros, plan?.currency)} ·{' '}
              {clock(stats?.last_request_at)} UTC+8
            </span>
            <Button
              variant='outline'
              size='sm'
              disabled={!props.canOperate}
              onClick={() =>
                props.confirm({
                  title: t('Acknowledge alert'),
                  detail: t(
                    'Acknowledging an alert does not change routing or clear the cause.'
                  ),
                  method: 'post',
                  url: `/pools/${cfg.pool_id}/acknowledge`,
                  body: {
                    base_version: cfg.version,
                    model: props.model,
                    kind: warning,
                  },
                })
              }
            >
              {t('Acknowledge alert')}
            </Button>
          </AlertDescription>
        </Alert>
      )}
      <div className='flex flex-wrap items-center justify-between gap-2'>
        <Pick
          compact
          label={t('Channel')}
          value={String(entry.channel_id)}
          onChange={(v) => setChosen(Number(v))}
          items={props.entries.map((c) => ({
            label: `${c.name} · #${c.channel_id}`,
            value: String(c.channel_id),
          }))}
        />
        <div className='flex flex-wrap gap-2'>
          <Drain {...props} entry={entry} />
          <Drain {...props} entry={entry} all />
        </div>
      </div>
      <div className='grid gap-4 lg:grid-cols-2'>
        <Block
          title={t('Technical recovery')}
          description={`${props.model} · ${cfg.binding?.hc_group}`}
          actions={<State value={technical?.health ?? 'unknown'} />}
        >
          {!!technical && (
            <>
              <div className='text-2xl font-semibold tabular-nums'>
                {pct(technical.soft_admission_percent)}{' '}
                <span className='text-muted-foreground text-xs font-normal'>
                  {t('Admission')}
                </span>
              </div>
              <SoftAdmissionStatus state={technical} />
              <RecoveryStatus state={technical} health={technical.health} />
              <div className='flex flex-wrap gap-2 text-xs'>
                {[5, 10, 25, 50, 100].map((v) => (
                  <span
                    key={v}
                    className={
                      technical.soft_admission_percent === v
                        ? 'bg-primary text-primary-foreground rounded-md px-3 py-1.5'
                        : 'bg-muted rounded-md px-3 py-1.5'
                    }
                  >
                    {v}%
                  </span>
                ))}
              </div>
              <p className='text-sm'>
                {t('Successful confirmations')} ·{' '}
                {number(technical.soft_recovery_successes)} /{' '}
                {(technical.soft_admission_percent ?? 100) < 25 ? 3 : 5} ·{' '}
                {t('Quiet period')} {number(left)} s
              </p>
              {blocked && !cfg.fixed_gateway && (
                <ManualProbeButton
                  channelId={entry.channel_id}
                  model={technical.model}
                  group={technical.group}
                  state={technical}
                  canOperate={props.canOperate}
                />
              )}
            </>
          )}
          {!technical && (
            <p className='text-muted-foreground text-sm'>
              {t('Waiting for real deliveries')}
            </p>
          )}
          <p className='text-muted-foreground text-xs'>
            {t(
              'The timer alone cannot restore traffic. Successful checks and real deliveries are required.'
            )}
          </p>
          <div className='text-muted-foreground text-xs'>
            {t('Circuit breaker')} ·{' '}
            {number(config.consecutive_failure_threshold)} /{' '}
            {number(config.error_rate_window)} ·{' '}
            {pct(config.error_rate_threshold_percent)} ·{' '}
            {number(config.peak_recovery_interval_minutes)} min
          </div>
        </Block>
        <Block
          title={t('Quality recovery')}
          actions={<State value={lane?.quality_state ?? 'unknown'} />}
          description={t('Quality checks do not reset technical admission.')}
        >
          <div className='text-2xl font-semibold tabular-nums'>
            {pct(lane?.q_pct)}{' '}
            <span className='text-muted-foreground text-xs font-normal'>
              n = {number(lane?.quality_n)}
            </span>
          </div>
          <div className='grid grid-cols-2 gap-3 text-sm'>
            <span>{t('Last check')}</span>
            <span>{clock(lane?.last_quality)} UTC+8</span>
            {cfg.fixed_gateway ? (
              <>
                <span>{t('Short-term protection')}</span>
                <span>
                  H ·{' '}
                  {plan?.short_quality_applied
                    ? pct(lane?.short_quality?.state?.h)
                    : t('Waiting for data')}
                </span>
              </>
            ) : (
              <>
                <span>{t('Hold until')}</span>
                <span>{clock(lane?.hold_until)} UTC+8</span>
                <span>{t('Distinct test sets')}</span>
                <span>{number(lane?.pass_sets)} / 2</span>
              </>
            )}
            <span>{t('Source ID')}</span>
            <span className='break-all'>{word(lane?.source_id)}</span>
          </div>
          <Recheck {...props} entry={entry} />
          <p className='text-muted-foreground text-xs'>
            {cfg.fixed_gateway
              ? t(
                  'DMIT1 controls retests. Recovery requires clearance and enough independent passing results.'
                )
              : t(
                  'Two failures in three checks start a hold. Two different test sets must pass, with the last pass after the hold.'
                )}
          </p>
        </Block>
      </div>
      <Block
        title={t('Global channel controls')}
        description={t(
          'This change affects every group and model on this channel.'
        )}
        actions={<State value={current?.policy.mode} />}
      >
        <p className='text-sm break-words'>{area}</p>
        <div className='flex flex-wrap gap-2'>
          <Button
            variant='outline'
            disabled={disabled}
            onClick={() =>
              globalChange('soft-exit', current?.policy.mode !== 'drain')
            }
          >
            {current?.policy.mode === 'drain'
              ? t('Revoke global soft exit')
              : t('Global soft exit')}
          </Button>
          <Button
            variant='destructive'
            disabled={disabled}
            onClick={() => globalChange('restore-admission', false)}
          >
            {t('Restore full scheduling')}
          </Button>
        </div>
      </Block>
    </div>
  )
}
