import { Link } from '@tanstack/react-router'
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
import { ArrowRight, ArrowUpDown, Search } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { Button, buttonVariants } from '@/components/ui/button'
import {
  InputGroup,
  InputGroupAddon,
  InputGroupInput,
} from '@/components/ui/input-group'
import { Progress } from '@/components/ui/progress'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'

import { SoftAdmissionStatus } from '../components/channel-stability-status'
import { RecoveryStatus } from '../components/recovery-status'
import { usePoolQuery } from './api'
import { Pager, Pick, State } from './Fields'
import { usePoolText } from './labels'
import { poolMetric } from './metric'
import type { Entry, History, Panel } from './types'

export function Drain(props: Panel & { entry: Entry; all?: boolean }) {
  const { t } = useTranslation()
  const { pools } = usePoolText()
  const id = props.entry.channel_id
  const key = props.all ? '*' : props.model
  const draining = props.pool.drains[key]?.[id]
  const scope = props.all ? t('All models') : key
  const text = draining ? t('Resume in this pool') : t('Drain this pool')
  return (
    <Button
      type='button'
      variant='outline'
      size='sm'
      disabled={!props.canOperate || !key}
      onClick={() =>
        props.confirm({
          title: text,
          danger: !draining,
          detail: [
            pools[props.pool.pool_id],
            scope,
            props.entry.name,
            t('Other pools and global health remain unchanged.'),
          ].join(' · '),
          url: `/pools/${props.pool.pool_id}/channels/${id}/admission`,
          body: {
            model: key,
            admission: draining ? 'accept' : 'pool_drain',
            credential_revision: props.entry.credential_revision,
            base_version: props.pool.version,
            confirm_all: Boolean(props.all),
          },
        })
      }
    >
      {text}
      {props.all ? ` · ${scope}` : ''}
    </Button>
  )
}

export function Recheck(props: Panel & { entry: Entry }) {
  const { t } = useTranslation()
  if (props.pool.fixed_gateway) {
    return (
      <Link
        to='/pools/$pool'
        className={buttonVariants({ variant: 'outline', size: 'sm' })}
        params={{ pool: props.pool.pool_id }}
        search={{
          tab: 'monitor',
          model: props.model,
          channel: props.entry.channel_id,
        }}
      >
        {t('Live intelligence')}
      </Link>
    )
  }
  const l = props.summary?.plan?.lanes.find(
    (row) => row.channel_id === props.entry.channel_id
  )
  return (
    <Button
      variant='outline'
      size='sm'
      disabled={!props.canOperate || !l?.round_id || !l.test_set_version}
      onClick={() =>
        props.confirm({
          title: t('Request a different test set'),
          detail: [
            props.entry.name,
            l?.actual_model,
            t('The worker must reserve budget before sending a request.'),
          ].join(' · '),
          method: 'post',
          url: `/pools/${props.pool.pool_id}/quality-rechecks`,
          body: {
            base_version: props.pool.version,
            model: props.model,
            channel_id: props.entry.channel_id,
            credential_revision: props.entry.credential_revision,
            actual_model: l?.actual_model,
            round_id: l?.round_id,
            test_set_version: l?.test_set_version,
          },
        })
      }
    >
      {t('Request a different test set')}
    </Button>
  )
}

type Share = 'first_share' | 'delivery_share' | 'token_share' | 'cost_share'

