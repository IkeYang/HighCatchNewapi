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
import { useMutation, useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import {
  ArrowUpRight,
  ChartSpline,
  ChartPie,
  SlidersHorizontal,
  CircleAlert,
  CloudDownload,
  Database,
  LoaderCircle,
  Play,
  Users,
} from 'lucide-react'
import { lazy, Suspense } from 'react'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { SectionPageLayout } from '@/components/layout'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { useStatus } from '@/hooks/use-status'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  hasPermission,
} from '@/lib/admin-permissions'
import { getServerErrorSources } from '@/lib/server-error-message'
import { Route } from '@/routes/_authenticated/pools/$pool'
import { useAuthStore } from '@/stores/auth-store'

import { preview, read } from '../pools/api'
import { usePoolText } from '../pools/labels'
import { poolIds, type Pool, type PoolId } from '../pools/types'
import { Accounts } from './Accounts'
import { AllocationDesk } from './AllocationDesk'
import { InputDesk } from './InputDesk'
import { ReplayPanel } from './ReplayPanel'
import { selectable, type SourceSnapshot } from './types'

const GatewayDesk = lazy(() => import('../gateway'))
const QualityDesk = lazy(() => import('../quality/QualityDesk'))

export function SourceGroup() {
  const { status } = useStatus()
  const { pool } = Route.useParams()
  const { tab, model, channel } = Route.useSearch()
  const navigate = Route.useNavigate()
  const id = poolIds.find((item) => item === pool)
  const user = useAuthStore((state) => state.auth.user)
  if (!id || !user) return null
  return (
    <GroupDesk
      lab={status?.quality_lab}
      key={`${id}-${user.id}`}
      id={id}
      userId={user.id}
      tab={tab}
      model={model}
      channel={channel}
      navigateTab={(next, selected, focus) =>
        void navigate({
          search: { tab: next, model: selected, channel: focus },
          replace: true,
        })
      }
      sensitive={hasPermission(
        user,
        ADMIN_PERMISSION_RESOURCES.CHANNEL,
        ADMIN_PERMISSION_ACTIONS.SENSITIVE_WRITE
      )}
    />
  )
}

