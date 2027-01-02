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
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Inbox, RefreshCw } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { Dialog } from '@/components/dialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { change, operationKey, read } from '../pools/api'
import { usePoolText } from '../pools/labels'
import { poolIds, type PoolId } from '../pools/types'

type Account = {
  monitor_id: number
  name: string
  channel_id: number
  channel_name?: string
  models: string[]
  source?: string
  pools: PoolId[]
  conflicts?: Partial<Record<PoolId, number>>
  state: string
  first_ms: number
  removed_ms?: number
  input_digest?: string
}
type Data = {
  synced_ms: number
  fresh: boolean
  writable: boolean
  configured: boolean
  rows: Account[]
}
type Props = { userId: number; open: boolean; setOpen: (open: boolean) => void }

function removed(row: Account) {
  return row.state === 'removed' || row.state === 'removed_changed'
}
function noticeId(row: Account) {
  return `${row.monitor_id}-${row.channel_id}-${row.removed_ms}`
}
function priority(row: Account) {
  if (removed(row)) return 0
  if (row.state === 'waiting') return 1
  if (['deleted', 'retired', 'kept'].includes(row.state)) return 4
  if (row.state === 'assigned') return 3
  return 2
}

function Identity({ row }: { row: Account }) {
  return (
    <div className='min-w-0 space-y-0.5 whitespace-normal'>
      <div className='font-medium wrap-anywhere'>{row.name}</div>
      <div className='text-muted-foreground text-xs'>
        DMIT1 #{row.monitor_id}
        {!!row.channel_id && ` · V7 #${row.channel_id}`}
      </div>
      {row.channel_name && row.channel_name !== row.name && (
        <div className='wrap-anywhere'>{row.channel_name}</div>
      )}
    </div>
  )
}

function Directory({
  rows,
  choose,
  writable,
}: {
  rows: Account[]
  choose: (row: Account) => void
  writable: boolean
}) {
  const { t } = useTranslation()
  const { clock, number } = usePoolText()
  const [search, setSearch] = useState('')
  const [pending, setPending] = useState(false)
  const states: Record<string, string> = {
    waiting: t('Awaiting group assignment'),
    removed: t('Removed from monitor'),
    removed_changed: t('Removed with a changed credential'),
    checking: t('Confirming absence'),
    assigned: t('Assigned'),
    monitor: t('Monitoring only'),
    syncing: t('Awaiting synchronisation'),
    revision_changed: t('Credential changed'),
    duplicate_credential: t('Credential already present'),
    invalid_credential: t('Unsupported upstream configuration'),
    models_changed: t('Model set changed'),
    missing_local: t('Channel not found'),
    kept: t('Kept in V7'),
    deleted: t('Deleted from V7'),
    retired: t('No longer monitored'),
  }
  const label = (row: Account) => states[row.state] ?? t('Review required')
  const needle = search.trim().toLowerCase()
  const filtered = rows
    .filter(
      (row) =>
        (!pending || priority(row) < 3) &&
        [
          row.name,
          row.source,
          row.channel_name,
          row.monitor_id,
          row.channel_id,
          ...row.pools,
          ...row.models,
          label(row),
        ]
          .join(' ')
          .toLowerCase()
          .includes(needle)
    )
    .sort(
      (a, b) =>
        priority(a) - priority(b) ||
        b.first_ms - a.first_ms ||
        a.monitor_id - b.monitor_id
    )
  const act = (row: Account) => {
    let action = t('Assign groups')
    if (row.state === 'assigned') action = t('Adjust groups')
    else if (removed(row)) action = t('Review removal')
    else if (row.state !== 'waiting') return null
    return (
      <Button
        variant={row.state === 'waiting' ? 'default' : 'outline'}
        size='sm'
        disabled={!writable || !row.input_digest}
        onClick={() => choose(row)}
      >
        {action}
      </Button>
    )
  }
  const badge = (row: Account) => (
    <Badge
      variant={removed(row) ? 'destructive' : 'secondary'}
      className='max-w-full whitespace-normal'
    >
      {label(row)}
    </Badge>
  )
  const scope = (row: Account) => (
    <div className='space-y-0.5'>
      <div>{row.pools.join(' · ') || '—'}</div>
      <div className='text-muted-foreground text-xs'>
        {row.models.join(' · ')}
      </div>
    </div>
  )
  const columns: StaticDataTableColumn<Account>[] = [
    {
      id: 'account',
      header: t('Account'),
      cell: (row) => <Identity row={row} />,
    },
    { id: 'scope', header: t('Groups and models'), cell: scope },
    { id: 'state', header: t('Status'), cell: badge },
    {
      id: 'first',
      header: t('First seen'),
      cell: (row) => (
        <div>
          <div>{clock(row.first_ms / 1000)}</div>
          <div className='text-muted-foreground text-xs'>{row.source}</div>
        </div>
      ),
    },
    { id: 'action', header: t('Actions'), cell: act },
  ]
  return (
    <div className='space-y-3'>
      <div className='flex flex-wrap items-center gap-2'>
        <Input
          type='search'
          className='w-full sm:max-w-xs'
          placeholder={t('Search accounts')}
          aria-label={t('Search accounts')}
          value={search}
          onChange={(e) => setSearch(e.target.value)}
        />
        <label className='flex items-center gap-2'>
          <Checkbox checked={pending} onCheckedChange={setPending} />
          {t('Needs attention')}
        </label>
        <span className='text-muted-foreground ms-auto text-xs'>
          {number(filtered.length)} / {number(rows.length)}
        </span>
      </div>
      <div className='hidden md:block'>
        <StaticDataTable
          data={filtered}
          columns={columns}
          getRowKey={noticeId}
        />
      </div>
      <div className='divide-y md:hidden'>
        {filtered.map((row) => (
          <div key={noticeId(row)} className='space-y-2 py-3'>
            <Identity row={row} />
            {scope(row)}
            <div className='text-muted-foreground text-xs'>
              {row.source} · {clock(row.first_ms / 1000)}
            </div>
            <div className='flex flex-wrap items-center justify-between gap-2'>
              {badge(row)}
              {act(row)}
            </div>
          </div>
        ))}
        {!filtered.length && <div className='p-4'>{t('No data')}</div>}
      </div>
    </div>
  )
}

