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
import { zodResolver } from '@hookform/resolvers/zod'
import { useQuery } from '@tanstack/react-query'
import { Link, useBlocker } from '@tanstack/react-router'
import { Activity, FlaskConical, SlidersHorizontal } from 'lucide-react'
import { lazy, Suspense, useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
} from '@/components/ui/accordion'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { useMediaQuery } from '@/hooks/use-media-query'

import { read } from '../pools/api'
import { Pick } from '../pools/Fields'
import { poolIds, type Pool, type PoolId } from '../pools/types'
import { History } from './History'
import type { MonitorReplay } from './monitor-data'
import { PolicyEditor } from './PolicyEditor'
import { SavePolicy } from './SavePolicy'
import { policySchema, type Config, type Policy } from './types'

type Props = {
  lab?: boolean
  pool: Pool
  userId: number
  initialModel?: string
  channel?: number
  disabled: boolean
}

const Monitor = lazy(() => import('./Monitor'))

function PoolLinks(props: { id: PoolId; lab?: boolean }) {
  const { t } = useTranslation()
  const titles = {
    R: t('Rapid group'),
    F: t('Flagship group'),
    K: t('Official K group'),
  }
  return (
    <nav
      aria-label={t('Scheduling workbench')}
      className='bg-muted flex max-w-full items-center gap-1 rounded-xl border p-1'
    >
      {poolIds.map((pool) => (
        <Button
          key={pool}
          variant={pool === props.id ? 'default' : 'ghost'}
          className='flex-1 rounded-lg px-3 sm:px-4'
          aria-current={pool === props.id ? 'page' : undefined}
          render={
            <Link
              to='/pools/$pool'
              params={{ pool }}
              search={{ tab: 'quality' }}
            />
          }
        >
          <span className='font-semibold'>{pool}</span>
          {props.lab && (
            <span className='hidden text-xs sm:inline'>{titles[pool]}</span>
          )}
        </Button>
      ))}
    </nav>
  )
}

export default function QualityDesk(props: Props) {
  const { t } = useTranslation()
  return (
    <div className='min-w-0 space-y-4 [--primary-foreground:white] [--primary:var(--color-teal-700)] [--radius:0.625rem] dark:[--primary-foreground:var(--color-teal-950)] dark:[--primary:var(--color-teal-300)]'>
      {props.lab && (
        <div className='flex flex-wrap items-center justify-between gap-3'>
          <div>
            <div className='mb-1 flex items-center gap-1.5 text-xs font-semibold text-teal-800 dark:text-teal-300'>
              <FlaskConical className='size-4' aria-hidden='true' />
              HighCatch V7
            </div>
            <h1 className='text-xl font-semibold tracking-tight sm:text-2xl'>
              {t('Intelligence history and tuning')}
            </h1>
          </div>
          <PoolLinks lab id={props.pool.pool_id} />
        </div>
      )}
      <ReplayDesk {...props} />
    </div>
  )
}

function LiveMonitor(props: { userId: number; replay?: MonitorReplay }) {
  const { t } = useTranslation()
  const [expanded, setExpanded] = useState(false)
  return (
    <Accordion
      className='bg-card rounded-2xl border border-teal-600/25 px-4 shadow-xs'
      value={expanded ? ['monitor'] : []}
      onValueChange={(values) => setExpanded(values.length > 0)}
    >
      <AccordionItem value='monitor'>
        <AccordionTrigger className='items-center gap-3 py-3 font-semibold'>
          <span className='flex min-w-0 items-center gap-2'>
            <Activity
              className='size-5 shrink-0 text-teal-700 dark:text-teal-400'
              aria-hidden='true'
            />
            {t('DMIT 1 · Read-only upstream monitoring')}
          </span>
          <span className='text-muted-foreground ms-auto hidden text-xs font-normal sm:inline'>
            {t('Refreshes every minute while open')}
          </span>
        </AccordionTrigger>
        <AccordionContent>
          {expanded && (
            <Suspense fallback={<LoadingState inline />}>
              <Monitor
                userId={props.userId}
                replay={
                  props.replay
                    ? {
                        models: props.replay.models,
                        jump: (model, probe) => {
                          setExpanded(false)
                          props.replay?.jump(model, probe)
                        },
                      }
                    : undefined
                }
              />
            </Suspense>
          )}
        </AccordionContent>
      </AccordionItem>
    </Accordion>
  )
}

