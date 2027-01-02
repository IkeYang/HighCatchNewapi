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
import {
  ArrowDownWideNarrow,
  ArrowUpNarrowWide,
  ChartNoAxesCombined,
  Columns3,
  Search,
} from 'lucide-react'
import { useEffect, useId, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'

import type { StaticDataTableColumn } from '@/components/data-table'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Progress } from '@/components/ui/progress'
import { cn } from '@/lib/utils'

import { Pick } from '../pools/Fields'
import { usePoolText } from '../pools/labels'
import type { Outcome } from '../quality/monitor-data'
import { OutcomeText } from '../quality/MonitorDetails'
import { QualityTable } from '../quality/QualityTable'
import { useText } from '../quality/use-text'
import { AccountHistory } from './AccountHistory'
import { AccountOverview } from './AccountOverview'
import { Mappings } from './Mappings'
import {
  accountMatches,
  accountStatus as status,
  needsAttention,
} from './readings'
import type { Row, View } from './types'

function time(v?: string | null) {
  return v ? Date.parse(v) / 1000 : 0
}
function share(n?: number | null) {
  return n == null ? null : n * 100
}

const overviewColumns = new Set([
  'id',
  'status',
  'score',
  'target',
  'tests',
  'cost',
  'cache',
  'latency',
  'reference',
])

