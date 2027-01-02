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
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { Button } from '@/components/ui/button'

import { change, operationKey } from '../pools/api'
import { Pick } from '../pools/Fields'
import { usePoolText } from '../pools/labels'
import type { Directory, Link, Mapping, Remote, Row, View } from './types'

function sourceId(s: Remote) {
  return `${s.channel_id}/${s.credential_revision}`
}
type Edit = Mapping & { unbind?: boolean; confirm?: boolean }

export function Mappings(props: View & { directory: Directory }) {
  const { t } = useTranslation()
  const { clock } = usePoolText()
  // Capture both rosters at first edit. A later poll may change the
  // credential directory without changing the pool's config version.
  const [batch, setBatch] = useState<{
    version: number
    roster: string
    edits: Record<number, Edit>
  }>()
  const edits = batch?.edits ?? {}
  const [confirm, setConfirm] = useState(false)
  const dir = props.directory
  const unassigned = dir.streams.filter((s) => s.monitor_only)
  const members = props.group.models[props.name]?.current?.members ?? []
  const actualModel = (r: Row) => r.entry.mapping?.[props.name] || props.name
  const eligible = (r: Row) =>
    r.entry.enabled &&
    r.entry.supported &&
    !r.entry.multi_key &&
    r.entry.models.includes(props.name) &&
    members.some(
      (m) =>
        m.channel_id === r.entry.channel_id &&
        m.credential_revision === r.entry.credential_revision
    )
  const rows = props.rows.filter((r) => eligible(r) || !!r.previous)
  const roster = JSON.stringify([
    props.group.binding?.generation,
    rows
      .map((r) => [
        r.entry.channel_id,
        r.entry.credential_revision,
        actualModel(r),
        eligible(r),
      ])
      .sort(),
    dir.streams.map((s) => [sourceId(s), s.actual_model]).sort(),
  ])
  const stale =
    dir.version !== props.group.version ||
    (!!batch && (batch.version !== dir.version || roster !== batch.roster))
  function setEdits(next: Record<number, Edit>) {
    if (!Object.keys(next).length) {
      setBatch(undefined)
      return
    }
    if (!stale) {
      setBatch({ version: batch?.version ?? dir.version, roster, edits: next })
    }
  }
  function selectLink(
    r: Row,
    remote: Remote | undefined,
    qualityOnly: boolean
  ) {
    const id = r.entry.channel_id
    const next = { ...edits }
    const same =
      remote &&
      r.remote &&
      sourceId(remote) === sourceId(r.remote) &&
      !!r.link?.quality_only === qualityOnly
    if ((!remote && !r.previous) || same) {
      delete next[id]
    } else {
      next[id] = {
        channel_id: id,
        model: props.name,
        actual_model: actualModel(r),
        credential_revision: r.entry.credential_revision,
        remote_channel_id: remote?.channel_id ?? 0,
        remote_revision: remote?.credential_revision ?? '',
        unbind: !remote,
        confirm: !!remote,
        ...(remote && qualityOnly ? { quality_only: true } : {}),
      }
    }
    setEdits(next)
  }
  const pending = Object.values(edits)
  const blocked =
    stale || !pending.length || (!dir.fresh && pending.some((e) => !e.unbind))
  const save = useMutation({
    mutationFn: () =>
      change(
        `/pools/${props.id}/quality/mappings`,
        'put',
        {
          base_version: batch?.version,
          reason: 'Operator confirmed V7 account mappings',
          edits: pending,
        },
        operationKey()
      ),
    onSuccess: () => {
      setEdits({})
      setConfirm(false)
      props.update()
      toast.success(t('Saved'))
    },
    onError: () => {
      setConfirm(false)
      props.update()
    },
  })
  const suggestions = dir.suggestions.filter(
    (m) =>
      m.model === props.name &&
      rows.some(
        (r) => eligible(r) && r.entry.channel_id === m.channel_id && !r.previous
      )
  )
  const history = dir.links?.filter((m) => m.model === props.name) ?? []
  const columns: StaticDataTableColumn<Row>[] = [
    {
      id: 'channel',
      header: t('Channel'),
      cell: (r) => (
        <span>
          #{r.entry.channel_id} {r.entry.name}
        </span>
      ),
    },
    {
      id: 'revision',
      header: t('V7 revision'),
      cell: (r) => (
        <code title={r.entry.credential_revision}>
          {r.entry.credential_revision.slice(0, 8)}
        </code>
      ),
    },
    {
      id: 'actual',
      header: t('Actual model'),
      cell: actualModel,
    },
    {
      id: 'remote',
      header: t('DMIT1 account and revision'),
      cell: (r) => {
        const id = r.entry.channel_id
        const edit = edits[id]
        const actual = actualModel(r)
        let value = r.remote ? sourceId(r.remote) : 'none'
        if (edit) {
          value = edit.unbind
            ? 'none'
            : `${edit.remote_channel_id}/${edit.remote_revision}`
        }
        const choices = dir.streams.filter((s) => s.actual_model === actual)
        const selected = choices.find((s) => sourceId(s) === value)
        const qualityOnly =
          edit && !edit.unbind
            ? !!edit.quality_only
            : !!r.previous?.quality_only
        return (
          <div className='w-72'>
            <Pick
              compact
              disabled={stale || save.isPending || !eligible(r)}
              label={`DMIT1 · ${id}`}
              value={value}
              items={[
                { value: 'none', label: t('Unbound') },
                ...choices.map((s) => ({
                  value: sourceId(s),
                  label: `#${s.channel_id} · ${s.latest.name} · ${s.credential_revision.slice(0, 8)}`,
                })),
              ]}
              onChange={(key) =>
                selectLink(
                  r,
                  choices.find((s) => sourceId(s) === key),
                  qualityOnly
                )
              }
            />
            {selected && (
              <div className='mt-1.5'>
                <Pick
                  compact
                  label={`${t('Binding scope')} · ${id}`}
                  disabled={stale || save.isPending || !eligible(r)}
                  value={qualityOnly ? 'quality' : 'full'}
                  items={[
                    { value: 'full', label: t('Same key · Quality and rate') },
                    {
                      value: 'quality',
                      label: t('Quality only · Independent pricing'),
                    },
                  ]}
                  onChange={(scope) =>
                    selectLink(r, selected, scope === 'quality')
                  }
                />
              </div>
            )}
            {r.previous && (!r.link || !eligible(r)) && (
              <Button
                disabled={stale || save.isPending}
                variant='link'
                size='xs'
                onClick={() =>
                  setEdits({
                    ...edits,
                    [id]: {
                      channel_id: id,
                      model: props.name,
                      actual_model: actual,
                      credential_revision: r.entry.credential_revision,
                      remote_channel_id: 0,
                      remote_revision: '',
                      unbind: true,
                    },
                  })
                }
              >
                {t('Close previous binding')}
              </Button>
            )}
          </div>
        )
      },
    },
    {
      id: 'since',
      header: t('Effective from'),
      cell: (r) => clock((r.link?.from_ms ?? 0) / 1000),
    },
  ]
  const events: StaticDataTableColumn<Link>[] = [
    {
      id: 'version',
      header: t('Generation / Version'),
      cell: (r) => `${r.generation} / ${r.binding_version}`,
    },
    {
      id: 'account',
      header: t('Account'),
      cell: (r) => `${r.account_id} → DMIT1 ${r.remote_channel_id}`,
    },
    {
      id: 'model',
      header: t('Actual model'),
      cell: (r) => r.actual_model,
    },
    {
      id: 'rev',
      header: t('Credential revisions'),
      cell: (r) =>
        `${r.credential_revision.slice(0, 8)} / ${r.remote_revision.slice(
          0,
          8
        )}`,
    },
    {
      id: 'from',
      header: t('Effective from'),
      cell: (r) => clock(r.from_ms / 1000),
    },
    {
      id: 'until',
      header: t('End time'),
      cell: (r) => clock(r.until_ms / 1000),
    },
    {
      id: 'why',
      header: t('Source'),
      cell: (r) => {
        if (r.quality_only) return t('Quality only · Independent pricing')
        if (r.source === 'monitor_enrolment') return t('Monitor enrolment')
        if (r.source === 'monitor_reassignment') return t('Group reassignment')
        if (r.source === 'verified_pair') return t('Verified pair')
        if (r.source === 'owner_confirmed') return t('Owner confirmation')
        return t('Operator confirmation')
      },
    },
  ]
  return (
    <details className='bg-card rounded-lg border p-4'>
      <summary className='cursor-pointer font-medium'>
        {t('Account mappings')} · {props.name} · {clock(dir.synced_ms / 1000)}
      </summary>
      <div className='mt-4 space-y-3'>
        <p className='text-muted-foreground text-xs'>
          {t(
            'Confirm both credentials and the actual model before binding. Each change creates a new effective period.'
          )}{' '}
          {t(
            'For different keys, share quality only. Scores and alerts start at binding. Each key keeps its own price, cache and traffic.'
          )}
        </p>
        <div className='bg-muted/30 flex flex-wrap items-center gap-2 rounded-lg border p-3 text-xs'>
          <span className='font-medium'>
            {t('All monitored pairs')} · {dir.streams.length}
          </span>
          <span>
            {t('Monitoring only, no V7 channel linked')} · {unassigned.length}
          </span>
          {unassigned.slice(0, 12).map((s) => (
            <span
              key={`${sourceId(s)}/${s.actual_model}`}
              className='bg-background rounded-md border px-2 py-1 break-all'
            >
              #{s.channel_id} · {s.actual_model}
            </span>
          ))}
          {unassigned.length > 12 && <span>+{unassigned.length - 12}</span>}
        </div>
        <StaticDataTable
          columns={columns}
          data={rows}
          getRowKey={(r) => r.entry.channel_id}
        />
        <div className='flex flex-wrap gap-2'>
          <Button
            variant='outline'
            disabled={
              stale || !dir.fresh || !suggestions.length || save.isPending
            }
            onClick={() =>
              setEdits({
                ...Object.fromEntries(
                  suggestions.map((s) => [s.channel_id, s])
                ),
                ...edits,
              })
            }
          >
            {t('Load verified pairs')} ({suggestions.length})
          </Button>
          <Button
            variant='outline'
            disabled={!pending.length || save.isPending}
            onClick={() => setEdits({})}
          >
            {t('Undo')}
          </Button>
          <Button
            disabled={blocked || save.isPending}
            onClick={() => setConfirm(true)}
          >
            {t('Apply mappings')} ({pending.length})
          </Button>
        </div>
        {stale && (
          <p role='alert' className='text-destructive'>
            {t(
              'The directory changed. Undo your changes and check the revisions again.'
            )}
          </p>
        )}
        {!dir.fresh && (
          <p className='text-destructive'>
            {t('Refresh the monitoring directory first.')}
          </p>
        )}
        <details>
          <summary className='cursor-pointer text-sm'>
            {t('Mapping history')}
          </summary>
          <StaticDataTable data={history} columns={events} />
        </details>
        <ConfirmDialog
          open={confirm}
          onOpenChange={setConfirm}
          title={t('Confirm account mappings')}
          desc={
            <span className='flex flex-col'>
              {pending.map((e) => (
                <span key={e.channel_id}>
                  V7 #{e.channel_id} →{' '}
                  {e.unbind ? t('Unbound') : `DMIT1 #${e.remote_channel_id}`} ·{' '}
                  {e.actual_model}
                  {!e.unbind && (
                    <span className='block text-xs'>
                      {e.quality_only
                        ? t('Quality only · Independent pricing')
                        : t('Same key · Quality and rate')}
                    </span>
                  )}
                </span>
              ))}
            </span>
          }
          isLoading={save.isPending}
          disabled={blocked}
          handleConfirm={() => {
            if (!blocked) save.mutate()
          }}
        >
          {stale && (
            <p role='alert' className='text-destructive'>
              {t(
                'The directory changed. Undo your changes and check the revisions again.'
              )}
            </p>
          )}
        </ConfirmDialog>
      </div>
    </details>
  )
}
