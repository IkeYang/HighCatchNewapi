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
import { lazy, Suspense, useState, useEffect, useContext } from 'react'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { SectionPageLayout } from '@/components/layout'
import { LoadingState } from '@/components/loading-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { getServerErrorMessage } from '@/lib/server-error-message'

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

function Content(props: View) {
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
              Math.max(now, dir.data?.synced_ms ?? 0)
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
          <Badge>{props.id}</Badge>
          {titles[props.id]}
          <span className='text-muted-foreground text-sm font-normal'>
            {props.group.binding?.hc_group}
          </span>
        </span>
      </SectionPageLayout.Title>
      <SectionPageLayout.Actions>
        {poolIds.map((id) => (
          <Button
            key={id}
            variant={id === props.id ? 'default' : 'outline'}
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
        {props.sensitive && openInventory && (
          <Button variant='outline' size='sm' onClick={openInventory}>
            {t('Account inbox')}
          </Button>
        )}
        <Button variant='outline' size='sm' onClick={update}>
          {t('Refresh')}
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
          {t('Open scheduling pool')}
        </Button>
      </SectionPageLayout.Actions>
      <SectionPageLayout.Content>
        <div className='mx-auto flex w-full max-w-[1700px] min-w-0 flex-col gap-4 pb-8'>
          <div className='flex flex-wrap items-center gap-3 text-xs'>
            <Pick
              compact
              label={t('Request model')}
              value={name}
              items={models.map((value) => ({ value, label: value }))}
              onChange={(model) => navigate(props.tab, model)}
            />
            <Badge variant={status === 'active' ? 'default' : 'secondary'}>
              {status || '—'}
            </Badge>
            {expired && !failed && (
              <span className='text-destructive' role='status'>
                {t('Plan expired. Fixed keys require a valid active plan.')}
              </span>
            )}
            {plan && (
              <>
                <span>{word(plan.status)}</span>
                <span>
                  {t('Short-term protection')}{' '}
                  {plan.short_quality_applied ? '✓' : '—'}
                </span>
                <span className='text-muted-foreground'>
                  {t('Published plans')} {plan.plan_id.slice(0, 8)} ·{' '}
                  {t('Valid until')} {clock(plan.valid_until)}
                </span>
              </>
            )}
            <span className='text-muted-foreground ms-auto'>
              v{props.group.version} · {t('Leader')}{' '}
              {props.group.leader ? '✓' : '—'} · {t('Ledger')}{' '}
              {props.group.ledger_ready ? '✓' : '—'}
            </span>
          </div>
          <Tabs
            value={props.tab ?? 'accounts'}
            onValueChange={(v) =>
              navigate(v === 'accounts' ? undefined : (v as Tab), name)
            }
          >
            <TabsList className='max-w-full flex-wrap justify-start gap-1 group-data-horizontal/tabs:h-auto max-sm:w-full max-sm:rounded-xl'>
              {Object.entries(labels)
                .filter(([k]) => props.sensitive || k !== 'inputs')
                .map(([v, label]) => (
                  <TabsTrigger
                    className='h-auto min-h-8 flex-auto px-3 py-1.5 whitespace-normal max-sm:px-2 max-sm:text-xs'
                    key={v}
                    value={v}
                  >
                    {label}
                  </TabsTrigger>
                ))}
            </TabsList>
          </Tabs>
          {props.sensitive && (!props.tab || props.tab === 'inputs') && (
            <SubCacheSync userId={props.userId} id={props.id} />
          )}
          {cfg.isPending && (
            <LoadingState message={t('Loading scheduler...')} />
          )}
          {showReport && name && (
            <div className='flex flex-wrap items-center gap-3 text-xs'>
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