export function Accounts(props: View & { now: number }) {
  const { t } = useTranslation()
  const { word, clock, number, pct, rate } = usePoolText()
  const { describe } = useText()
  const [search, setSearch] = useState('')
  const [filter, setFilter] = useState('all')
  const [onlyAttention, setOnlyAttention] = useState(false)
  const [by, sort] = useState('target')
  const [reverse, flip] = useState(false)
  const [detail, open] = useState(props.channel)
  const [expanded, setExpanded] = useState(false)
  const panel = useId()
  const opener = useRef<HTMLButtonElement | null>(null)
  const heading = useRef<HTMLHeadingElement>(null)
  useEffect(() => {
    if (!opener.current) return
    if (detail != null) heading.current?.focus()
    else {
      opener.current.focus()
      opener.current = null
    }
  }, [detail])
  const selected = props.rows.find((r) => r.entry.channel_id === detail)
  const selectedCache = selected?.lane?.sub_cache ?? selected?.accountReference
  const tags = {
    zero: t('No normal share'),
    watch: t('Under observation'),
    missing: t('Missing'),
    expired: t('Expired'),
    break: t('Overnight break'),
    fast: t('Fast reduction'),
    unsupported: t('Model not supported'),
    fault: t('Fault'),
    paused: t('Paused'),
    review: t('Manual review'),
    alert: t('Alert'),
    price: t('Rate changed'),
    low: t('Low intelligence'),
    recovery: t('Recovering'),
    unbound: t('Unbound'),
    revision: t('Revision changed'),
    pending: t('Pending'),
    standby: word('quality_standby'),
    selected: t('Allocated'),
  }
  const order: Record<string, (r: Row) => number> = {
    target: (r) => r.lane?.share ?? -1,
    score: (r) => r.remote?.latest.score ?? -1,
    cost: (r) => r.lane?.cost_micros ?? -1,
    actual: (r) => r.volume?.first_share ?? -1,
    cache: (r) => r.volume?.cache_pct ?? -1,
    reference: (r) =>
      (r.lane?.sub_cache ?? r.accountReference)?.cache_pct ?? -1,
    channel: (r) => r.entry.channel_id,
  }
  const attention = props.rows.filter(needsAttention).length
  const visible = props.rows
    .filter(
      (r) =>
        (!onlyAttention || needsAttention(r)) &&
        accountMatches(r, filter) &&
        [
          r.entry.name,
          r.entry.channel_id,
          r.remote?.latest.name,
          r.lane?.source_id,
        ]
          .join(' ')
          .toLowerCase()
          .includes(search.toLowerCase())
    )
    .sort((a, b) => (order[by](b) - order[by](a)) * (reverse ? -1 : 1))
  function two(a: React.ReactNode, b: React.ReactNode) {
    return (
      <div className='min-w-0 space-y-1'>
        <div className='font-medium'>{a}</div>
        <div className='text-muted-foreground text-xs! font-normal!'>{b}</div>
      </div>
    )
  }
  const verdict = (v?: Outcome) => (v == null ? '—' : <OutcomeText value={v} />)
  const plan = props.published
  // A quality-only binding always prices its own key. Report a fallback
  // only for a lane that normally receives its quote from the monitor.
  const rateFallback =
    plan?.warnings?.includes('direct_key_billing') &&
    props.rows.some(
      (r) =>
        r.lane?.cost_status === 'supplier_api' &&
        r.link &&
        !r.link.quality_only &&
        r.remote?.latest.rate == null
    )
  function purchase(row: Row) {
    if (
      plan?.pricing_basis !== 'sub_rate_5' ||
      !plan.score_scale_micros ||
      row.lane?.cost_micros == null ||
      (row.lane.cost_until != null && row.lane.cost_until * 1000 <= props.now)
    ) {
      return null
    }
    return row.lane.cost_micros / plan.score_scale_micros
  }
  function reason(r: Row) {
    if (r.lane?.short_quality?.standby) return word('low_sample')
    const why = r.lane?.short_quality?.state?.why
    if (why && why !== 'full' && why !== 'normal') return describe(why)
    const lane = r.lane
    if (lane?.reason === 'zero_target' && lane.share === 0) {
      const i = plan?.lanes?.findIndex(
        (l) =>
          l.channel_id === lane.channel_id &&
          l.credential_revision === lane.credential_revision &&
          l.actual_model === lane.actual_model
      )
      const basis = plan?.plan?.allocation_basis
      if (i != null && i >= 0 && basis && !basis.fallback) {
        const blocked = basis.blocked?.[i]
        if (blocked) return word(blocked)
      }
      return t('No weight in this mix')
    }
    return word(lane?.reason)
  }
  const columns: StaticDataTableColumn<Row>[] = [
    {
      id: 'id',
      header: t('Account and upstream'),
      className: 'sticky start-0 bg-card z-10 max-w-48',
      cellClassName:
        '@[61rem]:sticky @[61rem]:start-0 @[61rem]:bg-card @[61rem]:z-10 @[61rem]:min-w-28 @[61rem]:max-w-48',
      cell: (r) =>
        two(
          <Button
            size='xs'
            variant='link'
            className='h-auto min-h-7 max-w-full justify-start px-0 text-teal-800 dark:text-teal-300'
            aria-expanded={detail === r.entry.channel_id}
            aria-controls={detail === r.entry.channel_id ? panel : undefined}
            onClick={(event) => {
              opener.current = event.currentTarget
              open(
                r.entry.channel_id === detail ? undefined : r.entry.channel_id
              )
            }}
          >
            <span
              className='line-clamp-2 text-left text-sm! font-semibold! wrap-anywhere whitespace-normal'
              title={r.entry.name}
            >
              #{r.entry.channel_id} {r.entry.name}
            </span>
            <ChartNoAxesCombined aria-hidden='true' className='size-3.5' />
          </Button>,
          <span className='block truncate' title={r.lane?.source_id}>
            {r.lane?.source_id ?? '—'}
          </span>
        ),
    },
    {
      id: 'status',
      header: t('Status'),
      cell: (r) => {
        const state = status(r)
        const critical = ['fault', 'paused', 'low', 'review', 'alert'].includes(
          state
        )
        return two(
          <Badge
            variant='secondary'
            className={cn(
              'h-auto max-w-full text-xs! whitespace-normal',
              state === 'selected' &&
                'bg-teal-500/10 text-teal-800 dark:text-teal-300',
              needsAttention(r) &&
                'bg-amber-500/10 text-amber-800 dark:text-amber-300',
              critical && 'bg-rose-500/10 text-rose-700 dark:text-rose-300'
            )}
          >
            <span
              aria-hidden='true'
              className='size-1.5 shrink-0 rounded-full bg-current'
            />
            {tags[state]}
          </Badge>,
          <>
            {r.remote?.latest.mode === 'review' && state !== 'review' && (
              <span className='text-destructive'>{t('Manual review')} · </span>
            )}
            {(r.remote?.latest.alert || r.remote?.latest.mode === 'alert') &&
              state !== 'alert' && (
                <span className='text-destructive'>{t('Alert')} · </span>
              )}
            {r.lane?.short_quality?.standby && state !== 'standby' && (
              <span>{word('quality_standby')} · </span>
            )}
            {reason(r)}
          </>
        )
      },
      cellClassName: 'max-w-44 whitespace-normal @[61rem]:min-w-28',
    },
    {
      id: 'score',
      header: t('Intelligence'),
      cellClassName: '@[61rem]:min-w-24',
      cell: (r) => {
        const score = share(r.remote?.latest.score)
        return two(
          <div className='flex items-baseline gap-1.5'>
            <strong
              className={cn(
                'text-lg! leading-tight font-semibold! tabular-nums',
                score != null && 'text-teal-700 dark:text-teal-300',
                accountMatches(r, 'low') && 'text-rose-700 dark:text-rose-300'
              )}
            >
              {number(score)}
            </strong>
            <span className='text-muted-foreground text-xs! font-normal!'>
              n {number(r.lane?.maturity_n)}
            </span>
          </div>,
          <span className='inline-flex flex-wrap gap-x-2'>
            <span title={t('Long-term intelligence')}>
              Q {number(r.lane?.q_pct)}
            </span>
            <span title={t('Short-term protection')}>
              H {number(r.lane?.short_quality?.state?.h)}
            </span>
            {r.link?.quality_only && (
              <span className='text-teal-700 dark:text-teal-300'>
                {t('Quality only')} · #{r.link.remote_channel_id}
              </span>
            )}
          </span>
        )
      },
    },
    {
      id: 'target',
      header: t('Target / Actual'),
      cell: (row) => {
        const target = share(row.lane?.share)
        const actual = row.volume?.first_share
        return (
          <div className='grid min-w-24 grid-cols-[1fr_auto] items-center gap-x-2 gap-y-1 tabular-nums'>
            {target == null ? (
              <span />
            ) : (
              <Progress
                value={target}
                aria-label={t('Target share')}
                className='[&_[data-slot=progress-indicator]]:bg-teal-600 dark:[&_[data-slot=progress-indicator]]:bg-teal-400'
              />
            )}
            <span className='text-end font-semibold! text-teal-700 dark:text-teal-300'>
              {pct(target)}
            </span>
            {actual == null ? (
              <span />
            ) : (
              <Progress
                value={actual}
                aria-label={t('Actual share')}
                className='[&_[data-slot=progress-indicator]]:bg-indigo-500 dark:[&_[data-slot=progress-indicator]]:bg-indigo-400'
              />
            )}
            <span className='text-end text-indigo-700 dark:text-indigo-300'>
              {pct(actual)}
            </span>
          </div>
        )
      },
    },
    {
      id: 'tests',
      header: t('Fingerprint / Pelican'),
      cell: (r) =>
        two(
          <>
            {verdict(r.remote?.latest.fingerprint)} ·{' '}
            {verdict(r.remote?.latest.pelican)}
          </>,
          clock(time(r.remote?.latest.pelican_at))
        ),
    },
    {
      id: 'cost',
      header: t('Effective rate / Cost'),
      cell: (r) => {
        const value = purchase(r)
        if (r.lane?.cost_status === 'supplier_api') {
          return two(
            rate(value),
            value == null ? t('Expired') : word('supplier_api')
          )
        }
        return two(rate(r.remote?.latest.rate), rate(value))
      },
    },
    {
      id: 'purchase',
      header: t('Purchase rate change'),
      cell: (r) => {
        const start =
          props.summary?.plan?.plan_id === plan?.plan_id
            ? props.summary?.opening_rates?.[r.entry.channel_id]
            : undefined
        const current = purchase(r)
        if (start == null || current == null) return '—'
        return two(
          `${rate(start)} → ${rate(current)}`,
          clock(props.summary?.opening_at ?? 0)
        )
      },
    },
    {
      id: 'cache',
      header: `V7 · ${t('Cache / Success')}`,
      cell: ({ volume }) =>
        two(
          <>
            <span>{pct(volume?.cache_pct)}</span>
            {volume?.delivered != null &&
              volume.delivered > 0 &&
              volume.cache_samples != null && (
                <span
                  className='text-muted-foreground block text-xs! font-normal! @[74rem]:ms-2 @[74rem]:inline'
                  title={t('Deliveries with cache data / Total deliveries')}
                >
                  {t('Cache samples')} {number(volume.cache_samples)} /{' '}
                  {number(volume.delivered)}
                </span>
              )}
          </>,
          pct(volume?.success_pct)
        ),
    },
    {
      id: 'latency',
      header: t('Requests / P95'),
      cell: (r) =>
        two(
          number(r.volume?.attempts),
          r.volume?.latency_p95_ms == null
            ? '—'
            : `${number(r.volume.latency_p95_ms)} ms`
        ),
    },
    {
      id: 'reference',
      header: t('SUB cache · All groups · 1h'),
      cell: ({ lane, accountReference }) => {
        const ref = lane?.sub_cache ?? accountReference
        if (!ref) {
          const reason = lane?.sub_cache_status
          if (!reason || reason === 'matched') return '—'
          const missing = {
            outside_scope: t('Not linked to SUB'),
            unavailable: t('SUB account unavailable'),
            changed: t('Revision changed'),
            empty: t('No matching usage'),
          }
          return (
            <span className='text-muted-foreground text-xs'>
              {missing[reason]}
            </span>
          )
        }
        const used =
          lane?.cache_source === 'sub_account_all_groups_60m' ||
          lane?.cache_source === 'sub_hourly_account_average'
        const group = ref.group_hour
        return two(
          <span className={used ? 'text-primary font-semibold' : ''}>
            {ref.scope !== 'all_groups' && (
              <span>{t('SUB group cache (historical)')} </span>
            )}
            {pct(ref.cache_pct)}{' '}
            <span className='text-muted-foreground block text-xs! font-normal! @[74rem]:inline'>
              <span className='hidden @[74rem]:inline'>· </span>
              {t('Models')} {number(ref.model_count)} · {t('Requests')}{' '}
              {number(ref.requests)}
            </span>
          </span>,
          <>
            <span>{used ? t('Used in plan') : t('Reference only')}</span>
            {ref.scope === 'all_groups' && (
              <span className='block tabular-nums'>
                {t('This group')} {pct(group?.cache_pct)}
                {group && (
                  <>
                    {' '}
                    · {t('Requests')} {number(group.requests)}
                  </>
                )}
              </span>
            )}
          </>
        )
      },
    },
    {
      id: 'weight',
      header: t('Base / Protection'),
      cell: (r) =>
        two(
          pct(share(r.lane?.short_quality?.base ?? r.lane?.share)),
          <>H {number(r.lane?.short_quality?.state?.h)}</>
        ),
    },
    {
      id: 'effective',
      header: t('Protected weight'),
      cell: (r) => {
        const s = r.lane?.short_quality
        if (!s?.state || s.state.h == null) return '—'
        return two(
          pct(s.base * s.state.h),
          s.held ? t('Held') : pct(share(s.target))
        )
      },
    },
    {
      id: 'expiry',
      header: t('Valid until / Next test'),
      cell: (r) =>
        two(
          clock(time(r.remote?.latest.valid_until)),
          clock(time(r.remote?.latest.next_pelican_at))
        ),
    },
    {
      id: 'binding',
      header: t('Request / Actual model'),
      cell: (r) =>
        two(
          props.name,
          r.lane?.actual_model ??
            r.entry.mapping?.[props.name] ??
            (r.unsupported ? '—' : props.name)
        ),
    },
    {
      id: 'rate',
      header: t('Rate change'),
      cellClassName: (r) =>
        r.remote?.latest.rate_change
          ? 'font-semibold text-amber-800 dark:text-amber-300'
          : undefined,
      cell: (r) =>
        two(
          r.remote?.latest.rate_change ? (
            <>
              {rate(r.remote.latest.rate_change.from)} →{' '}
              {rate(r.remote.latest.rate_change.to)}
            </>
          ) : (
            '—'
          ),
          clock(time(r.remote?.latest.rate_change?.observed_at))
        ),
    },
    {
      id: 'updated',
      header: t('Fingerprint / Next test'),
      cell: (r) =>
        two(
          clock(time(r.remote?.latest.fingerprint_at)),
          clock(time(r.remote?.latest.next_fingerprint_at))
        ),
    },
  ]
  const supported = props.rows.filter((r) => !r.unsupported)
  const counts = supported.filter((r) => r.link).length
  const q = selected?.remote?.latest
  return (
    <div className='min-w-0 space-y-3 text-sm'>
      <AccountOverview {...props} />
      <div className='bg-card flex flex-wrap items-center gap-2 rounded-2xl border p-3 shadow-xs'>
        <div className='relative min-w-0 basis-full sm:basis-52'>
          <Search
            aria-hidden='true'
            className='text-muted-foreground pointer-events-none absolute start-2 top-1/2 size-4 -translate-y-1/2'
          />
          <Input
            className='w-full ps-8'
            value={search}
            placeholder={t('Find account or upstream')}
            aria-label={t('Search')}
            onChange={(e) => setSearch(e.target.value)}
          />
        </div>
        <Pick
          compact
          label={t('Status')}
          value={filter}
          items={[
            { value: 'all', label: t('All statuses') },
            ...Object.entries(tags).map(([value, label]) => ({ value, label })),
          ]}
          onChange={setFilter}
        />
        <Pick
          compact
          label={t('Sort by')}
          value={by}
          items={[
            { value: 'target', label: t('Target share') },
            { value: 'actual', label: t('Actual share') },
            { value: 'score', label: t('Intelligence') },
            { value: 'cache', label: t('Measured in V7') },
            { value: 'reference', label: t('SUB cache · All groups · 1h') },
            { value: 'cost', label: t('Cost') },
            { value: 'channel', label: t('Channel') },
          ]}
          onChange={sort}
        />
        <Button variant='outline' size='sm' onClick={() => flip(!reverse)}>
          {reverse ? (
            <ArrowUpNarrowWide aria-hidden='true' />
          ) : (
            <ArrowDownWideNarrow aria-hidden='true' />
          )}
          {reverse ? t('Ascending') : t('Descending')}
        </Button>
        <label className='flex items-center gap-2'>
          <Checkbox
            checked={onlyAttention}
            onCheckedChange={setOnlyAttention}
          />
          {t('Needs attention')}
          <Badge variant={attention ? 'destructive' : 'secondary'}>
            {number(attention)}
          </Badge>
        </label>
        <span className='text-muted-foreground ms-auto text-xs tabular-nums'>
          {props.sensitive && props.directory && (
            <>
              {t('Linked for this model')} {number(counts)}/
              {number(supported.length)} ·{' '}
            </>
          )}
          {t('Beijing time')}
        </span>
        <Button
          size='sm'
          variant={expanded ? 'secondary' : 'outline'}
          aria-pressed={expanded}
          onClick={() => setExpanded(!expanded)}
        >
          <Columns3 aria-hidden='true' />
          {t('All metrics')}
        </Button>
      </div>
      {selected && (
        <section
          id={panel}
          aria-labelledby={`${panel}-title`}
          className='bg-card grid min-w-0 grid-cols-2 gap-3 rounded-2xl border border-teal-600/30 p-4 tabular-nums shadow-xs sm:grid-cols-3 [&>*]:wrap-anywhere'
        >
          <div>
            <h3
              id={`${panel}-title`}
              tabIndex={-1}
              ref={heading}
              className='scroll-mt-28 text-base font-semibold text-teal-800 dark:text-teal-300'
            >
              #{selected.entry.channel_id} {selected.entry.name}
            </h3>
            <p className='text-muted-foreground text-xs'>
              {selected.link?.account_id ?? t('Unbound')}
            </p>
          </div>
          {two(
            selected.remote?.latest.name ?? '—',
            <>
              DMIT1 · {selected.remote?.channel_id ?? '—'}
              {selected.link?.quality_only && (
                <span className='block'>
                  {t('Quality only')} · {t('Independent pricing')}
                </span>
              )}
            </>
          )}
          {two(
            `${t('Valid dual results')} ${number(selected.lane?.quality_n)}`,
            `${t('Valid until')} ${clock(time(q?.valid_until))}`
          )}
          {two(
            <>
              {t('Fingerprint')} · {verdict(q?.fingerprint)}
            </>,
            clock(time(q?.fingerprint_at))
          )}
          {two(
            <>
              {t('Pelican')} · {verdict(q?.pelican)}
            </>,
            clock(time(q?.pelican_at))
          )}
          {two(
            `${word(selected.lane?.cost_status)} · ${rate(selected.lane?.cost_until ? purchase(selected) : q?.rate)}`,
            `${t('Valid until')} ${clock(selected.lane?.cost_until || time(q?.rate_valid_until))}`
          )}
          {selectedCache && (
            <>
              {two(
                `${selectedCache.scope === 'all_groups' ? t('SUB cache · All groups · 1h') : t('SUB group cache (historical)')} · ${pct(
                  selectedCache.cache_pct
                )}`,
                t('{{cached}} cached / {{total}} input tokens', {
                  cached: number(selectedCache.cached),
                  total: number(selectedCache.input),
                })
              )}
              {selectedCache.scope === 'all_groups' &&
                two(
                  `${t('This group')} · ${pct(selectedCache.group_hour?.cache_pct)}`,
                  selectedCache.group_hour
                    ? t('{{cached}} cached / {{total}} input tokens', {
                        cached: number(selectedCache.group_hour.cached),
                        total: number(selectedCache.group_hour.input),
                      })
                    : t('No matching usage')
                )}
              {two(
                `${t('Last updated')} · ${clock(selectedCache.as_of)}`,
                `${t('Valid until')} · ${clock(selectedCache.valid_until)}`
              )}
              {two(
                `${t('Cache source')} · ${selected.lane ? word(selected.lane.cache_source) : t('Reference only')}`,
                `${t('Models')} ${number(selectedCache.model_count)} · ${t('Requests')} ${number(selectedCache.requests)}`
              )}
            </>
          )}
          <AccountHistory selected={selected} view={props} />
          <div className='col-span-full flex flex-wrap gap-2 [&_button]:h-auto [&_button]:min-h-7 [&_button]:max-w-full [&_button]:whitespace-normal'>
            {selected.remote && (
              <Button
                size='sm'
                variant='outline'
                onClick={() => props.navigateTab('monitor', props.name, detail)}
              >
                {t('Live intelligence')}
              </Button>
            )}
            <Button
              size='sm'
              onClick={() => props.navigateTab('quality', props.name, detail)}
            >
              {t('Intelligence history and tuning')}
            </Button>
            <Button
              size='sm'
              variant='outline'
              onClick={() => props.navigateTab('replay', props.name, detail)}
            >
              {t('Dispatch replay')}
            </Button>
            {props.sensitive && (
              <Button
                size='sm'
                variant='outline'
                onClick={() => props.navigateTab('inputs', props.name, detail)}
              >
                {t('Cost and intelligence')}
              </Button>
            )}
            <Button size='sm' variant='ghost' onClick={() => open(undefined)}>
              {t('Close')}
            </Button>
          </div>
        </section>
      )}
      <div className='bg-card [&_th]:bg-muted overflow-hidden rounded-2xl shadow-xs [&_td]:tabular-nums [&_th]:text-xs! [&_th]:font-medium! [&>div]:rounded-2xl'>
        <QualityTable
          layout='monitor'
          columns={
            expanded
              ? columns
              : columns.filter((column) => overviewColumns.has(column.id))
          }
          data={visible}
          getRowKey={(r) => String(r.entry.channel_id)}
          emptyContent={t('No matching accounts')}
          getRowClassName={(r) => {
            if (r.entry.channel_id === detail) return 'bg-teal-500/10'
            if (
              ['fault', 'paused', 'low', 'review', 'alert'].includes(status(r))
            ) {
              return 'bg-destructive/5'
            }
            if (needsAttention(r)) return 'bg-amber-500/5'
          }}
        />
      </div>
      <p className='text-muted-foreground text-xs leading-relaxed'>
        {t(
          'Q is the long-term grade. n counts maturity samples. H is short-term protection.'
        )}{' '}
        {t(
          'V7 cache, success and P95 use the selected period for this credential and upstream model. Cache is token weighted. Actual share counts first placements. A dash means no measurement.'
        )}{' '}
        {t(
          'The group figure is for comparison. Automatic plans use the verified SUB account average first, then V7 measurements. V7 statistics and charges stay separate.'
        )}
      </p>
      {plan?.warnings?.includes('quality_standby') && (
        <p role='status' className='text-xs text-amber-800 dark:text-amber-300'>
          {t(
            'A healthy account with limited delivery history is taking traffic within the quality, cache and cost limits. Check the target share for the resulting allocation.'
          )}
        </p>
      )}
      {rateFallback && (
        <p role='status' className='text-xs text-amber-800 dark:text-amber-300'>
          {t(
            'Monitoring rates are missing or delayed. Some rates come directly from the supplier. No new quality scores were inferred.'
          )}
        </p>
      )}
      {plan?.warnings?.includes('dmit_window') && (
        <p role='status'>{t('Rolling quality during monitoring breaks')}</p>
      )}
      {plan?.warnings?.includes('cold_lower_bound') && (
        <p className='text-xs text-amber-800 dark:text-amber-300'>
          {t(
            'Some accounts have no cache data. The solver uses a lower bound until the upstream reports cache counts.'
          )}
        </p>
      )}
      {props.sensitive && props.directory && (
        <Mappings {...props} directory={props.directory} />
      )}
    </div>
  )
}
