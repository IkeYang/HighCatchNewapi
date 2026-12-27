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
import { CheckCheck, Import, Search } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  InputGroup,
  InputGroupAddon,
  InputGroupInput,
} from '@/components/ui/input-group'

import { ConfirmChange } from '../pools/ConfirmChange'
import { Block } from '../pools/Fields'
import { usePoolText } from '../pools/labels'
import type { Action, Entry, Pool } from '../pools/types'
import { selectable, type SourceRow, type SourceSnapshot } from './types'

type Account = { local?: Entry; source?: SourceRow; name: string }
type Props = {
  group: Pool
  data?: SourceSnapshot
  disabled: boolean
  afterImport: () => void
  onQuality?: (entry: Entry) => void
  refreshSource?: () => void
}

export function Accounts(props: Props) {
  const { t } = useTranslation()
  const { number } = usePoolText()
  const [search, setSearch] = useState('')
  const [selected, setSelected] = useState<number[]>([])
  const [action, setAction] = useState<Action>()
  const data = props.data
  const group = props.group
  const current = new Map(
    (group.catalog ?? []).map((item) => [item.channel_id, item])
  )
  const visible: Account[] = []
  const lookup = search.trim().toLowerCase()
  const variants = {
    new: 'default',
    attach: 'default',
    linked: 'outline',
    changed: 'warning',
    restricted: 'warning',
  } as const
  const states = {
    linked: t('Connected'),
    new: t('New account'),
    attach: t('Add to this group'),
    restricted: t('Check permissions'),
    changed: t('Source changed'),
  }
  for (const row of data?.accounts ?? []) {
    visible.push({
      name: row.name,
      local: current.get(row.channel_id),
      source: row,
    })
    current.delete(row.channel_id)
  }
  for (const entry of current.values()) {
    visible.push({ name: entry.name, local: entry })
  }
  const matches = visible.filter((r) =>
    [
      r.name,
      String(r.source?.account_id ?? ''),
      String(r.local?.channel_id ?? ''),
    ].some((v) => v.toLowerCase().includes(lookup))
  )
  matches.sort(
    (a, b) =>
      Number(Boolean(b.source && selectable(b.source))) -
        Number(Boolean(a.source && selectable(a.source))) ||
      (a.source?.priority ?? 10) - (b.source?.priority ?? 10) ||
      a.name.localeCompare(b.name)
  )
  const candidates = data?.accounts.filter(selectable) ?? []
  const checked = candidates.filter((row) => selected.includes(row.account_id))
  const locked =
    props.disabled ||
    !group.leader ||
    (group.engine_mode !== 'observe' && !group.operations_enabled) ||
    Object.values(group.models).some((m) => m.mode !== 'off')
  const manual =
    (data?.accounts.filter(
      (row) =>
        row.priority_at_import != null ||
        row.state === 'changed' ||
        row.state === 'restricted'
    ).length ?? 0) + (data?.local_only.length ?? 0)
  const columns: StaticDataTableColumn<Account>[] = []
  if (candidates.length) {
    columns.push({
      id: 'choose',
      header: t('Select'),
      cell: ({ source }) =>
        source && selectable(source) ? (
          <Checkbox
            aria-label={`${t('Select')} ${source.name} #${source.account_id}`}
            checked={selected.includes(source.account_id)}
            disabled={
              locked ||
              (checked.length >= 32 && !selected.includes(source.account_id))
            }
            onCheckedChange={(on) =>
              setSelected((prev) =>
                on
                  ? [...prev, source.account_id]
                  : prev.filter((id) => id !== source.account_id)
              )
            }
          />
        ) : null,
    })
  }
  columns.push({
    id: 'name',
    header: t('Account'),
    cell: (row) => (
      <div className='flex min-w-40 flex-col gap-0.5 py-1'>
        <span className='max-w-80 truncate font-medium' title={row.name}>
          {row.name}
        </span>
        <span className='text-muted-foreground text-xs tabular-nums'>
          {row.source ? `SUB #${row.source.account_id}` : ''}
          {row.source && row.local ? ' · ' : ''}
          {row.local ? `${t('Channel')} #${row.local.channel_id}` : ''}
        </span>
      </div>
    ),
  })
  if (data) {
    columns.push(
      {
        id: 'priority',
        header: t('SUB priority'),
        cell: ({ source }) =>
          source?.priority_at_import != null ? (
            <span className='flex items-center gap-2'>
              <span className='tabular-nums'>
                {number(source.priority_at_import)} → {number(source.priority)}
              </span>
              <Badge variant='warning'>{t('SUB priority changed')}</Badge>
            </span>
          ) : (
            number(source?.priority)
          ),
      },
      {
        id: 'concurrency',
        header: t('Concurrency limit'),
        cell: ({ source }) => number(source?.concurrency),
      }
    )
  }
  columns.push(
    {
      id: 'models',
      header: data ? t('Allowed / declared models') : t('Models'),
      cell: ({ source, local }) =>
        source
          ? `${number(source.authorized_models)} / ${number(
              source.model_count
            )}`
          : number(local?.models.length),
    },
    {
      id: 'status',
      header: t('Status'),
      cell: ({ source, local }) => (
        <div className='flex items-center gap-1.5'>
          {local && (
            <Badge variant={local.enabled ? 'secondary' : 'warning'}>
              {local.enabled ? t('Enabled') : t('Disabled')}
            </Badge>
          )}
          {data && (
            <Badge variant={source ? variants[source.state] : 'warning'}>
              {source ? states[source.state] : t('Only in V7')}
            </Badge>
          )}
        </div>
      ),
    }
  )
  if (!data) {
    columns.splice(1, 0, {
      id: 'groups',
      header: t('Groups'),
      cell: ({ local }) => (
        <span className='text-muted-foreground'>
          {local?.groups.join(' · ')}
        </span>
      ),
    })
  }
  if (props.onQuality) {
    columns.push({
      id: 'quality',
      header: t('Intelligence history and tuning'),
      cell: ({ local }) =>
        local ? (
          <Button
            size='sm'
            variant='outline'
            disabled={props.disabled}
            aria-label={`${t('Intelligence history and tuning')} #${local.channel_id}`}
            onClick={() => props.onQuality?.(local)}
          >
            {t('Replay')}
          </Button>
        ) : (
          '—'
        ),
    })
  }
  function confirmImport() {
    if (!data || !checked.length || locked) return
    setAction({
      title: t('Import selected accounts'),
      detail: `${t(
        'Only add the selected accounts to this group. Keep existing channels and scheduling off.'
      )} ${checked.map((e) => `#${e.account_id}`).join(', ')}`,
      method: 'post',
      url: `/pools/${group.pool_id}/source/import`,
      body: {
        base_version: data.version,
        digest: data.digest,
        account_ids: checked.map((e) => e.account_id),
      },
      onSuccess: props.afterImport,
      onConflict: props.refreshSource,
    })
  }
  return (
    <Block
      title={data ? t('SUB comparison') : t('Connected accounts')}
      description={
        data
          ? t('Normal accounts only · SUB priority ≤ 5')
          : t('All models in this group. Fetch from SUB to compare accounts.')
      }
      actions={
        <InputGroup className='w-full sm:w-60'>
          <InputGroupAddon>
            <Search aria-hidden='true' />
          </InputGroupAddon>
          <InputGroupInput
            value={search}
            aria-label={t('Search by name or ID')}
            placeholder={t('Search by name or ID')}
            onChange={(e) => setSearch(e.currentTarget.value)}
          />
        </InputGroup>
      }
    >
      {data && (
        <div className='bg-muted/50 flex flex-wrap items-center gap-2 rounded-lg px-3 py-2.5 text-xs'>
          {candidates.length === 0 && manual === 0 && (
            <span className='inline-flex items-center gap-2' role='status'>
              <CheckCheck className='size-4' aria-hidden='true' />
              {t('No new accounts in this group')}
            </span>
          )}
          {manual > 0 && (
            <span>
              {t('Review required')} · {number(manual)} ·{' '}
              {t('Existing channels will not be overwritten or removed.')}
            </span>
          )}
          {candidates.length > 0 && (
            <>
              <span>
                {locked
                  ? t('Stop this group before importing accounts.')
                  : t('Select up to 32 accounts.')}
              </span>
              <div className='ml-auto flex flex-wrap items-center gap-2'>
                <Button
                  size='sm'
                  variant='outline'
                  disabled={locked}
                  onClick={() =>
                    setSelected(
                      checked.length
                        ? []
                        : candidates.slice(0, 32).map((row) => row.account_id)
                    )
                  }
                >
                  {checked.length
                    ? t('Clear selection')
                    : t('Select new accounts')}
                </Button>
                <Button
                  size='sm'
                  disabled={locked || !checked.length}
                  onClick={confirmImport}
                >
                  <Import aria-hidden='true' />
                  {t('Import selected')} · {number(checked.length)}
                </Button>
              </div>
            </>
          )}
        </div>
      )}
      {matches.length > 0 ? (
        <StaticDataTable
          columns={columns}
          data={matches}
          getRowKey={(row) =>
            row.source
              ? `s${row.source.account_id}`
              : `c${row.local?.channel_id}`
          }
        />
      ) : (
        <EmptyState title={t('No matching accounts')} className='min-h-32' />
      )}
      {action && (
        <ConfirmChange
          action={action}
          close={() => setAction(undefined)}
          allowed={!locked}
        />
      )}
    </Block>
  )
}
