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

import { CopyButton } from '@/components/copy-button'
import { StaticDataTable } from '@/components/data-table'
import { Dialog } from '@/components/dialog'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'

import { usePoolQuery } from './api'
import { Block, Pick, State } from './Fields'
import { usePoolText } from './labels'
import type { History as Timeline, HistoryItem, Panel } from './types'

function download(items: HistoryItem[]) {
  const url = URL.createObjectURL(
    new Blob([JSON.stringify(items, null, 2)], { type: 'application/json' })
  )
  const link = document.createElement('a')
  link.href = url
  link.download = 'scheduler-redacted.json'
  link.click()
  URL.revokeObjectURL(url)
}

export default function History(props: Panel) {
  const { t } = useTranslation()
  const { word, pools, clock, number, pct } = usePoolText()
  const [view, setView] = useState('decisions')
  const [filter, setFilter] = useState({
    request_id: '',
    channel_id: '',
    version: '',
    reason: '',
    plan_id: '',
    start: '',
    end: '',
  })
  const [params, setParams] = useState('')
  const [pages, setPages] = useState<string[]>([])
  const [row, setRow] = useState<HistoryItem>()
  const url = `/pools/${props.route.pool}/${view}?model=${encodeURIComponent(
    props.model
  )}&limit=25&cursor=${pages.at(-1) ?? ''}&${params}`
  const query = usePoolQuery<Timeline>(
    props,
    url,
    true,
    props.pool.version,
    pages.length === 0
  )
  const items = query.data?.items ?? []
  const field = (key: keyof typeof filter, label: string, type = 'text') => (
    <Input
      aria-label={label}
      placeholder={label}
      type={type}
      value={filter[key]}
      onChange={(e) => setFilter({ ...filter, [key]: e.target.value })}
    />
  )
  const shown = items.filter((r) => r.phase !== 'intent')
  const id = props.pool.pool_id
  return (
    <Block
      title={t('Decisions and versions')}
      description={`${t('Beijing time')} · UTC+8`}
      actions={
        <div className='flex flex-wrap gap-2'>
          <Pick
            label={t('Record type')}
            compact
            items={['decisions', 'plans', 'versions', 'audit'].map((key) => ({
              label: word(key),
              value: key,
            }))}
            value={view}
            onChange={(v) => {
              setView(v)
              setParams('')
              setPages([])
            }}
          />
          <Button
            variant='outline'
            size='sm'
            disabled={!items.length}
            onClick={() => download(items)}
          >
            {t('Export this page')}
          </Button>
        </div>
      }
    >
      <form
        className='grid grid-cols-2 gap-2 sm:grid-cols-3 xl:grid-cols-5'
        onSubmit={(e) => {
          e.preventDefault()
          const next = new URLSearchParams()
          for (const [k, v] of Object.entries(filter)) {
            if (!v) continue
            if (k === 'start' || k === 'end') {
              next.set(k, new Date(`${v}:00+08:00`).toISOString())
            } else next.set(k, v.trim())
          }
          setPages([])
          setParams(next.toString())
        }}
      >
        {view === 'decisions' && field('request_id', t('Internal request ID'))}
        {view === 'decisions' && field('channel_id', t('Channel ID'), 'number')}
        {view === 'decisions' && field('reason', t('Decision code'))}
        {field('version', t('Version'), 'number')}
        {(view === 'plans' || view === 'decisions') &&
          field('plan_id', t('Plan ID'))}
        {field('start', t('Start time'), 'datetime-local')}
        {field('end', t('End time'), 'datetime-local')}
        <Button type='submit' size='sm'>
          {t('Filter')}
        </Button>
      </form>
      {query.isPending && <LoadingState message={t('Loading scheduler...')} />}
      {query.isError && (
        <ErrorState
          title={t('Operation failed')}
          onRetry={() => void query.refetch()}
        />
      )}
      {query.data && (
        <StaticDataTable
          data={shown}
          getRowKey={(i) => i.record_id}
          emptyContent={<EmptyState title={t('No records')} />}
          columns={[
            {
              id: 'time',
              header: t('Time'),
              cell: (i) => (
                <div className='text-xs tabular-nums'>
                  {clock(Date.parse(i.recorded_at) / 1000)}
                  <div className='text-muted-foreground'>
                    v{i.record_version}
                  </div>
                </div>
              ),
            },
            {
              id: 'type',
              header: t('Record type'),
              cell: (i) => (
                <State
                  value={
                    i.phase ??
                    i.action ??
                    i.status ??
                    i.strategy ??
                    i.record_kind
                  }
                />
              ),
            },
            {
              id: 'state',
              header: t('Result'),
              cell: (i) => (
                <div className='flex max-w-60 flex-wrap items-center gap-1 text-xs'>
                  <span>
                    {word(i.decision ?? i.reason ?? i.status ?? i.strategy)}
                  </span>
                  {i.user_outcome && <State value={i.user_outcome} />}
                </div>
              ),
            },
            {
              id: 'id',
              header: t('Channel'),
              cell: (i) =>
                i.record_channel_id ? `#${i.record_channel_id}` : '—',
            },
            {
              id: 'request',
              header: t('Reference'),
              cell: (i) => {
                const key = i.request_id || i.plan_id
                return key ? (
                  <div className='flex items-center gap-1'>
                    <span className='font-mono text-xs'>{key.slice(0, 8)}</span>
                    <CopyButton value={key} />
                  </div>
                ) : (
                  '—'
                )
              },
            },
            {
              id: 'actions',
              header: t('Details'),
              cell: (i) => (
                <div className='flex flex-wrap gap-1'>
                  <Button size='sm' variant='outline' onClick={() => setRow(i)}>
                    {t('Details')}
                  </Button>
                  {view === 'versions' && (
                    <Button
                      variant='secondary'
                      size='sm'
                      disabled={
                        !props.sensitive ||
                        props.modelSettings?.published_version ===
                          i.record_version
                      }
                      onClick={() =>
                        props.confirm({
                          sensitive: true,
                          danger: true,
                          method: 'post',
                          title: t('Rollback'),
                          detail: [
                            pools[id],
                            props.model,
                            `v${i.record_version}`,
                            t(
                              'Recalculate this version with current evidence. Health, budget and exposure history are retained.'
                            ),
                          ].join(' · '),
                          url: `/pools/${id}/rollback`,
                          body: {
                            model: props.model,
                            target_version: i.record_version,
                            base_version: props.pool.version,
                          },
                        })
                      }
                    >
                      {t('Rollback')}
                    </Button>
                  )}
                </div>
              ),
            },
          ]}
        />
      )}
      <div className='flex justify-end gap-2'>
        <Button
          variant='outline'
          size='sm'
          disabled={!pages.length}
          onClick={() => setPages((p) => p.slice(0, -1))}
        >
          {t('Previous')}
        </Button>
        <Button
          variant='outline'
          size='sm'
          disabled={!query.data?.next_cursor}
          onClick={() => setPages((p) => [...p, query.data?.next_cursor ?? ''])}
        >
          {t('Next')}
        </Button>
      </div>
      {row && (
        <Dialog
          open
          onOpenChange={(v) => {
            if (!v) setRow(undefined)
          }}
          title={`${word(row.phase ?? row.record_kind)} · v${row.record_version}`}
          description={row.request_id ?? row.plan_id ?? props.model}
        >
          <div className='flex flex-col gap-3 text-sm'>
            {row.phase && (
              <>
                <p>
                  {t('Attempt')} {number(row.attempt_no)} · {word(row.decision)}{' '}
                  · {word(row.reason_code)}
                </p>
                <p>
                  {t('Input tokens')} · {number(row.input_tokens)} /{' '}
                  {t('Cache')} · {number(row.cache_read_tokens)}
                </p>
                <p>
                  {t('Shadow')} · {row.shadow_channel_id ?? '—'} ·{' '}
                  {t('Actual spend')} · {word(row.cost_status)}
                </p>
                <p>
                  {t('Eligible')} ·{' '}
                  {row.eligible?.join(', ') || t('Insufficient evidence')}
                </p>
                {Object.entries(row.excluded ?? {}).map(([channel, reason]) => (
                  <p key={channel}>
                    #{channel} · {word(reason)}
                  </p>
                ))}
                {row.request_id && (
                  <Button
                    variant='outline'
                    onClick={() => {
                      setParams(
                        `request_id=${encodeURIComponent(row.request_id ?? '')}`
                      )
                      setFilter({ ...filter, request_id: row.request_id ?? '' })
                      setPages([])
                      setRow(undefined)
                    }}
                  >
                    {t('Follow this request')}
                  </Button>
                )}
              </>
            )}
            {row.action && (
              <p>
                {word(row.action)} · #{row.actor_id} · {row.reason}
              </p>
            )}
            {row.lanes?.map((l) => (
              <p key={l.channel_id}>
                #{l.channel_id} · {pct(l.share * 100)} · {word(l.reason)}
              </p>
            ))}
            {row.members?.map((m) => (
              <p key={m.channel_id}>
                #{m.channel_id} · {word(m.role)} · {pct(m.target_bp / 100)} ·{' '}
                {m.source_id}
              </p>
            ))}
          </div>
        </Dialog>
      )}
    </Block>
  )
}
