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
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import {
  Activity,
  ArrowUpRight,
  Boxes,
  BrainCircuit,
  ChartNoAxesCombined,
  CheckCircle2,
  Clock3,
  Database,
  History,
  Inbox,
  Layers3,
  RefreshCw,
  ShieldCheck,
  SlidersHorizontal,
  Users,
} from 'lucide-react'
import { lazy, Suspense, useState, useEffect, useContext } from 'react'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { SectionPageLayout } from '@/components/layout'
import { LoadingState } from '@/components/loading-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { getServerErrorMessage } from '@/lib/server-error-message'
import { cn } from '@/lib/utils'

import { read } from '../pools/api'
import { Pick } from '../pools/Fields'
import { usePoolText } from '../pools/labels'
import { poolIds, type Summary } from '../pools/types'
import type { PlanReference } from '../quality/types'
import { InputDesk } from '../source/InputDesk'
import { Accounts } from './Accounts'
import { InventoryContext } from './inventory-context'
import { boundReading } from './readings'
import { SubCacheSync } from './SubCacheSync'
import type {
  Directory,
  Props,
  Row,
  Settings,
  Tab,
  Trial,
  View,
  Weight,
} from './types'

const Monitor = lazy(() => import('../quality/Monitor'))
const Quality = lazy(() => import('./Research'))
const Strategy = lazy(() => import('./Strategy'))
const Dispatch = lazy(() => import('./Dispatch'))

const tabIcons = {
  accounts: Users,
  allocation: SlidersHorizontal,
  inputs: Database,
  monitor: Activity,
  quality: BrainCircuit,
  replay: History,
  records: ChartNoAxesCombined,
}

function Content(props: View & { now: number }) {
  switch (props.tab) {
    case 'allocation':
      return <Strategy {...props} />
    case 'quality':
      return <Quality {...props} />
    case 'monitor':
      return (
        <Monitor
          userId={props.userId}
          group={
            props.sensitive
              ? props.rows.flatMap((row) =>
                  row.remote ? [row.remote.latest] : []
                )
              : undefined
          }
          initialUpstream={
            props.rows.find((row) => row.entry.channel_id === props.channel)
              ?.remote?.channel_id
          }
          groupAsOf={props.directory?.synced_ms}
          refreshGroup={props.update}
          replay={{ models: props.cfg.models, jump: props.locate }}
        />
      )
    case 'inputs':
      return (
        props.sensitive && (
          <InputDesk
            id={props.id}
            userId={props.userId}
            version={props.group.version}
            initialModel={props.name}
            initialChannel={props.channel}
            selectModel={(m) => props.navigateTab('inputs', m)}
            onStatus={props.update}
          />
        )
      )
    case 'records':
    case 'replay':
      return <Dispatch key={props.tab} {...props} />
    default:
      return <Accounts {...props} />
  }
}