function ReplayDesk(props: Props) {
  const { t } = useTranslation()
  const path = `/pools/${props.pool.pool_id}/quality`
  const config = useQuery({
    queryKey: ['scheduler', props.userId, 'v7', path, 'config'],
    queryFn: ({ signal }) => read<Config>(`${path}/config`, signal),
    refetchOnWindowFocus: false,
    retry: false,
    gcTime: 0,
    meta: { errorToast: false },
  })
  if (!config.data) {
    return (
      <>
        <LiveMonitor userId={props.userId} />
        {config.isPending ? (
          <LoadingState message={t('Loading scheduler...')} />
        ) : (
          <ErrorState
            title={t('Failed to load scheduler')}
            onRetry={() => void config.refetch()}
          />
        )}
      </>
    )
  }
  return (
    <Workspace
      {...props}
      path={path}
      config={config.data}
      disabled={props.disabled || config.isError || config.isFetching}
      reload={() => void config.refetch()}
    />
  )
}

function Workspace(
  props: Props & { config: Config; path: string; reload: () => void }
) {
  const { t } = useTranslation()
  const cfg = props.config
  const id = props.pool.pool_id
  const [dataset, setDataset] = useState('dmit_v2')
  const [target, setTarget] = useState({ serial: 0, probe: '' })
  const allModels = cfg.models ?? []
  const archiveModels = allModels.filter((m) => cfg.archive?.[m])
  const liveModels = allModels.filter((m) => !cfg.archive?.[m])
  const models = dataset === 'archive' ? archiveModels : liveModels
  const [liveModel, setLiveModel] = useState('')
  const [model, setModel] = useState(
    () => models.find((m) => m === props.initialModel) ?? models[0] ?? ''
  )
  const [override, setOverride] = useState(false)
  const scope = override ? model : '*'
  const explicit = cfg.overrides?.[model]
  const saved = override && explicit ? explicit : cfg.group
  const [base, setBase] = useState(cfg.version)
  const stale = base !== cfg.version
  const form = useForm<Policy>({
    resolver: zodResolver(policySchema),
    defaultValues: saved,
    mode: 'onChange',
  })
  const policy = form.watch()
  const dirty = form.formState.isDirty
  const valid = policySchema.safeParse(policy).success
  const blocker = useBlocker({
    shouldBlockFn: () => dirty,
    enableBeforeUnload: dirty,
    withResolver: true,
  })
  const [flush, setFlush] = useState(0)
  const [focus, setFocus] = useState('')
  const [source, setSource] = useState('')
  const desktop = useMediaQuery('(min-width: 1024px)')
  const [edited, setEdited] = useState<boolean>()
  const [feedback, setFeedback] = useState('')
  const reset = (p: Policy, version = cfg.version) => {
    form.reset(p)
    setBase(version)
  }
  const load = (p: Policy) => form.reset(p, { keepDefaultValues: true })
  function chooseModel(value: string) {
    setTarget((old) => (old.probe ? { ...old, probe: '' } : old))
    setModel(value)
    setFocus('')
    if (override) reset(cfg.overrides?.[value] ?? cfg.group)
  }
  function chooseDataset(value: string) {
    setTarget((old) => (old.probe ? { ...old, probe: '' } : old))
    if (value === 'archive') {
      setLiveModel(model)
      chooseModel(archiveModels[0] ?? '')
    } else if (dataset === 'archive') {
      chooseModel(
        liveModels.includes(liveModel) ? liveModel : (liveModels[0] ?? '')
      )
    }
    setDataset(value)
  }
  const title = override
    ? t('Editing model override for {{model}}', { model })
    : t('Editing group {{id}} defaults', { id })
  return (
    <div className='min-w-0 space-y-3'>
      <LiveMonitor
        userId={props.userId}
        replay={
          cfg.lab && !stale
            ? {
                models:
                  override && dirty
                    ? liveModels.filter((m) => m === model)
                    : liveModels,
                jump: (name, probe) => {
                  if (
                    !liveModels.includes(name) ||
                    (override && dirty && name !== model)
                  ) {
                    return
                  }
                  if (name !== model) chooseModel(name)
                  setDataset('dmit_v2')
                  setTarget((old) => ({ serial: old.serial + 1, probe }))
                },
              }
            : undefined
        }
      />
      <header className='bg-card z-10 flex flex-wrap items-center gap-2 rounded-2xl border px-4 py-3 shadow-xs sm:gap-3 2xl:sticky 2xl:top-0'>
        <div className='min-w-0 basis-full space-y-1 xl:flex-1'>
          <div className='flex flex-wrap items-center gap-2 text-sm font-semibold'>
            {title} <Badge variant='secondary'>v{cfg.version}</Badge>
            <Badge variant={cfg.enabled ? 'default' : 'outline'}>
              {cfg.applied?.includes(model)
                ? t('Applied in the current plan')
                : t('Routing unchanged')}
            </Badge>
          </div>
          <div className='text-muted-foreground hidden truncate text-xs sm:block'>
            {source === 'synthetic' && (
              <Badge variant='warning'>{t('Synthetic exercise')}</Badge>
            )}
            {(source === 'estimate' || source === 'lab_estimate') && (
              <Badge variant='warning'>{t('Estimate')}</Badge>
            )}
            {t('Viewing')} · {focus || t('All accounts')} / {model || '—'}
          </div>
        </div>
        <div className='flex min-w-0 flex-auto flex-wrap items-end gap-2 xl:flex-none'>
          {!props.lab && <PoolLinks id={id} />}
          <div className='max-w-full min-w-0 flex-auto sm:max-w-xs xl:w-52'>
            <Pick
              label={t('Request model')}
              value={model}
              items={models.map((name) => ({ value: name, label: name }))}
              disabled={override && dirty}
              onChange={chooseModel}
            />
          </div>
          <Pick
            label={t('Write scope')}
            value={override ? 'model' : 'group'}
            disabled={dirty || stale || !model}
            items={[
              { value: 'group', label: t('Group policy default') },
              { value: 'model', label: t('Model override') },
            ]}
            onChange={(value) => {
              const single = value === 'model'
              setOverride(single)
              reset(single && explicit ? explicit : cfg.group)
            }}
          />
          <Badge variant='outline'>
            {explicit ? t('Model override') : t('Inherits group defaults')}
          </Badge>
          {dirty && <Badge variant='warning'>{t('Unsaved changes')}</Badge>}
        </div>
        <SavePolicy
          key={scope}
          config={cfg}
          pool={id}
          path={props.path}
          scope={scope}
          policy={policy}
          saved={saved}
          valid={valid}
          dirty={dirty}
          load={load}
          disabled={
            props.disabled ||
            stale ||
            !props.pool.leader ||
            !props.pool.binding ||
            !model
          }
          onSuccess={(version, operation, next) => {
            reset(next, version)
            setFeedback(
              operation === 'draft'
                ? t('Draft saved. The published policy is unchanged.')
                : t('Configuration saved. Check the active plan separately.')
            )
          }}
          discard={() => {
            reset(saved)
            setFeedback('')
          }}
          reload={props.reload}
        />
      </header>
      {feedback && (
        <p role='status' className='text-sm'>
          {feedback}
        </p>
      )}
      {stale && (
        <Alert variant='destructive'>
          <AlertDescription>
            {t(
              'Configuration changed or the preview expired. Reload and compare before retrying.'
            )}
            <Button
              size='sm'
              variant='outline'
              onClick={() => {
                reset(saved)
                if (dirty) load(policy)
              }}
            >
              {t('Keep edits and compare with v{{version}}', {
                version: cfg.version,
              })}
            </Button>
          </AlertDescription>
        </Alert>
      )}
      {!override && explicit && (
        <Alert>
          <AlertDescription>
            {t(
              'This model has an override. Saving group defaults will leave it unchanged. Adjusted results assume inheritance.'
            )}
          </AlertDescription>
        </Alert>
      )}
      <div className='grid min-w-0 items-start gap-4 lg:grid-cols-[296px_minmax(0,1fr)] xl:grid-cols-[338px_minmax(0,1fr)]'>
        <details
          className='bg-card min-w-0 rounded-2xl border p-4 shadow-xs lg:sticky lg:top-3 lg:max-h-[calc(100svh-2rem)] lg:overflow-y-auto 2xl:top-32 2xl:max-h-[calc(100svh-9rem)]'
          open={edited ?? desktop}
          onToggle={(e) => setEdited(e.currentTarget.open)}
        >
          <summary className='cursor-pointer text-sm font-semibold'>
            <SlidersHorizontal
              className='me-1.5 inline-block size-4'
              aria-hidden='true'
            />{' '}
            {t('Edit short-term policy')}
          </summary>
          <div className='pt-4'>
            {cfg.lab && (
              <div className='mb-4 space-y-2 border-b pb-4'>
                <p className='text-muted-foreground text-xs'>
                  {t('Compare with saved policy')}
                </p>
                <div className='flex flex-wrap gap-1.5'>
                  <Button
                    size='xs'
                    variant='outline'
                    disabled={!saved.fastOn}
                    onClick={() =>
                      load({
                        ...saved,
                        alpha: Math.min(
                          1,
                          (Math.round(saved.alpha * 100) + 15) / 100
                        ),
                        fastN: 1,
                        fastCap: Math.max(1, Math.floor(saved.fastCap / 2)),
                      })
                    }
                  >
                    {t('Faster reduction')}
                  </Button>
                  <Button
                    size='xs'
                    variant='outline'
                    disabled={!saved.stopOn || saved.stopN >= 5}
                    onClick={() => load({ ...saved, stopN: saved.stopN + 1 })}
                  >
                    {t('Delay pause')}
                  </Button>
                  <Button
                    size='xs'
                    variant='outline'
                    disabled={saved.step >= 100}
                    onClick={() =>
                      load({ ...saved, step: Math.min(100, saved.step + 20) })
                    }
                  >
                    {t('Faster recovery')}
                  </Button>
                </div>
              </div>
            )}
            <PolicyEditor
              policy={policy}
              pool={id}
              examples={cfg.defaults}
              edit={(key, value) =>
                form.setValue(key, value as Policy[typeof key], {
                  shouldDirty: true,
                  shouldValidate: true,
                })
              }
              commit={() => setFlush((n) => n + 1)}
            />
          </div>
        </details>
        <div className='min-w-0'>
          {model ? (
            <History
              key={target.serial}
              locateProbe={target.probe || undefined}
              dataset={dataset}
              lab={cfg.lab}
              pool={id}
              modelNumber={models.indexOf(model) + 1}
              hasArchive={archiveModels.length > 0}
              archiveRange={cfg.archive?.[model]}
              lockDataset={override && dirty && !!cfg.lab}
              chooseDataset={chooseDataset}
              path={props.path}
              model={model}
              channel={model === props.initialModel ? props.channel : undefined}
              version={cfg.version}
              userId={props.userId}
              valid={valid && !stale}
              policy={policy}
              flush={flush}
              onFocus={setFocus}
              onSource={setSource}
            />
          ) : (
            <p>{t('No authorized request model in this group.')}</p>
          )}
        </div>
      </div>
      {blocker.status === 'blocked' && (
        <ConfirmDialog
          open
          destructive
          onOpenChange={(open) => {
            if (!open) blocker.reset()
          }}
          title={t('Discard unsaved changes?')}
          desc={t('Leaving this view will discard unsaved changes.')}
          confirmText={t('Discard')}
          handleConfirm={blocker.proceed}
        />
      )}
    </div>
  )
}
