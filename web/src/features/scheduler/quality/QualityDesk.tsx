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
import { poolIds, type Pool } from '../pools/types'
import { History } from './History'
import { PolicyEditor } from './PolicyEditor'
import { SavePolicy } from './SavePolicy'
import { policySchema, type Config, type Policy } from './types'

type Props = {
  pool: Pool
  userId: number
  initialModel?: string
  channel?: number
  disabled: boolean
}

const Monitor = lazy(() => import('./Monitor'))

export default function QualityDesk(props: Props) {
  const { t } = useTranslation()
  const [expanded, setExpanded] = useState(false)
  return (
    <div className='min-w-0 space-y-3'>
      <Accordion
        className='bg-card rounded-xl border px-4'
        onValueChange={(values) => setExpanded(values.length > 0)}
      >
        <AccordionItem value='monitor'>
          <AccordionTrigger>
            {t('DMIT 1 · Read-only upstream monitoring')}
          </AccordionTrigger>
          <AccordionContent>
            {expanded && (
              <Suspense fallback={<LoadingState inline />}>
                <Monitor userId={props.userId} />
              </Suspense>
            )}
          </AccordionContent>
        </AccordionItem>
      </Accordion>
      <ReplayDesk {...props} />
    </div>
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
  if (config.isPending) {
    return <LoadingState message={t('Loading scheduler...')} />
  }
  if (!config.data) {
    return (
      <ErrorState
        title={t('Failed to load scheduler')}
        onRetry={() => void config.refetch()}
      />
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
  const models = cfg.models ?? []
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
  const desktop = useMediaQuery('(min-width: 1280px)')
  const [edited, setEdited] = useState<boolean>()
  const [feedback, setFeedback] = useState('')
  const reset = (p: Policy, version = cfg.version) => {
    form.reset(p)
    setBase(version)
  }
  const load = (p: Policy) => form.reset(p, { keepDefaultValues: true })
  const title = override
    ? t('Editing model override for {{model}}', { model })
    : t('Editing group {{id}} defaults', { id })
  return (
    <div className='min-w-0 space-y-3'>
      <header className='bg-card sticky top-0 z-10 flex flex-wrap items-center gap-2 rounded-xl border px-4 py-3 shadow-sm sm:gap-3'>
        <div className='min-w-0 basis-full space-y-1 sm:flex-1'>
          <div className='flex flex-wrap items-center gap-2 text-sm font-semibold'>
            {title} <Badge variant='secondary'>v{cfg.version}</Badge>
            <Badge variant={cfg.enabled ? 'default' : 'outline'}>
              {cfg.applied?.includes(model)
                ? t('Applied in the current plan')
                : t('Routing unchanged')}
            </Badge>
          </div>
          <div className='text-muted-foreground truncate text-xs'>
            {source === 'synthetic' && (
              <Badge variant='warning'>{t('Synthetic exercise')}</Badge>
            )}
            {source === 'estimate' && (
              <Badge variant='warning'>{t('Estimate')}</Badge>
            )}
            {t('Viewing')} · {focus || t('All accounts')} / {model || '—'}
          </div>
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
      <div className='flex flex-wrap items-end gap-3'>
        <div className='flex items-center gap-1.5'>
          {poolIds.map((pool) => (
            <Button
              key={pool}
              variant={pool === id ? 'default' : 'outline'}
              aria-current={pool === id ? 'page' : undefined}
              render={
                <Link
                  to='/pools/$pool'
                  params={{ pool }}
                  search={{ tab: 'quality' }}
                />
              }
            >
              {pool}
            </Button>
          ))}
        </div>
        <div className='max-w-full min-w-0 flex-auto sm:max-w-xs'>
          <Pick
            label={t('Request model')}
            value={model}
            items={models.map((name) => ({ value: name, label: name }))}
            disabled={override && dirty}
            onChange={(value) => {
              setModel(value)
              setFocus('')
              if (override) reset(cfg.overrides?.[value] ?? cfg.group)
            }}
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
      {!override && explicit && (
        <Alert>
          <AlertDescription>
            {t(
              'This model has an override. Saving group defaults will leave it unchanged. Adjusted results assume inheritance.'
            )}
          </AlertDescription>
        </Alert>
      )}
      <div className='grid min-w-0 items-start gap-4 xl:grid-cols-[320px_minmax(0,1fr)]'>
        <details
          className='bg-card order-last min-w-0 rounded-xl border p-4 xl:order-first'
          open={edited ?? desktop}
          onToggle={(e) => setEdited(e.currentTarget.open)}
        >
          <summary className='cursor-pointer text-sm font-semibold'>
            {t('Edit short-term policy')}
          </summary>
          <div className='pt-4'>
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