export default function GatewayDesk(props: Props) {
  const { t } = useTranslation()
  const query = useQueryClient()
  const openInventory = useContext(InventoryContext)
  const [trial, setTrial] = useState<Trial>()
  const [link, follow] = useState<{
    model: string
    target: Tab
    plan: PlanReference
  }>()
  const navigate: Props['navigateTab'] = (...args) => {
    follow(undefined)
    setProbe(undefined)
    props.navigateTab(...args)
  }
  const [probe, setProbe] = useState<{ model: string; id: string }>()
  const { word, clock } = usePoolText()
  const base = `/pools/${props.id}`
  const scope = ['scheduler', props.userId, 'v7', props.id]
  const cfg = useQuery({
    queryKey: [...scope, 'policies', props.group.version],
    queryFn: ({ signal }) => read<Settings>(`${base}/quality/config`, signal),
    retry: false,
    refetchInterval: 60000,
    refetchIntervalInBackground: false,
  })
  const models = cfg.data?.models ?? []
  const name =
    props.model && models.includes(props.model)
      ? props.model
      : (models[0] ?? '')
  const dir = useQuery({
    queryKey: [...scope, 'directory', props.group.version],
    queryFn: ({ signal }) =>
      read<Directory>(`${base}/quality/mappings`, signal),
    enabled: props.sensitive && (!props.tab || props.tab === 'monitor'),
    retry: false,
    refetchInterval: 60000,
    refetchIntervalInBackground: false,
  })
  const [period, setPeriod] = useState('24h')
  const showReport = !props.tab || props.tab === 'records'
  const summary = useQuery({
    queryKey: [...scope, 'live', name, props.group.version, period],
    queryFn: ({ signal }) =>
      read<Summary>(
        `${base}/summary?window=${period}&model=${encodeURIComponent(name)}`,
        signal
      ),
    enabled: !!name && showReport,
    refetchInterval: (q) => (q.state.error ? false : 30000),
    meta: { errorToast: false },
    refetchIntervalInBackground: false,
    retry: false,
  })
  function update() {
    props.reload()
    void query.invalidateQueries({
      queryKey: scope,
      predicate: (q) =>
        q.queryKey[4] !== 'preview' && q.queryKey[4] !== 'group-desk',
    })
  }
  const titles = {
    R: t('Rapid group'),
    F: t('Flagship group'),
    K: t('Official K group'),
  }
  const labels: Record<Tab | 'accounts', string> = {
    accounts: t('Group accounts'),
    allocation: t('Algorithm and weights'),
    inputs: t('Cost and intelligence'),
    monitor: t('Live intelligence'),
    quality: t('Intelligence replay and tuning'),
    replay: t('Dispatch replay'),
    records: t('Operations and requests'),
  }
  const published = props.group.published_plans?.[name]
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const times = (dir.isEnabled ? (dir.data?.streams ?? []) : [])
      .flatMap((s) => [s.latest.valid_until, s.latest.rate_valid_until])
      .map((s) => Date.parse(s ?? ''))
    for (const p of Object.values(props.group.published_plans ?? {})) {
      times.push(p.valid_until * 1000)
      for (const lane of p.lanes ?? []) {
        if (p === published && lane.cost_until) {
          times.push(lane.cost_until * 1000)
        }
        if (lane.sub_cache) times.push(lane.sub_cache.valid_until * 1000)
      }
    }
    const upcoming = times.filter((n) => Number.isFinite(n) && n > now)
    if (!upcoming.length) return
    const tick = () => setNow(Date.now())
    const timer = window.setTimeout(
      tick,
      Math.max(0, Math.min(60000, Math.min(...upcoming) - Date.now()))
    )
    document.addEventListener('visibilitychange', tick)
    return () => {
      window.clearTimeout(timer)
      document.removeEventListener('visibilitychange', tick)
    }
  }, [dir.data, dir.isEnabled, now, published, props.group.published_plans])
  const report =
    showReport &&
    !summary.isError &&
    summary.data?.version === props.group.version &&
    summary.data.stats.window === period
      ? summary.data
      : undefined
  const inconsistent =
    (cfg.data && cfg.data.version !== props.group.version) ||
    (published && published.config_version !== props.group.routing_version) ||
    (dir.isEnabled && dir.data && dir.data.version !== props.group.version)
  const failed =
    props.unavailable || cfg.isError || (dir.isEnabled && dir.isError)
  const expired = !!published && published.valid_until * 1000 <= now
  const plan = !inconsistent && !failed && !expired ? published : undefined
  // An unsupported model has no lane. Show just the verified account
  // aggregate from this group's other current plans, never their eligibility,
  // share, model-specific history or effective cache source.
  const accountRefs = new Map<
    number,
    Pick<Weight, 'credential_revision' | 'sub_cache'>
  >()
  if (plan && !props.tab) {
    for (const p of Object.values(props.group.published_plans ?? {})) {
      if (
        p.config_version !== plan.config_version ||
        p.valid_until * 1000 <= now
      ) {
        continue
      }
      for (const l of p.lanes ?? []) {
        if (l.sub_cache?.model_count && l.sub_cache.valid_until * 1000 > now) {
          accountRefs.set(l.channel_id, {
            credential_revision: l.credential_revision,
            sub_cache: l.sub_cache,
          })
        }
      }
    }
  }
  const rateScale =
    plan?.pricing_basis === 'sub_rate_5' ? plan.score_scale_micros : undefined
  const rows: Row[] = props.group.catalog.map((entry) => {
    const lane = plan?.lanes.find(
      (l) =>
        l.channel_id === entry.channel_id &&
        l.credential_revision === entry.credential_revision &&
        l.actual_model === (entry.mapping?.[name] || name)
    ) as Weight | undefined
    const previous = dir.data?.links?.find(
      (l) =>
        !l.until_ms && l.model === name && l.channel_id === entry.channel_id
    )
    const active =
      previous?.generation === props.group.binding?.generation &&
      previous?.credential_revision === entry.credential_revision &&
      previous?.actual_model === (entry.mapping?.[name] || name)
    const stream =
      active && previous
        ? dir.data?.streams.find(
            (s) =>
              s.channel_id === previous.remote_channel_id &&
              s.actual_model === previous.actual_model &&
              s.credential_revision === previous.remote_revision
          )
        : undefined
    const remote =
      stream && previous
        ? {
            ...stream,
            latest: boundReading(
              stream.latest,
              previous.from_ms,
              Math.max(now, dir.data?.synced_ms ?? 0),
              previous.quality_only
                ? {
                    channel: entry.channel_id,
                    lane,
                    scale: rateScale,
                  }
                : undefined
            ),
          }
        : undefined
    const reference =
      !lane && !entry.models.includes(name)
        ? accountRefs.get(entry.channel_id)
        : undefined
    return {
      entry,
      accountReference:
        reference && reference.credential_revision === entry.credential_revision
          ? reference.sub_cache
          : undefined,
      unsupported: !entry.models.includes(name),
      lane:
        lane?.sub_cache && lane.sub_cache.valid_until * 1000 <= now
          ? { ...lane, sub_cache: undefined, sub_cache_status: undefined }
          : lane,
      remote,
      previous,
      link: remote ? previous : undefined,
      volume:
        !failed && !inconsistent
          ? report?.stats.measurements?.[entry.channel_id]
          : undefined,
    }
  })
  const status = plan ? props.group.effective_modes[name] : undefined
  const ready = !!cfg.data && !!name && !inconsistent && !failed
  return (
    <SectionPageLayout stackActionsOnMobile>
      <SectionPageLayout.Title>
        <span className='flex flex-wrap items-center gap-2'>
          <span className='grid size-9 shrink-0 place-items-center rounded-xl bg-teal-700 text-lg font-bold text-white dark:bg-teal-300 dark:text-teal-950'>
            {props.id}
          </span>
          <span className='text-xl'>{titles[props.id]}</span>
          <span className='text-muted-foreground min-w-0 truncate text-sm font-normal'>
            {props.group.binding?.hc_group}
          </span>
        </span>
      </SectionPageLayout.Title>
      <SectionPageLayout.Actions>
        <nav
          aria-label={t('Scheduling workbench')}
          className='bg-muted inline-flex gap-1 rounded-xl p-1'
        >
          {poolIds.map((id) => (
            <Button
              key={id}
              variant='ghost'
              aria-current={id === props.id ? 'page' : undefined}
              title={titles[id]}
              className='aria-[current=page]:bg-card min-w-9 rounded-lg font-bold aria-[current=page]:text-teal-700 aria-[current=page]:shadow-sm dark:aria-[current=page]:text-teal-300'
              size='sm'
              render={
                <Link
                  to='/pools/$pool'
                  params={{ pool: id }}
                  search={{ tab: props.tab, model: name }}
                />
              }
            >
              {id}
            </Button>
          ))}
        </nav>
        {props.sensitive && openInventory && (
          <Button variant='outline' size='sm' onClick={openInventory}>
            <Inbox aria-hidden /> {t('Account inbox')}
          </Button>
        )}
        <Button variant='outline' size='sm' onClick={update}>
          <RefreshCw aria-hidden /> {t('Refresh')}
        </Button>
        <Button
          size='sm'
          variant='outline'
          render={
            <Link
              to='/scheduler'
              search={{
                view: 'pools',
                pool: props.id,
                model: name,
                tab: 'overview',
              }}
            />
          }
        >
          {t('Open scheduling pool')} <ArrowUpRight aria-hidden />
        </Button>
      </SectionPageLayout.Actions>
      <SectionPageLayout.Content>
        <div className='mx-auto flex w-full max-w-[1700px] min-w-0 flex-col gap-4 pb-8 [--primary-foreground:white] [--primary:var(--color-teal-700)] [--radius:0.625rem] dark:[--primary-foreground:var(--color-teal-950)] dark:[--primary:var(--color-teal-300)]'>
          <div className='bg-card @container min-w-0 rounded-2xl border shadow-xs'>
            <div className='flex flex-wrap items-center gap-x-4 gap-y-2 px-3 py-3 text-xs sm:px-4'>
              <div className='flex min-w-0 basis-full items-center gap-2 @lg:basis-auto'>
                <Boxes
                  className='size-4 shrink-0 text-teal-700 dark:text-teal-300'
                  aria-hidden
                />
                <div className='min-w-0 flex-1 @lg:max-w-72 @lg:min-w-44'>
                  <Pick
                    compact
                    label={t('Request model')}
                    value={name}
                    items={models.map((value) => ({ value, label: value }))}
                    onChange={(model) => navigate(props.tab, model)}
                  />
                </div>
              </div>
              {expired && !failed && (
                <span className='text-destructive' role='status'>
                  {t('Plan expired. Fixed keys require a valid active plan.')}
                </span>
              )}
              {plan && (
                <>
                  <div className='flex items-center gap-2'>
                    <Badge
                      variant='secondary'
                      className={cn(
                        'gap-1.5',
                        status === 'active' &&
                          'bg-teal-600/10 text-teal-800 dark:text-teal-300'
                      )}
                    >
                      <span
                        className='size-1.5 rounded-full bg-current'
                        aria-hidden
                      />
                      {word(status)}
                    </Badge>
                    <span>{word(plan.status)}</span>
                  </div>
                  <span className='inline-flex items-center gap-1.5'>
                    <ShieldCheck
                      className='size-4 text-teal-700 dark:text-teal-300'
                      aria-hidden
                    />
                    {t('Short-term protection')}{' '}
                    {plan.short_quality_applied ? '✓' : '—'}
                  </span>
                  <span className='text-muted-foreground inline-flex flex-wrap items-center gap-x-1.5 tabular-nums @max-lg:order-2'>
                    <Clock3 className='size-3.5' aria-hidden />
                    {t('Published plans')} {plan.plan_id.slice(0, 8)} ·{' '}
                    {t('Valid until')} {clock(plan.valid_until)}
                  </span>
                </>
              )}
              <div className='text-muted-foreground flex flex-wrap items-center gap-2 tabular-nums @max-lg:order-3 @3xl:ms-auto'>
                <span className='inline-flex items-center gap-1'>
                  <Layers3 aria-hidden className='size-3.5' /> v
                  {props.group.version}
                </span>
                {[
                  { label: t('Leader'), available: props.group.leader },
                  { label: t('Ledger'), available: props.group.ledger_ready },
                ].map(({ label, available }) => (
                  <span className='inline-flex items-center gap-1' key={label}>
                    {available ? (
                      <CheckCircle2
                        aria-hidden
                        className='size-3.5 text-teal-700 dark:text-teal-300'
                      />
                    ) : (
                      '—'
                    )}
                    {label}
                    {available && (
                      <span className='sr-only'> · {t('Ready')}</span>
                    )}
                  </span>
                ))}
              </div>
            </div>
            <Tabs
              value={props.tab ?? 'accounts'}
              onValueChange={(v) =>
                navigate(v === 'accounts' ? undefined : (v as Tab), name)
              }
            >
              <TabsList
                aria-label={t('Scheduling views')}
                className='bg-muted/35 grid w-full grid-cols-2 gap-1 rounded-none rounded-b-2xl border-t p-1.5 group-data-horizontal/tabs:h-auto @xs:grid-cols-3 @lg:flex @lg:flex-wrap'
              >
                {(Object.keys(labels) as (keyof typeof labels)[])
                  .filter((v) => props.sensitive || v !== 'inputs')
                  .map((v) => {
                    const Icon = tabIcons[v]
                    return (
                      <TabsTrigger
                        key={v}
                        value={v}
                        className='text-muted-foreground hover:bg-muted h-auto min-h-9 min-w-0 flex-auto gap-1 rounded-xl px-1 py-1.5 text-xs wrap-anywhere whitespace-normal transition-colors data-active:bg-teal-700 data-active:text-white @max-lg:last:odd:col-span-full @lg:px-3 @lg:text-sm dark:data-active:bg-teal-300 dark:data-active:text-teal-950'
                      >
                        <Icon className='@xs:@max-lg:hidden' aria-hidden />
                        {labels[v]}
                      </TabsTrigger>
                    )
                  })}
              </TabsList>
            </Tabs>
          </div>
          {props.sensitive && (!props.tab || props.tab === 'inputs') && (
            <SubCacheSync userId={props.userId} id={props.id} />
          )}
          {cfg.isPending && (
            <LoadingState message={t('Loading scheduler...')} />
          )}
          {showReport && name && (
            <div className='flex flex-wrap items-center gap-3 text-xs'>
              <span className='text-muted-foreground inline-flex items-center gap-1.5'>
                <Clock3 className='size-3.5' aria-hidden />
                {t('Statistics period')}
              </span>
              <Pick
                compact
                label={t('Statistics period')}
                value={period}
                items={[
                  { value: '60m', label: t('Last hour') },
                  { value: '24h', label: t('Last 24 hours') },
                ]}
                onChange={setPeriod}
              />
              {report && (
                <span className='text-muted-foreground'>
                  {t('Last updated')} {clock(report.stats.until)} ·{' '}
                  {t('Beijing time')}
                </span>
              )}
              {report?.complete === false && (
                <span
                  className='text-amber-800 dark:text-amber-300'
                  role='status'
                >
                  {t(
                    'Some requests are still being recorded. Totals are provisional.'
                  )}
                </span>
              )}
              {summary.isPending && <LoadingState inline />}
              {(summary.isError || (!report && !summary.isPending)) && (
                <>
                  <span className='text-destructive' role='alert'>
                    {summary.isError
                      ? getServerErrorMessage(summary.error)
                      : t('Refresh to load the latest statistics.')}
                  </span>
                  <Button
                    variant='outline'
                    size='sm'
                    disabled={summary.isFetching}
                    onClick={() => void summary.refetch()}
                  >
                    {t('Retry')}
                  </Button>
                </>
              )}
            </div>
          )}
          {dir.isEnabled && dir.data?.fresh === false && (
            <span
              className='text-xs text-amber-800 dark:text-amber-300'
              role='status'
            >
              {t('Monitoring is delayed. Last snapshot')}{' '}
              {clock(dir.data.synced_ms / 1000)} · {t('Beijing time')}
            </span>
          )}
          {(failed || inconsistent) && (
            <ErrorState
              title={
                inconsistent
                  ? t(
                      'The plan and configuration versions differ. Refresh to load a consistent view.'
                    )
                  : t('Failed to load scheduler')
              }
              onRetry={update}
            />
          )}
          {ready && cfg.data && (
            <Suspense fallback={<LoadingState inline />}>
              <Content
                key={props.id + name}
                now={now}
                {...props}
                trial={
                  trial?.model === name && trial.version === cfg.data.version
                    ? trial
                    : undefined
                }
                navigateTab={navigate}
                linkedPlan={
                  link?.model === name && props.tab === link.target
                    ? link.plan
                    : undefined
                }
                followPlan={(target, plan, channel) => {
                  follow({ model: name, target, plan })
                  setProbe(undefined)
                  props.navigateTab(target, name, channel)
                }}
                probe={probe?.model === name ? probe.id : undefined}
                study={(value) => {
                  follow(undefined)
                  setTrial(value)
                  setProbe(undefined)
                  props.navigateTab('quality', value.model)
                }}
                adjust={(value) => {
                  follow(undefined)
                  setTrial(value)
                  props.navigateTab('allocation', value.model)
                }}
                locate={(model, value) => {
                  follow(undefined)
                  setProbe({ model, id: value })
                  props.navigateTab('quality', model)
                }}
                cfg={cfg.data}
                name={name}
                rows={rows}
                summary={report}
                published={plan}
                directory={dir.data}
                update={update}
              />
            </Suspense>
          )}
        </div>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
