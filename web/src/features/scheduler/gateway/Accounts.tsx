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
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'

import { Pick } from '../pools/Fields'
import { usePoolText } from '../pools/labels'
import type { Outcome } from '../quality/monitor-data'
import { OutcomeText } from '../quality/MonitorDetails'
import { useText } from '../quality/use-text'
import { AccountHistory } from './AccountHistory'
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
function share(n?: number) {
  return n == null ? null : n * 100
}

export function Accounts(props: View) {
  const { t } = useTranslation()
  const { word, clock, number, pct, rate } = usePoolText()
  const { describe } = useText()
  const [search, setSearch] = useState('')
  const [filter, setFilter] = useState('all')
  const [onlyAttention, setOnlyAttention] = useState(false)
  const [by, sort] = useState('target')
  const [reverse, flip] = useState(false)
  const [detail, open] = useState(props.channel)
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
      <div className='space-y-1'>
        <div className='font-medium'>{a}</div>
        <div className='text-muted-foreground text-xs'>{b}</div>
      </div>
    )
  }
  const verdict = (v?: Outcome) => (v == null ? '—' : <OutcomeText value={v} />)
  const plan = props.published
  function purchase(row: Row) {
    if (
      plan?.pricing_basis !== 'sub_rate_5' ||
      !plan.score_scale_micros ||
      row.lane?.cost_micros == null ||
      (row.lane.cost_until != null && row.lane.cost_until * 1000 <= Date.now())
    ) {
      return null
    }
    return row.lane.cost_micros / plan.score_scale_micros
  }
  function reason(r: Row) {
    if (r.lane?.short_quality?.standby) return word('low_sample')
    const why = r.lane?.short_quality?.state?.why
    return why && why !== 'full' ? describe(why) : word(r.lane?.reason)
  }
  const columns: StaticDataTableColumn<Row>[] = [
    {
      id: 'id',
      header: t('Account and upstream'),
      className: 'sticky start-0 bg-card z-10 max-w-28 sm:max-w-52',
      cellClassName: 'sticky start-0 bg-card z-10 max-w-28 sm:max-w-52',
      cell: (r) =>
        two(
          <Button
            size='xs'
            variant='link'
            className='max-w-full px-0'
            onClick={() =>
              open(
                r.entry.channel_id === detail ? undefined : r.entry.channel_id
              )
            }
          >
            <span className='truncate' title={r.entry.name}>
              #{r.entry.channel_id} {r.entry.name}
            </span>
          </Button>,
          <span className='block truncate' title={r.lane?.source_id}>
            {r.lane?.source_id ?? '—'}
          </span>
        ),
    },
    {
      id: 'score',
      header: t('Intelligence'),
      cell: (r) =>
        two(
          number(share(r.remote?.latest.score ?? undefined)),
          <>
            <span className='hidden sm:inline'>
              Q {number(r.lane?.q_pct)} · n {number(r.lane?.maturity_n)}
            </span>
            <span className='sm:hidden'>
              H {number(r.lane?.short_quality?.state?.h)}
            </span>
          </>
        ),
    },
    {
      id: 'target',
      header: t('Target / Actual'),
      cell: (r) =>
        two(
          <span className='text-primary'>{pct(share(r.lane?.share))}</span>,
          pct(r.volume?.first_share)
        ),
    },
    {
      id: 'status',
      header: t('Status'),
      cell: (r) =>
        two(
          <Badge
            variant={
              [
                'selected',
                'standby',
                'pending',
                'unbound',
                'unsupported',
                'zero',
                'break',
              ].includes(status(r))
                ? 'secondary'
                : 'destructive'
            }
          >
            {tags[status(r)]}
          </Badge>,
          <>
            {r.remote?.latest.mode === 'review' && status(r) !== 'review' && (
              <span className='text-destructive'>{t('Manual review')} · </span>
            )}
            {(r.remote?.latest.alert || r.remote?.latest.mode === 'alert') &&
              status(r) !== 'alert' && (
                <span className='text-destructive'>{t('Alert')} · </span>
              )}
            {r.lane?.short_quality?.standby && status(r) !== 'standby' && (
              <span>{word('quality_standby')} · </span>
            )}
            {reason(r)}
          </>
        ),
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
                  className='text-muted-foreground ms-2 text-xs font-normal'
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
      id: 'reference',
      header: t('SUB cache · All models · 1h'),
      cell: ({ lane, accountReference }) => {
        const ref = lane?.sub_cache ?? accountReference
        if (!ref) {
          const reason = lane?.sub_cache_status
          if (!reason || reason === 'matched') return '—'
          const missing = {
            outside_scope: t('Not linked to SUB'),
            unavailable: t('Not active in SUB group'),
            changed: t('Revision changed'),
            empty: t('No matching usage'),
          }
          return (
            <span className='text-muted-foreground text-xs'>
              {missing[reason]}
            </span>
          )
        }
        const used = lane?.cache_source === 'sub_hourly_account_average'
        return two(
          <span className={used ? 'text-primary font-semibold' : ''}>
            {pct(ref.cache_pct)}{' '}
            <span className='text-muted-foreground text-xs font-normal'>
              · {t('Models')} {number(ref.model_count)} · {t('Requests')}{' '}
              {number(ref.requests)}
            </span>
          </span>,
          used ? t('Used in plan') : t('Reference only')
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
    <div className='space-y-3 text-sm'>
      <div className='flex flex-wrap items-center gap-2'>
        <Input
          className='w-52 max-w-full'
          value={search}
          placeholder={t('Find account or upstream')}
          aria-label={t('Search')}
          onChange={(e) => setSearch(e.target.value)}
        />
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
            { value: 'reference', label: t('SUB cache · All models · 1h') },
            { value: 'cost', label: t('Cost') },
            { value: 'channel', label: t('Channel') },
          ]}
          onChange={sort}
        />
        <Button variant='outline' size='sm' onClick={() => flip(!reverse)}>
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
        <span className='text-muted-foreground ms-auto text-xs'>
          {t('Linked for this model')} {counts}/{supported.length} ·{' '}
          {t('Beijing time')}
        </span>
      </div>
      {selected && (
        <div className='bg-muted/30 grid gap-3 rounded-xl border p-4 sm:grid-cols-3'>
          {two(
            `#${selected.entry.channel_id} ${selected.entry.name}`,
            selected.link?.account_id ?? t('Unbound')
          )}
          {two(
            selected.remote?.latest.name ?? '—',
            `DMIT1 · ${selected.remote?.channel_id ?? '—'}`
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
                `${t('SUB cache · All models · 1h')} · ${pct(
                  selectedCache.cache_pct
                )}`,
                t('{{cached}} cached / {{total}} input tokens', {
                  cached: number(selectedCache.cached),
                  total: number(selectedCache.input),
                })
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
          <div className='col-span-full flex flex-wrap gap-2'>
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
        </div>
      )}
      <StaticDataTable
        columns={columns}
        data={visible}
        getRowKey={(r) => r.entry.channel_id}
        emptyContent={t('No matching accounts')}
        tableClassName='text-xs tabular-nums'
        getRowClassName={(r) => {
          if (r.entry.channel_id === detail) return 'bg-accent'
          if (
            ['fault', 'paused', 'low', 'review', 'alert'].includes(status(r))
          ) {
            return 'bg-destructive/5'
          }
          if (needsAttention(r)) return 'bg-amber-500/5'
        }}
      />
      <p className='text-muted-foreground text-xs'>
        {t(
          'Q is the long-term grade. n counts maturity samples. H is short-term protection.'
        )}{' '}
        {t(
          'V7 cache, success and P95 use the selected period for this credential and upstream model. Cache is token weighted. Actual share counts first placements. A dash means no measurement.'
        )}{' '}
        {t(
          'SUB data only fills gaps in planning. V7 statistics and charges stay separate.'
        )}
      </p>
      {plan?.warnings?.includes('quality_standby') && (
        <p role='status' className='text-xs text-amber-800 dark:text-amber-300'>
          {t(
            'A healthy account with limited delivery history is taking traffic within the quality, cache and cost limits. Check the target share for the resulting allocation.'
          )}
        </p>
      )}
      {plan?.warnings?.includes('direct_key_billing') && (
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