export function ChannelTable(props: Panel) {
  const { t } = useTranslation()
  const { money, pct, number, word, rate } = usePoolText()
  const [search, setSearch] = useState('')
  const [page, setPage] = useState(0)
  const [sort, setSort] = useState<'name' | 'share'>('share')
  const [focus, setFocus] = useState<number>()
  const [basis, setBasis] = useState<Share>('first_share')
  const plan = props.summary?.plan
  const stats = props.summary?.stats
  const lane = (entry: Entry) =>
    plan?.lanes.find((l) => l.channel_id === entry.channel_id)
  const volumes = (entry: Entry) => stats?.channels[entry.channel_id]
  const channels = props.entries
    .filter((e) =>
      [e.name, String(e.channel_id), lane(e)?.source_id]
        .join(' ')
        .toLowerCase()
        .includes(search.trim().toLowerCase())
    )
    .sort((a, b) => {
      if (sort === 'name') return a.name.localeCompare(b.name)
      return (
        (lane(b)?.share ?? 0) - (lane(a)?.share ?? 0) ||
        a.channel_id - b.channel_id
      )
    })
  const currentPage = Math.max(
    0,
    Math.min(page, Math.ceil(channels.length / 12) - 1)
  )
  const shares: { value: Share; label: string }[] = [
    { value: 'first_share', label: t('First placements') },
    { value: 'delivery_share', label: t('Final deliveries') },
    { value: 'token_share', label: t('Input tokens') },
    { value: 'cost_share', label: t('Actual spend') },
  ]
  const selected = props.entries.find((e) => e.channel_id === focus)
  const columns: StaticDataTableColumn<Entry>[] = [
    {
      id: 'name',
      header: (
        <Button
          variant='ghost'
          size='sm'
          onClick={() => setSort(sort === 'name' ? 'share' : 'name')}
        >
          {t('Channel')}
          <ArrowUpDown aria-hidden='true' />
        </Button>
      ),
      cell: (e) => {
        const linked = props.pools.filter(
          (p) => p.binding && e.groups.includes(p.binding.hc_group)
        )
        return (
          <div className='flex max-w-48 min-w-0 flex-col gap-1'>
            <Button
              size='sm'
              variant='link'
              className='h-auto max-w-full justify-start p-0 text-start'
              onClick={() => setFocus(e.channel_id)}
            >
              <span className='truncate'>{e.name}</span>
            </Button>
            <div className='text-muted-foreground truncate text-xs'>
              #{e.channel_id} · {word(lane(e)?.source_id ?? 'unknown')} ·{' '}
              {linked.map((i) => i.pool_id).join('/')}
            </div>
          </div>
        )
      },
    },
    {
      id: 'status',
      header: t('Admission'),
      cell: (e) => {
        const row = lane(e)
        const metric = poolMetric(props, e)
        const drain =
          props.pool.drains['*']?.[e.channel_id] ||
          props.pool.drains[props.model]?.[e.channel_id]
        let reason = row?.reason
        if (!e.enabled) reason = 'down'
        if (drain) reason = 'pool_drain'
        return (
          <div className='flex max-w-40 flex-col gap-1'>
            <State value={reason ?? 'waiting'} />
            <span className='text-muted-foreground text-xs'>
              {word(row?.role)} · {pct(metric?.soft_admission_percent)}
            </span>
          </div>
        )
      },
    },
    {
      id: 'quality',
      header: t('Quality'),
      className: 'hidden md:table-cell',
      cellClassName: 'hidden md:table-cell',
      cell: (e) => (
        <div className='tabular-nums'>
          {pct(lane(e)?.q_pct)}
          <div className='text-muted-foreground text-xs'>
            {lane(e)?.quality_source === 'manual'
              ? t('Manual')
              : `n = ${number(lane(e)?.quality_n)}`}{' '}
            · {word(lane(e)?.quality_state)}
          </div>
        </div>
      ),
    },
    {
      id: 'cache',
      header: t('Cache'),
      className: 'hidden lg:table-cell',
      cellClassName: 'hidden lg:table-cell',
      cell: (e) => pct(lane(e)?.cache_pct),
    },
    {
      id: 'cost',
      header: t('Unit cost'),
      className: 'hidden xl:table-cell',
      cellClassName: 'hidden xl:table-cell',
      cell: (e) => (
        <div className='tabular-nums'>
          {plan?.pricing_basis === 'sub_rate_5'
            ? rate((lane(e)?.cost_micros ?? Number.NaN) / 1e6)
            : money(lane(e)?.cost_micros, plan?.currency)}
          <div className='text-muted-foreground text-xs'>
            {word(lane(e)?.cost_status)}
          </div>
        </div>
      ),
    },
    {
      id: 'mix',
      header: t('Target / actual'),
      cell: (e) => {
        const l = lane(e)
        const v = volumes(e)?.[basis]
        return (
          <div className='flex min-w-20 flex-col gap-1.5 tabular-nums sm:min-w-32'>
            <div className='flex justify-between gap-1 text-xs'>
              <b>{pct(l ? 100 * l.share : null)}</b>
              <span>{pct(v)}</span>
            </div>
            <Progress
              value={l ? 100 * l.share : 0}
              aria-label={`${t('Target')} ${e.name}`}
            />
            <Progress
              value={v ?? 0}
              aria-label={`${t('Actual')} ${e.name}`}
              className='[&_[data-slot=progress-indicator]]:bg-chart-2'
            />
          </div>
        )
      },
    },
    {
      id: 'count',
      header: t('Deliveries'),
      className: 'hidden lg:table-cell',
      cellClassName: 'hidden lg:table-cell',
      cell: (e) => (
        <div className='tabular-nums'>
          {number(volumes(e)?.delivered)}
          <div className='text-muted-foreground text-xs'>
            {pct(lane(e)?.final_pct)}
          </div>
        </div>
      ),
    },
    {
      id: 'detail',
      header: t('Details'),
      cell: (e) => (
        <Button
          variant='ghost'
          size='icon'
          aria-label={`${t('Details')} ${e.name}`}
          onClick={() => setFocus(e.channel_id)}
        >
          <ArrowRight aria-hidden='true' />
        </Button>
      ),
    },
  ]
  return (
    <section className='flex min-w-0 flex-col gap-3'>
      <header className='flex flex-wrap items-center justify-between gap-2'>
        <div>
          <h3 className='font-semibold'>
            {t('Channel allocation')} · {number(channels.length)}
          </h3>
          <p className='text-muted-foreground mt-1 text-xs'>
            {t(
              'Targets apply to eligible first placements. Retries and existing sessions are counted separately.'
            )}
          </p>
        </div>
        <div className='flex min-w-0 flex-wrap gap-2'>
          <InputGroup className='w-44'>
            <InputGroupInput
              aria-label={t('Search channels')}
              placeholder={t('Search channels')}
              value={search}
              onChange={(e) => {
                setSearch(e.target.value)
                setPage(0)
              }}
            />
            <InputGroupAddon>
              <Search aria-hidden='true' />
            </InputGroupAddon>
          </InputGroup>
          <Pick
            compact
            label={t('Comparison basis')}
            items={shares}
            value={basis}
            onChange={(v) =>
              setBasis(
                shares.find((x) => x.value === v)?.value ?? 'first_share'
              )
            }
          />
        </div>
      </header>
      <StaticDataTable
        columns={columns}
        data={channels.slice(currentPage * 12, currentPage * 12 + 12)}
        getRowKey={(row) => row.channel_id}
        emptyContent={<EmptyState title={t('No matching channels')} />}
      />
      <Pager
        total={channels.length}
        page={currentPage}
        onChange={setPage}
        size={12}
      />
      {selected && (
        <ChannelDetails
          {...props}
          entry={selected}
          close={() => setFocus(undefined)}
        />
      )}
    </section>
  )
}

