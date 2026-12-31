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
import { Link, useNavigate } from '@tanstack/react-router'
import {
  CircleStop,
  ChartPie,
  Crown,
  Gauge,
  ShieldCheck,
  SlidersHorizontal,
} from 'lucide-react'
import { lazy, Suspense, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Route } from '@/routes/_authenticated/scheduler'

import { usePoolQuery } from './api'
import { ConfirmChange } from './ConfirmChange'
import { Pick, State } from './Fields'
import { usePoolText } from './labels'
import { Overview } from './Overview'
import {
  poolIds,
  tabs,
  type Action,
  type Desk,
  type Pool,
  type Panel,
  type RouteState,
  type Summary,
} from './types'

const Strategy = lazy(() => import('./Strategy'))
const Simulator = lazy(() => import('./Simulator'))
const Recovery = lazy(() => import('./Recovery'))
const History = lazy(() => import('./History'))
const Integrations = lazy(() => import('./Integrations'))
const icons = { R: Gauge, F: ShieldCheck, K: Crown }

export default function PoolWorkbench(props: Omit<Desk, 'route' | 'change'>) {
  const search = Route.useSearch()
  const navigate = useNavigate()
  const { t } = useTranslation()
  const pool = poolIds.find((id) => id === (search.pool ?? 'R'))
  const tab = tabs.find((id) => id === (search.tab ?? 'overview'))
  if (!pool || !tab || search.model === 'invalid') {
    return (
      <ErrorState
        title={t('Invalid pool or view')}
        onRetry={() =>
          void navigate({
            to: '/scheduler',
            search: { view: 'pools', pool: 'R' },
          })
        }
      />
    )
  }
  const route: RouteState = { pool, tab, model: search.model }
  const go = (next: Partial<RouteState>) =>
    void navigate({
      to: '/scheduler',
      search: { view: 'pools', ...route, ...next },
    })
  return <PoolPage {...props} route={route} change={go} />
}

