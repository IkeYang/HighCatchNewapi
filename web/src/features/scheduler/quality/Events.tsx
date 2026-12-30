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
import { useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'

import { Block, Pager } from '../pools/Fields'
import { episodes, label, type Episode } from './series'
import { TechnicalEvents } from './TechnicalEvents'
import type { Replay, Snapshot } from './types'
import { useText } from './use-text'

type Props = {
  data: Snapshot
  result: Replay
  zone: string
  focus: string
  example: boolean
  events: Episode[]
  select: (i: number, id?: string) => void
}
export function Events(props: Props) {
  const { t } = useTranslation()
  const { clock, number } = useText(props.zone)
  const [page, setPage] = useState(0)
  const [safe, setSafe] = useState(true)
  const [proof, setProof] = useState(true)
  const rows = props.result.rows
  const events = props.events
  const size = 5
  const start =
    Math.min(page, Math.max(0, Math.ceil(events.length / size) - 1)) * size
  const accounts = props.data.accounts ?? []
  const names = new Map(accounts.map((a) => [a.id, label(a)]))
  const focusId = accounts.find((a) => a.id === props.focus)?.channel_id
  const unknownSessions = props.result.gaps.includes('missing_session')
  const pausedLabel = unknownSessions
    ? t('Simulated pause')
    : t('Paused · pending migration')
  const moves = (props.result.moves ?? []).filter(
    (m) => !props.focus || m.from === focusId
  )
  const at = (i?: number) => (i == null ? undefined : rows[i]?.at)
  const minutes = (duration: number) =>
    `${number(duration / 60000)} ${t('min')}`
  function milestone(
    id: string,
    i: number | undefined,
    title: string,
    from?: number
  ) {
    if (i == null) return null
    return (
      <Button
        variant='ghost'
        size='sm'
        className='h-auto max-w-full whitespace-normal'
        onClick={() => props.select(i, id)}
      >
        {title} · {clock(at(i))}
        {from != null && (
          <span className='text-muted-foreground'>
            +{minutes(rows[i].at - rows[from].at)}
          </span>
        )}
      </Button>
    )
  }
  const stops = events.filter((e) => e.stop != null && !e.continued)
  const current = useMemo(
    () =>
      episodes(rows, props.focus, 'current').filter(
        (e) => e.stop != null && !e.continued
      ),
    [rows, props.focus]
  )
  const simulatedStart = props.data.from_ms
  const safeAt = simulatedStart + 12 * 60000
  const eligible = events.some(
    (e) =>
      e.id === 'A' &&
      e.stop != null &&
      rows[e.stop].at <= safeAt &&
      (at(e.open ?? e.lost) ?? props.data.to_ms) > safeAt
  )
  return (
    <Block
      title={t('Pauses and recovery')}
      description={[
        `${t('Current group replay')} ${number(current.length)}`,
        `${t('Adjusted replay')} ${number(stops.length)}`,
        `${t('Pending migration')} ${
          unknownSessions
            ? t('Unknown')
            : number(
                events.filter(
                  (e) => e.stop != null && e.open == null && e.lost == null
                ).length
              )
        }`,
        `${t('Confirmed rebindings')} ${unknownSessions ? t('Unknown') : number(moves.filter((m) => m.rebound_ms).length)}`,
      ].join(' · ')}
    >
      {events.slice(start, start + size).map((event) => {
        const mark = (i: number | undefined, title: string, from?: number) =>
          milestone(event.id, i, title, from)
        const from = event.stop ?? event.start
        const end = at(event.next) ?? props.data.to_ms
        return (
          <div
            className='flex flex-wrap items-center gap-1 border-t pt-2 text-xs'
            key={`${event.id}-${event.start}`}
          >
            <span className='font-medium'>
              {names.get(event.id) ?? event.id}
            </span>
            {event.before && <span>{t('Started before this window')}</span>}
            {!event.continued && mark(event.start, t('Weight reduced'))}
            {mark(
              event.stop,
              event.continued ? t('Existing pause') : pausedLabel,
              event.firstBad
            )}
            {mark(
              event.open,
              t('Reopened'),
              event.continued ? undefined : from
            )}
            {mark(
              event.full,
              t('Full weight'),
              event.continued ? undefined : from
            )}
            {event.feasible !== event.open &&
              mark(event.feasible, t('First feasible share'), from)}
            {mark(
              event.firstSent,
              t('First observed placement interval'),
              from
            )}
            {event.lastBad != null && event.open != null && (
              <span className='text-muted-foreground'>
                {t('From last low score')} ·{' '}
                {minutes(rows[event.open].at - rows[event.lastBad].at)}
                {event.full != null &&
                  ` / ${minutes(rows[event.full].at - rows[event.lastBad].at)}`}
              </span>
            )}
            {event.clearanceUnknown && (
              <Badge
                variant='warning'
                className='h-auto max-w-full whitespace-normal'
              >
                {t(
                  'Clearance records are incomplete. Recovery times are simulated.'
                )}
              </Badge>
            )}
            {event.lost != null && mark(event.lost, t('Evidence gap'))}
            {event.full == null && event.lost == null && (
              <span>
                {t('Incomplete recovery')} ≥ {minutes(end - rows[from].at)}
              </span>
            )}
          </div>
        )
      })}
      <Pager
        page={start / size}
        total={events.length}
        size={size}
        onChange={setPage}
      />
      {moves.length > 0 && (
        <details>
          <summary className='cursor-pointer text-sm'>
            {t('Session evidence')}
          </summary>
          {moves.map((m) => (
            <p key={m.session + m.eligible_ms} className='text-xs break-all'>
              {m.session} · #{m.from} → #{m.to} · {t('Eligible at')}{' '}
              {clock(m.eligible_ms)} · {t('Rebound at')} {clock(m.rebound_ms)}
            </p>
          ))}
        </details>
      )}
      {!props.example &&
        !moves.length &&
        events.some((e) => e.stop != null) && (
          <p className='text-muted-foreground text-xs'>
            {unknownSessions
              ? t('No confirmed session evidence')
              : t('Awaiting a safe user turn. Actual switch time unknown.')}
          </p>
        )}
      {props.example && (!props.focus || props.focus === 'A') && (
        <div className='bg-muted/50 space-y-2 rounded-lg p-3 text-xs'>
          <p className='font-semibold'>{t('Synthetic session A → B')}</p>
          <div className='flex flex-wrap items-center gap-2'>
            <span className='inline-flex items-center gap-2'>
              <Switch
                aria-label={t('Safe turn evidence')}
                checked={safe}
                onCheckedChange={setSafe}
              />
              {t('Eligible at')}{' '}
              {safe && eligible ? clock(safeAt) : t('Unknown')}
            </span>
            <span className='inline-flex items-center gap-2'>
              <Switch
                aria-label={t('Successful rebind evidence')}
                checked={proof}
                onCheckedChange={setProof}
              />
              {t('Rebound at')}{' '}
              {proof && safe && eligible ? clock(safeAt + 60000) : t('Unknown')}
            </span>
          </div>
          <p>
            {t('The second session is checked again at')}{' '}
            {clock(simulatedStart + 22 * 60000)} ·{' '}
            {events.some(
              (e) =>
                e.id === 'A' &&
                e.stop != null &&
                rows[e.stop].at <= simulatedStart + 22 * 60000 &&
                (at(e.open ?? e.lost) ?? Infinity) > simulatedStart + 22 * 60000
            )
              ? t('Pending migration')
              : t('No pending migration')}
          </p>
        </div>
      )}
      <TechnicalEvents
        key={props.result.data_id}
        result={props.result}
        zone={props.zone}
        select={props.select}
      />
    </Block>
  )
}