function Details({ row }: { row: Account }) {
  const { t } = useTranslation()
  return (
    <div className='min-w-0 space-y-2 rounded-md border p-3 text-start'>
      <Identity row={row} />
      {!!row.pools.length && (
        <div className='flex flex-wrap items-center gap-1.5'>
          <span className='text-xs'>{t('Current groups')}</span>
          <span className='text-foreground font-medium'>
            {row.pools.join(' · ')}
          </span>
        </div>
      )}
      <div className='text-muted-foreground text-xs wrap-anywhere'>
        {row.models.join(' · ')}
      </div>
    </div>
  )
}

export default function Inventory(props: Props) {
  const { t } = useTranslation()
  const { clock, number } = usePoolText()
  const query = useQueryClient()
  const [chosen, choose] = useState<Account>()
  const [groups, setGroups] = useState<PoolId[]>([])
  const [ignored, ignore] = useState<string[]>([])
  const [deleting, setDeleting] = useState(false)
  const [message, setMessage] = useState('')
  const key = ['scheduler', props.userId, 'v7', 'inventory']
  const inventory = useQuery({
    queryKey: key,
    queryFn: ({ signal }) => read<Data>('/accounts', signal),
    retry: false,
    refetchInterval: 60000,
    refetchIntervalInBackground: false,
    meta: { errorToast: false },
  })
  const data = inventory.data
  const rows = data?.rows ?? []
  const writable = !!data?.writable && !inventory.isError
  const pending = rows.filter((r) => removed(r) || r.state === 'waiting')
  const auto =
    !props.open && writable
      ? rows.find((r) => removed(r) && !ignored.includes(noticeId(r)))
      : undefined
  const row = chosen ?? auto
  const adjusting = row?.state === 'assigned'
  const unchanged =
    adjusting &&
    poolIds.every((id) => row.pools.includes(id) === groups.includes(id))
  const stale =
    !!row &&
    (!writable ||
      !rows.some(
        (r) =>
          r.channel_id === row.channel_id &&
          r.monitor_id === row.monitor_id &&
          r.input_digest === row.input_digest &&
          r.state === row.state
      ))
  function close(r: Account) {
    if (removed(r)) ignore((list) => [...list, noticeId(r)])
    choose(undefined)
    setMessage('')
    setGroups([])
    setDeleting(false)
  }
  const save = useMutation({
    mutationFn: ({
      target,
      action,
    }: {
      target: Account
      action: 'assign' | 'reassign' | 'keep' | 'delete'
    }) =>
      change(
        '/accounts',
        'put',
        {
          monitor_id: target.monitor_id,
          channel_id: target.channel_id,
          input_digest: target.input_digest,
          action,
          confirm: true,
          pools:
            action === 'assign' || action === 'reassign'
              ? poolIds.filter((id) => groups.includes(id))
              : [],
        },
        operationKey()
      ),
    onSuccess: async (_, cmd) => {
      await query.invalidateQueries({
        queryKey: ['scheduler', props.userId, 'v7'],
        predicate: (q) => q.queryKey[4] !== 'preview',
      })
      close(cmd.target)
      toast.success(t('Saved'))
    },
    onError: (err) => {
      setMessage(getServerErrorMessage(err))
      void inventory.refetch()
    },
  })
  const groupName = {
    R: t('Rapid group'),
    F: t('Flagship group'),
    K: t('Official K group'),
  }
  const blocked = save.isPending || stale
  const warn = (stale || message) && (
    <div role='alert' className='text-destructive text-sm'>
      {message || t('The roster changed. Reopen this account.')}
    </div>
  )
  return (
    <>
      <Button
        variant='ghost'
        size='icon-sm'
        aria-label={t('Account inbox')}
        title={t('Account inbox')}
        className='relative'
        onClick={() => props.setOpen(true)}
      >
        <Inbox />
        {pending.length > 0 && (
          <span className='bg-primary text-primary-foreground absolute -end-1 -top-1 min-w-4 rounded-full px-1 text-[10px] leading-4'>
            {number(pending.length)}
          </span>
        )}
      </Button>
      <Dialog
        open={props.open}
        onOpenChange={props.setOpen}
        title={t('Account inbox')}
        contentClassName='sm:max-w-5xl'
        initialFocus={false}
        description={t(
          'New accounts stay disabled until you assign groups. V7 always asks before deleting a channel.'
        )}
      >
        <div className='space-y-3'>
          <div className='flex flex-wrap items-center gap-2'>
            <Badge variant='outline'>
              {t('Awaiting group assignment')} ·{' '}
              {number(rows.filter((r) => r.state === 'waiting').length)}
            </Badge>
            <Badge variant={rows.some(removed) ? 'destructive' : 'outline'}>
              {t('Removed from monitor')} ·{' '}
              {number(rows.filter(removed).length)}
            </Badge>
            {!!data?.synced_ms && (
              <span className='text-muted-foreground text-xs'>
                {clock(data.synced_ms / 1000)}
              </span>
            )}
            <Button
              className='ms-auto'
              size='sm'
              variant='outline'
              disabled={inventory.isFetching}
              onClick={() => void inventory.refetch()}
            >
              <RefreshCw />
              {t('Refresh')}
            </Button>
          </div>
          {inventory.isPending && <p>{t('Loading')}</p>}
          {inventory.isError && (
            <p role='alert' className='text-destructive'>
              {getServerErrorMessage(inventory.error)}
            </p>
          )}
          {data && !data.configured && (
            <p role='alert'>
              {t('Account synchronisation is not configured.')}
            </p>
          )}
          {data && !writable && (
            <p role='alert'>
              {t('Waiting for a fresh roster and an active scheduler.')}
            </p>
          )}
          {data && (
            <Directory
              rows={rows}
              writable={writable && !save.isPending}
              choose={(account) => {
                setGroups(
                  account.state === 'assigned' ? [...account.pools] : []
                )
                setMessage('')
                choose(account)
              }}
            />
          )}
        </div>
      </Dialog>
      {row && (row.state === 'waiting' || adjusting) && (
        <ConfirmDialog
          open
          className='grid-cols-1 [&_[data-slot=alert-dialog-description]]:w-full [&_[data-slot=alert-dialog-header]]:min-w-0'
          onOpenChange={(open) => {
            if (!open && !save.isPending) close(row)
          }}
          title={adjusting ? t('Adjust groups') : t('Assign groups')}
          desc={<Details row={row} />}
          confirmText={adjusting ? t('Apply groups') : t('Assign and enable')}
          isLoading={save.isPending}
          disabled={blocked || !groups.length || unchanged}
          handleConfirm={() =>
            save.mutate({
              target: row,
              action: adjusting ? 'reassign' : 'assign',
            })
          }
        >
          <fieldset className='min-w-0 space-y-2' disabled={blocked}>
            {adjusting && (
              <legend className='text-muted-foreground mb-2 text-sm'>
                {t(
                  'Select all groups to keep or join. Uncheck a group to leave it.'
                )}
              </legend>
            )}
            {poolIds.map((id) => {
              const current = row.pools.includes(id)
              const checked = groups.includes(id)
              const conflict = row.conflicts?.[id]
              return (
                <label
                  className='has-checked:border-primary/50 has-checked:bg-primary/5 flex min-h-11 flex-wrap items-center gap-2 rounded-md border px-3 py-2'
                  key={id}
                >
                  <Checkbox
                    disabled={blocked || !!conflict}
                    checked={checked}
                    onCheckedChange={(value) =>
                      setGroups((list) =>
                        value ? [...list, id] : list.filter((p) => p !== id)
                      )
                    }
                  />
                  <span className='min-w-0 flex-1 wrap-anywhere'>
                    {id} · {groupName[id]}
                  </span>
                  {adjusting && current && (
                    <Badge variant={checked ? 'secondary' : 'destructive'}>
                      {checked ? t('Keep') : t('Remove')}
                    </Badge>
                  )}
                  {adjusting && !current && checked && (
                    <Badge>{t('Add')}</Badge>
                  )}
                  {!!conflict && (
                    <span className='text-muted-foreground basis-full text-xs'>
                      {t('This credential is already in this group.')} · V7 #
                      {conflict}
                    </span>
                  )}
                </label>
              )
            })}
          </fieldset>
          <p className='text-muted-foreground text-xs' aria-live='polite'>
            {adjusting && !groups.length && t('Select at least one group.')}
            {adjusting &&
              groups.length > 0 &&
              t(
                'Existing groups keep their history. New groups start collecting scores when you apply.'
              )}
            {!adjusting &&
              t(
                'Only selected groups will be enabled. Traffic still requires valid quality, cost and cache inputs.'
              )}
          </p>
          {warn}
        </ConfirmDialog>
      )}
      {row && removed(row) && !deleting && (
        <Dialog
          open
          title={t('Monitor removed this account')}
          contentClassName='sm:max-w-md'
          description={t(
            'Do you want to delete this channel from V7? Keeping it preserves its current group settings.'
          )}
          onOpenChange={(open) => {
            if (!open && !save.isPending) close(row)
          }}
          initialFocus={false}
          footer={
            <>
              <Button
                variant='ghost'
                disabled={save.isPending}
                onClick={() => close(row)}
              >
                {t('Later')}
              </Button>
              <Button
                variant='outline'
                disabled={blocked}
                onClick={() => save.mutate({ target: row, action: 'keep' })}
              >
                {t('Keep in V7')}
              </Button>
              <Button
                variant='destructive'
                disabled={blocked || row.state === 'removed_changed'}
                onClick={() => {
                  choose(row)
                  setDeleting(true)
                }}
              >
                {t('Delete from V7')}
              </Button>
            </>
          }
        >
          <Details row={row} />
          {!!row.removed_ms && (
            <p className='text-muted-foreground mt-2 text-xs'>
              {clock(row.removed_ms / 1000)}
            </p>
          )}
          {row.state === 'removed_changed' && (
            <p role='alert'>
              {t('The credential changed. Check the mapping before removal.')}
            </p>
          )}
          {warn}
        </Dialog>
      )}
      {row && removed(row) && deleting && (
        <ConfirmDialog
          open
          destructive
          title={t('Delete from V7')}
          desc={<Details row={row} />}
          disabled={blocked}
          isLoading={save.isPending}
          confirmText={t('Confirm deletion')}
          onOpenChange={(open) => {
            if (!open && !save.isPending) setDeleting(false)
          }}
          handleConfirm={() => save.mutate({ target: row, action: 'delete' })}
        >
          <p>
            {t(
              'This removes the V7 channel and its group memberships. Historical records are preserved.'
            )}
          </p>
          {warn}
        </ConfirmDialog>
      )}
    </>
  )
}