export function PoolPage(props: Desk) {
  const { t } = useTranslation()
  const { pools, names, word, clock, pct } = usePoolText()
  const id = props.route.pool
  const list = usePoolQuery<Pool[]>(props, '/pools')
  const detail = usePoolQuery<Pool>(props, `/pools/${id}`)
  const [window, setWindow] = useState('60m')
  const [action, setAction] = useState<Action>()
  const data = detail.data
  const models = data?.fixed_gateway
    ? (data.gateway_models ?? [])
    : [
        ...new Set([
          ...(data?.catalog ?? []).flatMap((e) => e.models),
          ...Object.keys(data?.models ?? {}),
        ]),
      ].sort()
  const initial = data?.fixed_gateway
    ? models[0]
    : Object.keys(data?.models ?? {})[0]
  const requested = props.route.model
  const outsideScope = Boolean(
    data?.fixed_gateway && requested && !models.includes(requested)
  )
  const model = outsideScope ? '' : (requested ?? initial ?? models[0] ?? '')
  const entries = (data?.catalog ?? []).filter((e) => e.models.includes(model))
  const missing = outsideScope || Boolean(data && model && entries.length === 0)
  const stats = usePoolQuery<Summary>(
    props,
    `/pools/${id}/summary?model=${encodeURIComponent(model)}&window=${window}`,
    Boolean(data?.binding && model && !missing),
    data?.version,
    window === '60m'
  )
  const modelSettings = data?.models[model]
  const summary = stats.data
  const plan = summary?.plan
  const refreshFailed = detail.isError || stats.isError || list.isError
  const panel = data
    ? {
        ...props,
        pool: data,
        pools: list.data ?? [],
        model,
        entries,
        modelSettings,
        summary,
        confirm: setAction,
        canOperate: props.canOperate && !refreshFailed,
        sensitive: props.sensitive && !refreshFailed,
      }
    : undefined
  const current = data?.effective_modes[model] ?? 'off'
  const active =
    modelSettings?.mode === 'active' || modelSettings?.mode === 'shadow'
  const stop = () =>
    setAction({
      sensitive: true,
      danger: true,
      title: t('Stop new selection'),
      detail: [
        pools[id],
        model,
        data?.fixed_gateway
          ? t(
              'Fixed keys will stop routing this model. They cannot fall back to native routing.'
            )
          : t(
              'Return to the original scheduler. Keep identity checks, drains and history.'
            ),
      ].join(' · '),
      url: `/pools/${id}/mode`,
      body: { base_version: data?.version, model, mode: 'off', rollout_bp: 0 },
    })
  return (
    <div className='flex min-w-0 flex-col gap-4'>
      <Tabs
        value={id}
        onValueChange={(value) => {
          const pool = poolIds.find((v) => v === value)
          if (pool && pool !== id) {
            setAction(undefined)
            setWindow('60m')
            props.change({ pool, model: undefined, tab: 'overview' })
          }
        }}
        className='min-w-0'
      >
        <TabsList
          aria-label={t('Routing pools')}
          className='bg-muted/70 grid w-full grid-cols-3 gap-1 rounded-xl p-1 group-data-horizontal/tabs:h-auto'
        >
          {poolIds.map((key) => {
            const Icon = icons[key]
            const entry = list.data?.find((e) => e.pool_id === key)
            return (
              <TabsTrigger
                key={key}
                value={key}
                className='flex min-h-12 min-w-0 items-center justify-start gap-2 rounded-lg px-2 py-2 sm:min-h-14 sm:px-4'
              >
                <Icon aria-hidden='true' className='hidden sm:block' />
                <span className='flex min-w-0 flex-col items-start gap-0.5'>
                  <span className='max-w-full truncate text-xs font-semibold sm:text-sm'>
                    {pools[key]}
                  </span>
                  <span className='text-muted-foreground max-w-full truncate text-[11px] font-normal'>
                    {key} · {entry?.binding?.hc_group ?? t('Not configured')}
                  </span>
                </span>
              </TabsTrigger>
            )
          })}
        </TabsList>
        <TabsContent key={id} value={id} className='min-w-0'>
          {!data && detail.isPending && (
            <LoadingState message={t('Loading scheduler...')} />
          )}
          {refreshFailed && (
            <ErrorState
              title={t('Failed to load scheduler')}
              onRetry={() => {
                void detail.refetch()
                void list.refetch()
                if (model) void stats.refetch()
              }}
            />
          )}
          {data && panel && (
            <div className='flex min-w-0 flex-col gap-3'>
              <header className='bg-background sticky top-0 z-10 flex min-w-0 flex-wrap items-center justify-between gap-3 border-b py-3'>
                <div className='flex min-w-0 flex-wrap items-center gap-3'>
                  {models.length > 0 && (
                    <div className='max-w-full min-w-40'>
                      <Pick
                        label={t('Model')}
                        compact
                        value={model}
                        items={models.map((v) => ({ label: v, value: v }))}
                        onChange={(v) => props.change({ model: v })}
                      />
                    </div>
                  )}
                  <div className='flex min-w-0 flex-col gap-1'>
                    <div className='flex flex-wrap items-center gap-2 text-xs font-medium'>
                      <span>
                        {t('Original scheduler')} · {word(data.engine_mode)}
                      </span>
                      <span>V7</span>
                      <State value={current} />
                      {current === 'active' && (
                        <span>
                          {pct((modelSettings?.rollout_bp ?? 0) / 100)}
                        </span>
                      )}
                    </div>
                    <span className='text-muted-foreground text-xs'>
                      {data.token_valid ? t('Token bound') : t('Token missing')}{' '}
                      ·{' '}
                      {data.last_request_at
                        ? clock(data.last_request_at)
                        : t('Waiting for traffic')}{' '}
                      · UTC+8
                    </span>
                  </div>
                </div>
                <div className='flex flex-wrap gap-2'>
                  <Button
                    size='sm'
                    variant='outline'
                    render={
                      <Link
                        to='/pools/$pool'
                        params={{ pool: id }}
                        search={{ tab: 'allocation', model }}
                      />
                    }
                  >
                    <ChartPie />
                    {t('Allocation and strategy')}
                  </Button>
                  {active && (
                    <Button
                      size='sm'
                      variant='destructive'
                      disabled={!props.sensitive}
                      onClick={stop}
                    >
                      <CircleStop aria-hidden='true' />
                      {t('Stop new selection')}
                    </Button>
                  )}
                  <Button
                    size='sm'
                    variant='outline'
                    onClick={() => props.change({ tab: 'strategy' })}
                  >
                    <SlidersHorizontal aria-hidden='true' />
                    {t('Routing policy')}
                  </Button>
                  <Button
                    size='sm'
                    onClick={() => props.change({ tab: 'simulate' })}
                  >
                    {t('Run simulation')}
                  </Button>
                </div>
              </header>
              {missing && (
                <Alert variant='destructive'>
                  <AlertDescription>
                    {requested ?? model} ·{' '}
                    {t('Model unavailable. Choose a model in this pool.')}
                  </AlertDescription>
                </Alert>
              )}
              {(!data.leader ||
                !data.ledger_ready ||
                data.global_stop ||
                (active && current === 'off')) && (
                <Alert>
                  <AlertDescription>
                    {data.fixed_gateway
                      ? t(
                          'Routing is inactive. Check evidence, enabled scope, leader and ledger.'
                        )
                      : t(
                          'New selection is inactive. Check the original engine, global stop and ledger.'
                        )}
                  </AlertDescription>
                </Alert>
              )}
              {plan && plan.valid_until <= Date.now() / 1000 && (
                <Alert variant='destructive'>
                  <AlertDescription>
                    {data.fixed_gateway
                      ? t(
                          'Plan expired. Fixed keys require a valid active plan.'
                        )
                      : t('Plan expired. Eligible backups take priority.')}
                  </AlertDescription>
                </Alert>
              )}
              <Tabs
                value={props.route.tab}
                onValueChange={(value) => {
                  const tab = tabs.find((v) => v === value)
                  if (tab) props.change({ tab })
                }}
                className='min-w-0 gap-4'
              >
                <TabsList
                  variant='line'
                  aria-label={t('Pool tools')}
                  className='flex max-w-full flex-wrap justify-start gap-x-3 gap-y-2 group-data-horizontal/tabs:h-auto'
                >
                  {tabs.map((v) => (
                    <TabsTrigger
                      key={v}
                      value={v}
                      className='min-h-8 flex-none text-xs sm:text-sm'
                    >
                      {names[v]}
                    </TabsTrigger>
                  ))}
                </TabsList>
                <TabsContent
                  value={props.route.tab}
                  key={`${id}:${model}:${props.route.tab}`}
                  className='min-w-0'
                >
                  <Suspense
                    fallback={
                      <LoadingState message={t('Loading scheduler...')} />
                    }
                  >
                    <PoolBody
                      panel={panel}
                      window={window}
                      setWindow={setWindow}
                    />
                  </Suspense>
                </TabsContent>
              </Tabs>
            </div>
          )}
        </TabsContent>
      </Tabs>
      {action && panel && (
        <ConfirmChange
          action={action}
          close={() => setAction(undefined)}
          allowed={action.sensitive ? props.sensitive : panel.canOperate}
        />
      )}
    </div>
  )
}

function PoolBody(props: {
  panel: Panel
  window: string
  setWindow: (v: string) => void
}) {
  switch (props.panel.route.tab) {
    case 'strategy':
      return <Strategy {...props.panel} />
    case 'simulate':
      return <Simulator {...props.panel} />
    case 'history':
      return <History {...props.panel} />
    case 'integrations':
      return <Integrations {...props.panel} />
    case 'recovery':
      return <Recovery {...props.panel} />
    default:
      return (
        <Overview
          {...props.panel}
          window={props.window}
          setWindow={props.setWindow}
        />
      )
  }
}