function ChannelDetails(props: Panel & { entry: Entry; close: () => void }) {
  const { t } = useTranslation()
  const { word, clock, number, pct, money, rate } = usePoolText()
  const id = props.entry.channel_id
  const plan = props.summary?.plan
  const row = plan?.lanes.find((l) => l.channel_id === id)
  const volume = props.summary?.stats.channels[id]
  const metric = poolMetric(props, props.entry)
  const log = usePoolQuery<History>(
    props,
    `/pools/${props.pool.pool_id}/decisions?channel_id=${
      id
    }&model=${encodeURIComponent(props.model)}&limit=24`
  )
  const rows = [
    [t('Last delivery'), `${clock(volume?.last_dispatch)} UTC+8`],
    [t('Target'), pct(row ? 100 * row.share : null)],
    [t('First placements'), pct(volume?.first_share)],
    [t('Final deliveries'), pct(volume?.delivery_share)],
    [t('Input tokens'), pct(volume?.token_share)],
    [t('Actual spend'), pct(volume?.cost_share)],
    [t('Shadow'), number(volume?.shadow)],
    [
      t('Unit cost'),
      plan?.pricing_basis === 'sub_rate_5'
        ? rate((row?.cost_micros ?? Number.NaN) / 1e6)
        : money(row?.cost_micros, plan?.currency),
    ],
    [t('Quality'), `${pct(row?.q_pct)} · n = ${number(row?.quality_n)}`],
    [t('Cache'), pct(row?.cache_pct)],
    [t('Last check'), `${clock(row?.last_quality)} UTC+8`],
    [t('Credential version'), props.entry.credential_revision.slice(0, 8)],
  ]
  return (
    <Sheet
      open
      onOpenChange={(open) => {
        if (!open) props.close()
      }}
    >
      <SheetContent className='w-full overflow-y-auto sm:max-w-lg'>
        <SheetHeader>
          <SheetTitle>{props.entry.name}</SheetTitle>
          <SheetDescription>
            #{id} · {props.model} · {word(row?.reason)}
          </SheetDescription>
        </SheetHeader>
        <div className='flex flex-col gap-5 px-5 pb-6 text-sm'>
          {props.entry.multi_key && (
            <p>{t('Channel-level evidence only. Multiple keys are in use.')}</p>
          )}
          <dl className='grid grid-cols-2 gap-3'>
            {rows.map(([key, v]) => (
              <div key={key} className='min-w-0'>
                <dt className='text-muted-foreground text-xs'>{key}</dt>
                <dd className='mt-1 break-words tabular-nums'>{v}</dd>
              </div>
            ))}
          </dl>
          {metric && (
            <>
              <SoftAdmissionStatus state={metric} />
              <RecoveryStatus state={metric} health={metric.health} />
            </>
          )}
          <div className='flex flex-wrap gap-2'>
            <Drain {...props} />
            <Drain {...props} all />
            <Recheck {...props} />
          </div>
          <h4 className='font-medium'>{t('Recent attempts')} · UTC+8</h4>
          {log.data?.items
            .filter((e) => e.phase === 'outcome')
            .slice(0, 5)
            .map((e) => (
              <div
                key={e.record_id}
                className='flex flex-wrap gap-2 border-b pb-2 text-xs'
              >
                <span>{clock(Date.parse(e.recorded_at) / 1000)}</span>
                <State value={e.user_outcome} />
                <span>{word(e.decision)}</span>
              </div>
            ))}
          {!log.data?.items.length && <p>{t('Insufficient evidence')}</p>}
        </div>
      </SheetContent>
    </Sheet>
  )
}
