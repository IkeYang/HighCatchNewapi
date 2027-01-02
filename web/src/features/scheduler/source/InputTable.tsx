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
import { useTranslation } from 'react-i18next'

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { Progress } from '@/components/ui/progress'

import { usePoolText } from '../pools/labels'
import {
  oldValue,
  validValue,
  type InputData,
  type InputName,
  type InputRow,
  type Edits,
} from './operating'

type Props = {
  channel?: number
  data: InputData
  edits: Edits
  locked: boolean
  edit: (id: number, field: InputName, value: string) => void
}

function sourceFor(row: InputRow, field: InputName) {
  if (field === 'cost_rate') return row.cost_source
  if (field === 'cache_pct') return row.cache_source
  return row.quality_source
}

export function InputTable(props: Props) {
  const { t } = useTranslation()
  const { number, pct, word, rate } = usePoolText()
  const all = props.data.model === '*'
  const labels = {
    cost_rate: t('Purchase rate'),
    q_pct: t('Intelligence (%)'),
    cache_pct: t('Cache hit (%)'),
  }
  const origins: Record<string, string> = {
    supplier_api: t('Supplier API'),
    dmit_key_rate: `DMIT1 · ${t('Effective rate')}`,
    dmit_window: t('Rolling quality during monitoring breaks'),
    dmit_dual: `DMIT1 · ${t('Valid dual results')}`,
    cold_lower_bound: t('No matching usage'),
    native_manual: t('Native override'),
    manual_rate: t('Group default'),
    manual: t('Group default'),
    quality_api: t('Quality API'),
    quality_events: t('Quality API'),
    sub: t('SUB usage'),
    sub_hourly_account_average: t('SUB one-hour account average'),
    sub_account_all_groups_60m: t('SUB cache · All groups · 1h'),
    observed: t('Measured in V7'),
    verified_rate: t('Verified rate'),
    approved_fallback: t('Confirmed fallback'),
  }
  function editor(row: InputRow, field: InputName) {
    const draft = props.edits[row.channel_id]
    const raw = draft?.[field] ?? oldValue(row.saved[field])
    const manual = Boolean(raw.trim())
    const valid = validValue(raw, field === 'cost_rate')
    const effective = row[field]
    let automatic = ''
    if (effective != null) {
      automatic = field === 'cache_pct' ? number(effective) : String(effective)
    }
    let hint =
      origins[sourceFor(row, field)] ??
      (props.data.fixed_gateway ? t('Waiting for data') : t('API unavailable'))
    let placeholder = automatic || t('Enter manually')
    let missing = effective == null
    if (all && field !== 'cost_rate') {
      const count = field === 'q_pct' ? row.quality_models : row.cache_models
      const accountAverageSource =
        field === 'q_pct'
          ? sourceFor(row, field) === 'quality_api'
          : sourceFor(row, field) === 'sub_hourly_account_average'
      if (count > 0 && accountAverageSource) {
        hint = `${hint} · ${number(count)} / ${number(row.model_count)} ${t('Models contributing to average')}`
        missing = false
        placeholder = automatic || t('Account average')
      }
    }
    const clearing =
      draft?.[field] != null && !manual && row.saved[field] != null
    if (clearing) {
      hint = t('Restore automatic')
      missing = false
      placeholder = t('Automatic')
    }
    if (missing && field === 'cache_pct' && props.data.sub_at > 0) {
      hint = t('No matching usage')
    }
    if (missing && field === 'q_pct' && props.data.quality_at > 0) {
      hint = t('No recent account score')
    }
    // Removing a saved override requires fresh automatic values from the server.
    const reading = manual ? Number(raw) : effective
    const showMeter =
      props.data.fixed_gateway &&
      field !== 'cost_rate' &&
      !clearing &&
      valid &&
      reading != null &&
      Number.isFinite(reading)
    if (manual) hint = t('Manual')
    if (!valid) hint = t('Invalid value')
    return (
      <div className='flex min-w-28 flex-col items-start gap-1 py-0.5'>
        <Input
          value={raw}
          inputMode='decimal'
          autoComplete='off'
          maxLength={10}
          aria-label={`${labels[field]} #${row.channel_id}`}
          disabled={props.locked}
          aria-invalid={!valid}
          className='placeholder:text-foreground/65 h-8 w-32 max-w-full tabular-nums'
          placeholder={placeholder}
          onChange={(e) =>
            props.edit(row.channel_id, field, e.currentTarget.value)
          }
        />
        {showMeter && (
          <Progress
            value={reading}
            aria-label={`${labels[field]} #${row.channel_id}`}
            className={
              field === 'q_pct'
                ? 'w-32 max-w-full [&_[data-slot=progress-indicator]]:bg-teal-600 dark:[&_[data-slot=progress-indicator]]:bg-teal-400'
                : 'w-32 max-w-full [&_[data-slot=progress-indicator]]:bg-indigo-500 dark:[&_[data-slot=progress-indicator]]:bg-indigo-400'
            }
          />
        )}
        <span
          className={
            !valid || (!manual && missing)
              ? 'text-xs font-medium text-amber-700 dark:text-amber-400'
              : 'text-muted-foreground text-xs'
          }
        >
          {hint}
        </span>
      </div>
    )
  }
  const sorted = [...props.data.entries].sort(
    (a, b) =>
      Number(b.channel_id === props.channel) -
        Number(a.channel_id === props.channel) ||
      Number(a.cost_rate != null) - Number(b.cost_rate != null) ||
      a.channel_id - b.channel_id
  )
  const columns: StaticDataTableColumn<InputRow>[] = [
    {
      id: 'name',
      header: t('Channel'),
      cell: (r) => (
        <div className='flex min-w-32 flex-col gap-0.5'>
          <span className='max-w-56 truncate font-medium' title={r.name}>
            {r.name}
          </span>
          <span className='text-muted-foreground text-xs'>
            #{r.channel_id} ·{' '}
            {all ? `${number(r.model_count)} ${t('Models')}` : r.actual_model}
          </span>
        </div>
      ),
    },
    {
      id: 'rate',
      header: labels.cost_rate,
      cell: (row) => editor(row, 'cost_rate'),
    },
    {
      id: 'quality',
      header: labels.q_pct,
      cell: (row) => editor(row, 'q_pct'),
    },
    {
      id: 'cache',
      header: labels.cache_pct,
      cell: (row) => (
        <>
          {editor(row, 'cache_pct')}
          {row.sub_cache && (
            <span className='text-muted-foreground text-xs tabular-nums'>
              {row.sub_cache.scope === 'all_groups'
                ? t('SUB cache · All groups · 1h')
                : t('SUB group cache (historical)')}{' '}
              {pct(row.sub_cache.cache_pct)} · {t('Models')}{' '}
              {number(row.sub_cache.model_count)} · {t('Requests')}{' '}
              {number(row.sub_cache.requests)}
              {row.sub_cache.scope === 'all_groups' && (
                <span className='block'>
                  {t('This group')} {pct(row.sub_cache.group_hour?.cache_pct)} ·{' '}
                  {t('Requests')} {number(row.sub_cache.group_hour?.requests)}
                </span>
              )}
            </span>
          )}
        </>
      ),
    },
    {
      id: 'state',
      header: t('Planning status'),
      cell: (row) => (
        <div className='flex min-w-28 flex-col items-start gap-1'>
          <Badge variant={row.selected > 0 ? 'secondary' : 'outline'}>
            {word(row.state)}
          </Badge>
          {row.selected > 0 && (
            <span className='text-muted-foreground text-xs'>
              {all
                ? `${number(row.selected)} ${t('Models')}`
                : pct(row.share * 100)}
            </span>
          )}
          {row.cost_rate != null &&
            props.data.net_rate != null &&
            row.cost_rate > props.data.net_rate && (
              <span className='text-destructive text-xs'>
                {t('Above income')} {rate(props.data.net_rate)}
              </span>
            )}
        </div>
      ),
    },
  ]
  if (!sorted.length) {
    return <EmptyState title={t('No eligible channels')} className='min-h-32' />
  }
  return (
    <StaticDataTable
      columns={columns}
      data={sorted}
      getRowClassName={(r) =>
        r.channel_id === props.channel ? 'bg-accent' : undefined
      }
      getRowKey={(r) => r.channel_id}
    />
  )
}
