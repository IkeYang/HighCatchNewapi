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

import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Slider } from '@/components/ui/slider'

import { Block, Numeric, Pager, Pick } from './Fields'
import { usePoolText } from './labels'
import type { Entry, Member, Policy } from './types'
import { member, rowIsCurrent } from './validation'

export function Members(props: {
  policy: Policy
  entries: Entry[]
  disabled: boolean
  onChange: (v: Member[]) => void
}) {
  const { t } = useTranslation()
  const { pct, word } = usePoolText()
  const [query, setQuery] = useState('')
  const [page, setPage] = useState(0)
  const items = props.policy.members
  const fixed = props.policy.strategy === 'fixed'
  const total = items.reduce((n, m) => n + m.target_bp, 0)
  const filtered = props.entries.filter(
    (c) =>
      c.name.toLowerCase().includes(query.trim().toLowerCase()) ||
      String(c.channel_id).includes(query.trim())
  )
  const update = (id: number, patch: Partial<Member>) =>
    props.onChange(
      items.map((m) => (m.channel_id === id ? { ...m, ...patch } : m))
    )
  return (
    <Block
      title={t('Channel roles')}
      description={t(
        'Use the same source ID for shared upstreams. Emergency channels can take over when needed.'
      )}
      actions={
        <Input
          className='w-44'
          placeholder={t('Search channels')}
          aria-label={t('Search channels')}
          value={query}
          onChange={(e) => {
            setQuery(e.target.value)
            setPage(0)
          }}
        />
      }
    >
      {!rowIsCurrent(props.policy, props.entries) && (
        <Alert variant='destructive'>
          <AlertDescription>
            {t(
              'A channel is unavailable or its credential changed. Review membership before saving.'
            )}
            <Button
              type='button'
              size='sm'
              disabled={props.disabled}
              onClick={() =>
                props.onChange(
                  items.filter((m) =>
                    props.entries.some(
                      (e) =>
                        e.channel_id === m.channel_id &&
                        e.credential_revision === m.credential_revision &&
                        e.supported
                    )
                  )
                )
              }
            >
              {t('Remove outdated entries')}
            </Button>
          </AlertDescription>
        </Alert>
      )}
      <div className='flex flex-col divide-y'>
        {filtered.slice(page * 10, page * 10 + 10).map((entry) => {
          const id = entry.channel_id
          const row = items.find((m) => m.channel_id === id)
          const enabled = entry.supported && !props.disabled
          const sourceLabel = `${t('Source ID')} · ${entry.name}`
          const target = `${t('Target')} · ${entry.name} (%)`
          const reserve = row?.role === 'reserve'
          return (
            <div
              key={id}
              className='grid min-w-0 items-center gap-3 py-3 sm:grid-cols-[minmax(8rem,1.5fr)_minmax(6rem,1fr)_minmax(7rem,1fr)] xl:grid-cols-[1.4fr_1fr_1fr_1.6fr]'
            >
              <div className='flex min-w-0 items-center gap-2'>
                <Checkbox
                  aria-label={entry.name}
                  disabled={!enabled}
                  checked={Boolean(row)}
                  onCheckedChange={(check) =>
                    props.onChange(
                      check
                        ? [...items, member(entry)]
                        : items.filter((m) => m.channel_id !== id)
                    )
                  }
                />
                <div className='min-w-0'>
                  <div className='truncate text-sm font-medium'>
                    {entry.name}
                  </div>
                  <div className='text-muted-foreground text-xs'>
                    #{id} ·{' '}
                    {entry.enabled && entry.supported
                      ? entry.credential_revision.slice(0, 8)
                      : t('Unavailable')}
                  </div>
                </div>
              </div>
              {row && (
                <>
                  <Input
                    aria-label={sourceLabel}
                    placeholder={t('Source ID')}
                    disabled={!enabled}
                    maxLength={128}
                    value={row.source_id}
                    onChange={(e) => update(id, { source_id: e.target.value })}
                  />
                  <Pick
                    compact
                    label={`${t('Role')} · ${entry.name}`}
                    disabled={!enabled}
                    value={row.role}
                    items={['primary', 'reserve'].map((v) => ({
                      value: v,
                      label: word(v),
                    }))}
                    onChange={(v) =>
                      update(id, {
                        role: v === 'reserve' ? 'reserve' : 'primary',
                        target_bp: v === 'reserve' ? 0 : row.target_bp,
                      })
                    }
                  />
                  {fixed && (
                    <div className='flex min-w-0 items-center gap-3 sm:col-span-3 xl:col-span-1'>
                      <Slider
                        aria-label={target}
                        min={0}
                        max={10000}
                        step={1}
                        value={[
                          Number.isFinite(row.target_bp) ? row.target_bp : 0,
                        ]}
                        disabled={reserve || !enabled}
                        onValueChange={(v) =>
                          update(id, { target_bp: Array.isArray(v) ? v[0] : v })
                        }
                      />
                      <div className='w-24 shrink-0'>
                        <Numeric
                          compact
                          label={target}
                          disabled={reserve || !enabled}
                          value={row.target_bp / 100}
                          onChange={(v) =>
                            update(id, { target_bp: Math.round(v * 100) })
                          }
                        />
                      </div>
                      %
                    </div>
                  )}
                </>
              )}
            </div>
          )
        })}
      </div>
      <Pager total={filtered.length} size={10} page={page} onChange={setPage} />
      {fixed && (
        <div
          className='flex flex-wrap justify-between gap-2 text-sm'
          role='status'
        >
          <strong>
            {t('Total')} · {pct(total / 100)}
          </strong>
          {total !== 10000 && (
            <span className='text-destructive'>
              {t('Shares must add up to 100%.')}
            </span>
          )}
        </div>
      )}
    </Block>
  )
}
