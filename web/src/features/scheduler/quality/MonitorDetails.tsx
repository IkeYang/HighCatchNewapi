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
import { useQuery } from '@tanstack/react-query'
import { CircleCheck, CircleHelp, TriangleAlert } from 'lucide-react'
import { useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { api } from '@/lib/api'
import {
  getServerErrorSources,
  getServerErrorStatus,
} from '@/lib/server-error-message'

import { usePoolText } from '../pools/labels'
import {
  monitorRoot,
  useMonitorData,
  type Outcome,
  type ProbeKind,
} from './monitor-data'
import { useText } from './use-text'

type ProbeDetail = {
  probe_id: string
  state: string
  source: string
  scope: string | null
  created: string | null
  finished: string | null
  pelican: Outcome
  fingerprint: Outcome
  image: boolean
  policy_version: string | null
}

type DailyCosts = {
  date: string
  until_exclusive: string
  total: {
    upstream_verified: number
    upstream_estimate_only: number
    judge_estimate_cny: number
    incomplete_rounds: number
    pending: number
    known_estimate_cny: number | null
  }
}

function monitorCode(error: unknown) {
  if (getServerErrorStatus(error) === 409) return 'monitor_revision'
  for (const source of getServerErrorSources(error)) {
    const data = source.data as { code?: string } | undefined
    const code = data?.code ?? source.code
    if (typeof code === 'string' && code.startsWith('monitor_')) return code
  }
}

// Only a detail or image conflict can trigger an automatic summary refresh.
// A conflict in that summary remains visible until the next regular poll.
function useRevisionRefresh(error: unknown, onRevision: () => void) {
  const handled = useRef(false)
  const conflict = monitorCode(error) === 'monitor_revision'
  useEffect(() => {
    if (!conflict || handled.current) return
    handled.current = true
    onRevision()
  }, [conflict, onRevision])
  return conflict
}

export function MonitorError(props: { error: unknown; retry: () => void }) {
  const { t } = useTranslation()
  const code = monitorCode(props.error)
  let title = t('Monitoring source unavailable')
  if (code === 'monitor_unconfigured') {
    title = t('Monitoring reader not configured')
  }
  if (code === 'monitor_denied') title = t('Monitoring access denied')
  if (code === 'monitor_revision') {
    title = t('Channel list changed. Refresh to check the new revision.')
  }
  if (code === 'monitor_not_found') title = t('Probe unavailable')
  return <ErrorState className='min-h-32' title={title} onRetry={props.retry} />
}

export function OutcomeText(props: { value: Outcome; detailed?: boolean }) {
  const { t } = useTranslation()
  if (!props.detailed) {
    if (props.value === 'pass') return t('Passed')
    if (props.value === 'alert') {
      return <span className='text-destructive'>{t('Failed')}</span>
    }
    return t('Unknown')
  }
  const outcomes = {
    pass: {
      label: t('Passed'),
      icon: CircleCheck,
      color: 'text-teal-700 dark:text-teal-300',
    },
    alert: {
      label: t('Failed'),
      icon: TriangleAlert,
      color: 'text-rose-700 dark:text-rose-300',
    },
    unknown: {
      label: t('Unknown'),
      icon: CircleHelp,
      color: 'text-muted-foreground',
    },
  }
  const outcome = outcomes[props.value ?? 'unknown'] ?? outcomes.unknown
  return (
    <StatusBadge
      type='text'
      label={outcome.label}
      copyable={false}
      icon={outcome.icon}
      className={outcome.color}
    />
  )
}

type ProbeProps = { id: string; userId: number; onRevision: () => void }

function OriginalImage(props: ProbeProps) {
  const { t } = useTranslation()
  const path = `${monitorRoot}/images/${props.id}`
  const query = useQuery({
    queryKey: ['scheduler', props.userId, 'v7', path],
    queryFn: async ({ signal }) => {
      const response = await api.get<Blob>(`/api/channel/scheduler/v7${path}`, {
        signal,
        responseType: 'blob',
        disableDuplicate: true,
        timeout: 15000,
      })
      if (response.data.type !== 'image/png') throw new Error('invalid_image')
      return response.data
    },
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    retry: false,
    gcTime: 0,
    meta: { errorToast: false },
  })
  const image = useRef<HTMLImageElement>(null)
  const conflict = useRevisionRefresh(query.error, props.onRevision)
  useEffect(() => {
    if (!query.data || !image.current) return
    const url = URL.createObjectURL(query.data)
    image.current.src = url
    return () => URL.revokeObjectURL(url)
  }, [query.data])
  if (conflict) return null
  if (getServerErrorStatus(query.error) === 404) {
    return <p>{t('Image missing or expired')}</p>
  }
  if (query.isError) {
    return (
      <MonitorError error={query.error} retry={() => void query.refetch()} />
    )
  }
  if (!query.data) return <LoadingState inline />
  return (
    <img
      ref={image}
      className='mx-auto max-h-[55svh] max-w-full rounded-xl border object-contain'
      alt={t('Original Pelican image')}
    />
  )
}

export function Probe(props: ProbeProps & { kind: ProbeKind }) {
  const { t } = useTranslation()
  const { clock } = useText()
  const query = useMonitorData<ProbeDetail>(props.userId, `/probes/${props.id}`)
  const conflict = useRevisionRefresh(query.error, props.onRevision)
  if (conflict) return null
  if (query.isPending) return <LoadingState />
  if (query.isError) {
    return (
      <MonitorError error={query.error} retry={() => void query.refetch()} />
    )
  }
  const probe = query.data
  if (probe.probe_id !== props.id) {
    return <ErrorState title={t('Probe unavailable')} />
  }
  const single = probe.scope === 'fp'
  return (
    <div className='space-y-3 text-sm wrap-anywhere'>
      <div className='grid gap-2 sm:grid-cols-2'>
        <div className='bg-muted/50 flex flex-wrap items-center gap-1.5 rounded-xl border p-3'>
          {t('Fingerprint')} ·{' '}
          <OutcomeText value={probe.fingerprint} detailed />
        </div>
        {single ? (
          <div className='text-muted-foreground flex items-center px-3 text-xs'>
            {t('Fingerprint only')}
          </div>
        ) : (
          <div className='bg-muted/50 flex flex-wrap items-center gap-1.5 rounded-xl border p-3'>
            {t('Pelican')} · <OutcomeText value={probe.pelican} detailed />
          </div>
        )}
      </div>
      <div className='space-y-1 text-xs'>
        <div className='tabular-nums'>
          {clock(Date.parse(probe.created ?? ''))} →{' '}
          {clock(Date.parse(probe.finished ?? ''))} · {t('Beijing time')}
        </div>
        <div className='text-muted-foreground'>
          {[probe.state, probe.source, probe.policy_version]
            .filter(Boolean)
            .join(' · ')}
        </div>
        <div className='text-muted-foreground font-mono'>{probe.probe_id}</div>
      </div>
      {!single &&
        props.kind === 'pelican' &&
        (probe.image ? (
          <OriginalImage
            userId={props.userId}
            id={props.id}
            onRevision={props.onRevision}
          />
        ) : (
          <p>{t('Image missing or expired')}</p>
        ))}
    </div>
  )
}

export function Costs(props: { userId: number }) {
  const { t } = useTranslation()
  const { number, clock } = useText()
  const { money } = usePoolText()
  const query = useMonitorData<DailyCosts>(props.userId, '/costs')
  if (query.isPending) return <LoadingState />
  if (query.isError) {
    return (
      <MonitorError error={query.error} retry={() => void query.refetch()} />
    )
  }
  const data = query.data
  const total = data.total
  const cny = (amount: number | null) =>
    amount == null ? t('Unknown') : money(amount * 1e6, 'CNY')
  const rows = [
    [t('Verified upstream'), cny(total.upstream_verified)],
    [t('Estimated upstream only'), cny(total.upstream_estimate_only)],
    [t('Image review estimate'), cny(total.judge_estimate_cny)],
    [t('Incomplete rounds'), number(total.incomplete_rounds)],
    [t('Pending'), number(total.pending)],
  ]
  return (
    <div className='space-y-3 text-sm'>
      <div className='text-muted-foreground text-xs'>
        {data.date} · {t('As of')} {clock(Date.parse(data.until_exclusive))} ·{' '}
        {t('Beijing time')}
      </div>
      <dl className='flex flex-wrap items-center justify-between gap-2 rounded-xl border border-teal-500/25 bg-teal-500/5 px-4 py-3'>
        <dt className='font-medium'>{t('Estimated total')}</dt>
        <dd className='text-xl font-semibold tracking-tight text-teal-700 tabular-nums dark:text-teal-300'>
          {cny(total.known_estimate_cny)}
        </dd>
      </dl>
      <dl className='divide-y'>
        {rows.map(([label, value]) => (
          <div
            key={label}
            className='flex flex-wrap justify-between gap-2 py-2'
          >
            <dt>{label}</dt>
            <dd className='font-medium tabular-nums'>{value}</dd>
          </div>
        ))}
      </dl>
      {total.incomplete_rounds > 0 && (
        <Alert>
          <AlertDescription>
            {t('Some usage or cost data is missing.')}
          </AlertDescription>
        </Alert>
      )}
    </div>
  )
}
