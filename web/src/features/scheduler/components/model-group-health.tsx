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

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { Dialog } from '@/components/dialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { schedulerLabel } from '../lib/labels'
import type { ModelGroupHealth, SchedulerChannel } from '../types'
import { SoftAdmissionStatus } from './channel-stability-status'
import { ManualProbeButton } from './manual-probe-button'
import { RecoveryStatus } from './recovery-status'

export function ModelGroupHealthStatus(props: {
  channel: SchedulerChannel
  canOperate: boolean
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [open, setOpen] = useState(false)
  const stats = props.channel.model_stats ?? []
  const circuits = stats
    .filter((entry) => entry.health === 'open' || entry.health === 'half_open')
    .sort(
      (a, b) =>
        Number(a.recovery_reason === 'probe_model_not_selected') -
        Number(b.recovery_reason === 'probe_model_not_selected')
    )
  const channelUnavailable = ['disabled', 'paused', 'quarantined'].includes(
    props.channel.health
  )
  const columns: StaticDataTableColumn<ModelGroupHealth>[] = [
    {
      id: 'model',
      header: t('Model'),
      cell: (entry) => (
        <span className='break-all whitespace-normal'>{entry.model}</span>
      ),
    },
    {
      id: 'group',
      header: t('Group'),
      cell: (entry) => entry.group || t('Legacy group not recorded'),
    },
    {
      id: 'health',
      header: t('Routing health'),
      cell: (entry) => (
        <Badge variant={entry.health === 'open' ? 'destructive' : 'outline'}>
          {schedulerLabel(entry.health, t)}
        </Badge>
      ),
    },
    {
      id: 'attempts',
      header: t('Upstream health samples'),
      cell: (entry) => (
        <div className='min-w-40 text-xs whitespace-normal'>
          <p>
            {t('{{success}} succeeded · {{failure}} failed', {
              success: formatNumber(entry.successes, locale),
              failure: formatNumber(entry.failures, locale),
            })}
          </p>
          <p>
            {t('Consecutive failures: {{count}}', {
              count: entry.consecutive_failures,
            })}
          </p>
          {entry.last_failure_reason && (
            <p className='text-destructive'>
              {t('Last failure: {{reason}}', {
                reason: schedulerLabel(entry.last_failure_reason, t),
              })}
            </p>
          )}
        </div>
      ),
    },
    {
      id: 'soft-admission',
      header: t('New-session admission'),
      cell: (entry) => (
        <div className='min-w-48 whitespace-normal'>
          {(entry.soft_admission_percent ?? 100) >= 100 ? (
            t('Normal admission')
          ) : (
            <SoftAdmissionStatus state={entry} />
          )}
        </div>
      ),
    },
    {
      id: 'recovery',
      header: t('Recovery (Beijing time)'),
      cell: (entry) => (
        <div className='min-w-56 space-y-1 whitespace-normal'>
          <RecoveryStatus state={entry} health={entry.health} />
          {(entry.health === 'open' || entry.health === 'half_open') && (
            <ManualProbeButton
              channelId={props.channel.id}
              model={entry.model}
              group={entry.group}
              state={entry}
              canOperate={props.canOperate && !channelUnavailable}
            />
          )}
        </div>
      ),
    },
  ]
  let label = schedulerLabel(props.channel.health, t)
  if (!channelUnavailable && circuits.length > 0)
    label = t('{{count}} model/group circuits open', { count: circuits.length })
  if (
    !channelUnavailable &&
    circuits.length === 0 &&
    props.channel.health === 'open'
  )
    label = t('Circuit scope not recorded')
  return (
    <div className='space-y-1'>
      <Badge
        variant={
          channelUnavailable ||
          circuits.length > 0 ||
          props.channel.health === 'open'
            ? 'destructive'
            : 'outline'
        }
      >
        {label}
      </Badge>
      {!channelUnavailable && circuits.length > 0 && (
        <div className='space-y-1 text-xs'>
          <p className='text-muted-foreground'>
            {t('Only the listed model/group circuits are blocked.')}
          </p>
          {circuits.slice(0, 3).map((entry) => (
            <div key={`${entry.model}:${entry.group}`} className='space-y-1'>
              <p className='text-destructive break-words'>
                {entry.model} · {entry.group || t('Legacy group not recorded')}
                ：
                {schedulerLabel(
                  entry.last_failure_reason || 'circuit_opened_after_failures',
                  t
                )}{' '}
                ·{' '}
                {t('{{count}} consecutive failures', {
                  count: entry.consecutive_failures,
                })}
              </p>
              <ManualProbeButton
                channelId={props.channel.id}
                model={entry.model}
                group={entry.group}
                state={entry}
                canOperate={props.canOperate}
              />
            </div>
          ))}
          {circuits.length > 3 && (
            <p className='text-muted-foreground'>
              {t(
                '{{count}} more circuits; open model/group health for details.',
                { count: circuits.length - 3 }
              )}
            </p>
          )}
        </div>
      )}
      <p className='text-muted-foreground text-xs'>
        {schedulerLabel(props.channel.policy.mode, t)}
      </p>
      {stats.length > 0 && (
        <Button
          size='sm'
          variant='ghost'
          onClick={() => setOpen(true)}
          aria-label={t('View model/group health for {{name}}', {
            name: props.channel.name,
          })}
        >
          {t('Model/group health')}
        </Button>
      )}
      {open && (
        <Dialog
          open
          onOpenChange={setOpen}
          title={t('Model/group health')}
          description={props.channel.name}
          contentClassName='sm:max-w-4xl'
          bodyClassName='space-y-3'
        >
          <p className='text-muted-foreground text-sm'>
            {t(
              'Health is isolated by model and group. Rows without recent samples do not prove availability.'
            )}
          </p>
          <StaticDataTable
            data={stats}
            columns={columns}
            getRowKey={(entry) => `${entry.model}:${entry.group}`}
            containerProps={{
              role: 'region',
              tabIndex: 0,
              'aria-label': t(
                'Model/group health. Scroll horizontally for all columns.'
              ),
            }}
          />
        </Dialog>
      )}
    </div>
  )
}