export function GroupDesk(props: {
  lab?: boolean
  id: PoolId
  userId: number
  tab?: 'inputs' | 'replay' | 'allocation' | 'quality' | 'monitor' | 'records'
  model?: string
  channel?: number
  navigateTab: (
    next?:
      | 'inputs'
      | 'replay'
      | 'allocation'
      | 'quality'
      | 'monitor'
      | 'records',
    model?: string,
    channel?: number
  ) => void
  sensitive: boolean
}) {
  const { t } = useTranslation()
  const { number, clock, word } = usePoolText()
  const names = {
    R: t('Rapid group'),
    F: t('Flagship group'),
    K: t('Official K group'),
  }
  const tab =
    props.sensitive || props.tab === 'allocation' || props.tab === 'quality'
      ? (props.tab ?? 'accounts')
      : 'accounts'
  const path = `/pools/${props.id}`
  const detail = useQuery({
    queryKey: ['scheduler', props.userId, 'v7', props.id, 'group-desk'],
    queryFn: ({ signal }) => read<Pool>(path, signal),
    refetchInterval: (query) => {
      if (props.lab) return false
      if (tab === 'inputs' || tab === 'allocation') return 15000
      return query.state.data?.fixed_gateway ? 30000 : false
    },
    refetchIntervalInBackground: false,
    retry: false,
    meta: { errorToast: false },
  })
  const source = useMutation({
    mutationFn: (model: string) =>
      preview<SourceSnapshot>(`${path}/source/preview`, { model }),
    retry: false,
    meta: { errorToast: false },
    gcTime: 0,
  })
  const group = detail.data
  const current =
    props.sensitive &&
    source.data?.pool_id === props.id &&
    source.data.version === group?.version
      ? source.data
      : undefined
  const canFetch = Boolean(
    props.sensitive &&
    group?.binding &&
    group.token_valid &&
    !source.isPending &&
    !detail.isError
  )
  if (props.lab) {
    if (detail.isPending) {
      return <LoadingState message={t('Loading scheduler...')} />
    }
    if (!group) {
      return (
        <ErrorState
          title={t('Failed to load scheduler')}
          onRetry={() => void detail.refetch()}
        />
      )
    }
    return (
      <Suspense fallback={<LoadingState message={t('Loading scheduler...')} />}>
        <QualityDesk
          lab
          pool={group}
          userId={props.userId}
          initialModel={props.model}
          channel={props.channel}
          disabled={!props.sensitive || detail.isError}
        />
      </Suspense>
    )
  }
  if (group?.fixed_gateway) {
    return (
      <Suspense fallback={<LoadingState message={t('Loading scheduler...')} />}>
        <GatewayDesk
          {...props}
          group={group}
          unavailable={detail.isError}
          reload={() => void detail.refetch()}
        />
      </Suspense>
    )
  }
  const entries = group?.catalog ?? []
  const pending = current?.accounts.filter(selectable).length
  const liveModels = Object.values(group?.effective_modes ?? {}).filter(
    (m) => m !== 'off'
  ).length
  const namesByUse = Object.keys(group?.models ?? {}).sort(
    (a, b) =>
      entries.filter((e) => e.models.includes(b)).length -
      entries.filter((e) => e.models.includes(a)).length
  )
  const preferred =
    current?.replay?.model ??
    (namesByUse.includes('gpt-6-astra') ? 'gpt-6-astra' : namesByUse[0])
  const title = names[props.id]
  const busy = getServerErrorSources(source.error).some(
    (x) => x.code === 'source_busy'
  )
  function pull(model = '', openAccounts = false) {
    if (!canFetch) return
    source.mutate(model, {
      onSuccess: () => {
        if (openAccounts) props.navigateTab(undefined)
      },
    })
  }
  const metrics = [
    [t('Connected accounts'), number(entries.length)],
    [
      t('Enabled channels'),
      number(entries.filter((entry) => entry.enabled).length),
    ],
    [t('Text model policies'), number(namesByUse.length)],
    [t('Available to import'), pending === undefined ? '—' : number(pending)],
  ]
  return (
    <SectionPageLayout stackActionsOnMobile>
      <SectionPageLayout.Title>
        <span className='inline-flex items-center gap-2'>
          <Badge variant='secondary'>{props.id}</Badge>
          {title}
        </span>
      </SectionPageLayout.Title>
      <SectionPageLayout.Actions>
        <Button
          size='sm'
          variant='outline'
          render={
            <Link
              to='/scheduler'
              search={{
                view: 'pools',
                pool: props.id,
                model: preferred,
                tab: 'overview',
              }}
            />
          }
        >
          {t('Open scheduling pool')} <ArrowUpRight aria-hidden='true' />
        </Button>
        {tab !== 'allocation' && (
          <Button
            size='sm'
            variant='outline'
            onClick={() => props.navigateTab('allocation', preferred)}
          >
            <ChartPie />
            {t('Allocation and strategy')}
          </Button>
        )}
        {props.sensitive && tab !== 'allocation' && tab !== 'quality' && (
          <Button size='sm' disabled={!canFetch} onClick={() => pull('', true)}>
            {source.isPending ? (
              <LoaderCircle className='animate-spin' aria-hidden='true' />
            ) : (
              <CloudDownload aria-hidden='true' />
            )}
            {t('Fetch new accounts from SUB')}
          </Button>
        )}
      </SectionPageLayout.Actions>
      <SectionPageLayout.Content>
        <div className='mx-auto flex w-full max-w-[1500px] flex-col gap-4 pb-4'>
          {detail.isPending && (
            <LoadingState message={t('Loading scheduler...')} />
          )}
          {detail.isError && (
            <ErrorState
              title={t('Failed to load scheduler')}
              onRetry={() => void detail.refetch()}
            />
          )}
          {group && (
            <>
              {tab !== 'allocation' && tab !== 'quality' && (
                <section className='bg-card overflow-hidden rounded-xl border'>
                  <div className='flex flex-wrap items-center gap-x-3 gap-y-2 border-b px-4 py-3 text-xs sm:px-5'>
                    <span className='flex items-center gap-1.5 font-medium'>
                      <Database
                        className='text-muted-foreground size-4'
                        aria-hidden='true'
                      />
                      SUB #{group.binding?.sub_group_id ?? '—'} ·{' '}
                      {group.binding?.hc_group ?? t('Not configured')}
                    </span>
                    <Badge variant={group.token_valid ? 'outline' : 'warning'}>
                      {group.token_valid
                        ? t('Token bound')
                        : t('Token missing')}
                    </Badge>
                    <Badge variant='secondary'>
                      V7 · {liveModels ? t('Active') : word('off')}
                    </Badge>
                    <span className='text-muted-foreground sm:ml-auto'>
                      {current
                        ? `${t('Snapshot')} · ${clock(current.as_of)} UTC+8`
                        : t('Normal accounts only · SUB priority ≤ 5')}
                    </span>
                  </div>
                  <dl className='grid grid-cols-2 gap-y-4 py-4 sm:grid-cols-4 sm:py-5'>
                    {metrics.map(([label, value]) => (
                      <div
                        key={label}
                        className='border-border border-l px-4 first:border-0 max-sm:odd:border-0 sm:px-6'
                      >
                        <dt className='text-muted-foreground text-xs'>
                          {label}
                        </dt>
                        <dd className='mt-1 text-2xl font-semibold tracking-tight tabular-nums'>
                          {value}
                        </dd>
                      </div>
                    ))}
                  </dl>
                </section>
              )}
              {source.isError && (
                <Alert variant='destructive'>
                  <CircleAlert />
                  <AlertDescription>
                    {busy
                      ? t('The source is busy. Try again later.')
                      : t(
                          'SUB could not be read. Existing channels are unchanged.'
                        )}
                  </AlertDescription>
                </Alert>
              )}
              {source.isPending && (
                <div
                  role='status'
                  className='text-muted-foreground flex items-center gap-2 text-sm'
                >
                  <LoaderCircle
                    className='size-4 animate-spin'
                    aria-hidden='true'
                  />
                  {t('Reading SUB and simulating locally…')}
                </div>
              )}
              <Tabs
                value={
                  tab === 'inputs' && !group.operations_enabled
                    ? 'accounts'
                    : tab
                }
                onValueChange={(v) => {
                  props.navigateTab(
                    v === 'inputs' ||
                      v === 'replay' ||
                      v === 'allocation' ||
                      v === 'quality'
                      ? v
                      : undefined
                  )
                  if (v === 'replay' && !current) pull()
                }}
                className='min-w-0 gap-3'
              >
                <TabsList
                  aria-label={title}
                  className='max-w-full flex-wrap group-data-horizontal/tabs:h-auto'
                >
                  <TabsTrigger value='accounts'>
                    <Users aria-hidden='true' />
                    {t('Group accounts')}
                  </TabsTrigger>
                  <TabsTrigger value='allocation'>
                    <ChartPie aria-hidden='true' />
                    {t('Allocation and strategy')}
                  </TabsTrigger>
                  {props.sensitive && group.operations_enabled && (
                    <TabsTrigger value='inputs'>
                      <SlidersHorizontal aria-hidden='true' />
                      {t('Cost and intelligence')}
                    </TabsTrigger>
                  )}
                  <TabsTrigger value='quality'>
                    <ChartSpline aria-hidden='true' />
                    {t('Intelligence history and tuning')}
                  </TabsTrigger>
                  {props.sensitive && (
                    <TabsTrigger value='replay'>
                      <Play aria-hidden='true' />
                      {t('Scheduling replay')}
                    </TabsTrigger>
                  )}
                </TabsList>
                {tab === 'quality' && (
                  <TabsContent value='quality' className='min-w-0'>
                    <Suspense
                      fallback={
                        <LoadingState message={t('Loading scheduler...')} />
                      }
                    >
                      <QualityDesk
                        pool={group}
                        userId={props.userId}
                        initialModel={props.model ?? preferred}
                        channel={props.channel}
                        disabled={!props.sensitive || detail.isError}
                      />
                    </Suspense>
                  </TabsContent>
                )}
                <TabsContent value='allocation'>
                  {tab === 'allocation' && (
                    <AllocationDesk
                      pool={group}
                      model={props.model ?? preferred ?? ''}
                      userId={props.userId}
                      sensitive={props.sensitive && !detail.isError}
                      onModel={(name) => props.navigateTab('allocation', name)}
                      onQuality={(name) => props.navigateTab('quality', name)}
                      refresh={() => void detail.refetch()}
                    />
                  )}
                </TabsContent>
                <TabsContent value='accounts'>
                  <Accounts
                    key={current?.digest ?? 'local'}
                    group={group}
                    data={current}
                    disabled={source.isPending || detail.isError}
                    onQuality={(entry) =>
                      props.navigateTab(
                        'quality',
                        entry.models.find((model) =>
                          namesByUse.includes(model)
                        ),
                        entry.channel_id
                      )
                    }
                    afterImport={() => {
                      source.reset()
                      void detail.refetch()
                    }}
                    refreshSource={() => pull()}
                  />
                </TabsContent>
                {props.sensitive && group.operations_enabled && (
                  <TabsContent value='inputs'>
                    <InputDesk
                      id={props.id}
                      userId={props.userId}
                      version={group.version}
                      onStatus={() => {
                        void detail.refetch()
                      }}
                    />
                  </TabsContent>
                )}
                {props.sensitive && (
                  <TabsContent value='replay'>
                    <ReplayPanel
                      snapshot={current}
                      disabled={!canFetch}
                      onModel={pull}
                    />
                  </TabsContent>
                )}
              </Tabs>
            </>
          )}
        </div>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
