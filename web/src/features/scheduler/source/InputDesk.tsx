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
import {
  AlertTriangle,
  CirclePause,
  CirclePlay,
  Activity,
  Database,
  Gauge,
  RefreshCw,
  Save,
} from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Progress } from '@/components/ui/progress'
import { cn } from '@/lib/utils'

import { read } from '../pools/api'
import { ConfirmChange } from '../pools/ConfirmChange'
import { Block, Pick } from '../pools/Fields'
import { usePoolText } from '../pools/labels'
import type { Action, PoolId } from '../pools/types'
import { InputTable } from './InputTable'
import {
  oldValue,
  prepareRows,
  validValue,
  type InputData,
  type Edits,
  type InputName,
} from './operating'
import { QualityRefreshControl } from './QualityRefreshControl'

type DeskProps = {
  initialModel?: string
  initialChannel?: number
  selectModel?: (model: string) => void
  id: PoolId
  userId: number
  version: number
  onStatus: () => void
}

export function InputDesk(props: DeskProps) {
  const { t } = useTranslation()
  const [name, setName] = useState(props.initialModel ?? '*')
  const path = `/pools/${props.id}/inputs`
  const q = useQuery({
    queryKey: [
      'scheduler',
      props.userId,
      'v7',
      props.id,
      'inputs',
      name,
      props.version,
    ],
    queryFn: ({ signal }) =>
      read<InputData>(`${path}?model=${encodeURIComponent(name)}`, signal),
    refetchInterval: 15000,
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: false,
    retry: false,
    meta: { errorToast: false },
  })
  if (!q.data && q.isPending) {
    return <LoadingState message={t('Loading scheduler...')} />
  }
  if (!q.data) {
    return (
      <ErrorState
        title={t('Failed to load scheduler')}
        onRetry={() => void q.refetch()}
      />
    )
  }
  return (
    <Editor
      key={props.id + name}
      data={q.data}
      initialChannel={props.initialChannel}
      userId={props.userId}
      loading={q.isFetching}
      failed={q.isError}
      change={(value) => {
        if (props.selectModel && value !== '*') props.selectModel(value)
        setName(value)
      }}
      retry={() => {
        void q.refetch()
        props.onStatus()
      }}
      path={path}
    />
  )
}

type EditorProps = {
  initialChannel?: number
  data: InputData
  userId?: number
  loading: boolean
  failed: boolean
  change: (name: string) => void
  retry: () => void
  path: string
}

export function Editor(props: EditorProps) {
  const { t } = useTranslation()
  const { number, rate, clock } = usePoolText()
  const [edits, setEdits] = useState<Edits>({})
  const [price, setPrice] = useState<string>()
  const [base, setBase] = useState<number>()
  const [action, setAction] = useState<Action>()
  const data = props.data
  const raw = price ?? oldValue(data.manual_sub_rate)
  const manual = raw.trim() !== oldValue(data.manual_sub_rate)
  const { entries, errors } = prepareRows(data, edits)
  const dirty = entries.length > 0 || manual
  const stale = base != null && base !== data.version
  const invalid = errors || !validValue(raw, true)
  const busy = Boolean(action)
  const scope = data.model === '*' ? t('All models') : data.model
  const idleLabel = data.fixed_gateway ? t('Stopped') : t('Original scheduler')
  const total = data.model === '*' ? data.models.length : 1
  const needs = data.entries.filter((r) => r.cost_rate == null).length
  const sources = {
    manual: t('Manual'),
    sub: t('SUB API'),
    configured: t('Group configuration'),
  }
  const incomeSource =
    sources[data.revenue_source as keyof typeof sources] ?? t('API unavailable')
  const pending = props.failed || stale
  const planned =
    raw.trim() && validValue(raw, true) ? Number(raw) / 5 : data.net_rate
  function edit(channel: number, key: InputName, value: string) {
    setBase(base ?? data.version)
    setEdits((old) => ({
      ...old,
      [channel]: { ...old[channel], [key]: value },
    }))
  }
  function discard() {
    setBase(undefined)
    setEdits({})
    setPrice(undefined)
  }
  function confirm(kind: 'save' | 'start' | 'stop') {
    const start = kind === 'start',
      stop = kind === 'stop'
    const titles = {
      save: t('Save inputs'),
      start: data.fixed_gateway
        ? t('Start automatic routing')
        : t('Save and start'),
      stop: t('Stop automatic routing'),
    }
    let detail = t(
      'Keep the current routing mode. Active models use the updated inputs.'
    )
    if (start) {
      detail = t(
        'Use live routing for eligible models. Models waiting for data keep their original route. Enable native protection if needed.'
      )
    }
    if (stop) {
      detail = t(
        'Return this scope to the original route and keep saved inputs.'
      )
    }
    if (data.fixed_gateway && start) {
      detail = t(
        'Start only this model after its protected plan passes validation.'
      )
    }
    if (data.fixed_gateway && stop) {
      detail = t(
        'Fixed keys will stop forwarding in this scope until routing resumes.'
      )
    }
    setAction({
      title: titles[kind],
      detail: [data.pool_id, scope, detail].join(' · '),
      danger: start || stop,
      url: props.path,
      sensitive: true,
      defaultReason: titles[kind],
      body: {
        operation: kind,
        model: data.model,
        base_version: data.version,
        entries: stop ? [] : entries,
        set_sub_rate: !stop && manual,
        sub_rate: !stop && manual && raw.trim() ? Number(raw) : null,
      },
      onSuccess: () => {
        discard()
        props.retry()
      },
    })
  }
  return (
    <div className='flex min-w-0 flex-col gap-3'>
      <section
        className={cn(
          'grid min-w-0 gap-4 text-sm sm:grid-cols-2 lg:grid-cols-3',
          data.fixed_gateway
            ? '[&>div]:bg-card [&>div]:min-w-0 [&>div]:rounded-2xl [&>div]:border [&>div]:p-4 [&>div]:shadow-xs [&>div>span:first-child]:flex [&>div>span:first-child]:items-center [&>div>span:first-child]:gap-2'
            : 'bg-card rounded-xl border px-4 py-4'
        )}
      >
        <div className='flex flex-col items-start gap-1.5'>
          <span className='text-muted-foreground text-xs'>
            {data.fixed_gateway && (
              <Gauge
                aria-hidden
                className='size-4 text-teal-700 dark:text-teal-300'
              />
            )}
            {t('Comparable income')}
          </span>
          <div className='flex flex-wrap items-center gap-2 font-semibold tabular-nums'>
            <Input
              aria-label={t('SUB group multiplier')}
              className='h-8 w-24'
              inputMode='decimal'
              autoComplete='off'
              maxLength={10}
              value={raw}
              aria-invalid={!validValue(raw, true)}
              placeholder={oldValue(data.sub_rate) || t('Manual')}
              disabled={busy || data.model !== '*'}
              onChange={(e) => {
                setBase(base ?? data.version)
                setPrice(e.currentTarget.value)
              }}
            />
            <span>÷ 5 =</span>
            <strong className='text-xl'>{rate(planned)}</strong>
          </div>
          <span className='text-muted-foreground text-xs'>
            {incomeSource} · {t('Planning estimate only')}
          </span>
        </div>
        <div className='flex flex-col items-start gap-1.5'>
          <span className='text-muted-foreground text-xs'>
            {data.fixed_gateway && (
              <Database
                aria-hidden
                className='size-4 text-teal-700 dark:text-teal-300'
              />
            )}
            {t('Purchase rate')}
          </span>
          <strong className='text-xl tabular-nums'>
            {number(data.entries.length - needs)} /{' '}
            {number(data.entries.length)}
          </strong>
          {data.fixed_gateway && data.entries.length > 0 && (
            <Progress
              aria-label={t('Purchase rate')}
              value={data.entries.length - needs}
              max={data.entries.length}
              className='w-full'
            />
          )}
          <span className='text-muted-foreground text-xs'>
            {t('Missing rates')} · {number(needs)}　
            {data.fixed_gateway ? (
              t('V7 and SUB cache')
            ) : (
              <>
                {t('SUB usage')} · {clock(data.sub_at)}
              </>
            )}
          </span>
        </div>
        <div className='flex flex-col items-start gap-1.5'>
          <span className='text-muted-foreground text-xs'>
            {data.fixed_gateway && (
              <Activity
                aria-hidden
                className='size-4 text-teal-700 dark:text-teal-300'
              />
            )}
            {t('Live models')}
          </span>
          <div className='flex items-center gap-2'>
            <strong className='text-xl tabular-nums'>
              {number(data.active_models)} / {number(total)}
            </strong>
            <Badge variant={data.active_models ? 'default' : 'secondary'}>
              {data.armed_models ? t('Automatic') : idleLabel}
            </Badge>
          </div>
          {data.fixed_gateway && total > 0 && (
            <Progress
              aria-label={t('Live models')}
              value={data.active_models}
              max={total}
              className='w-full [&_[data-slot=progress-indicator]]:bg-indigo-500'
            />
          )}
          <span className='text-muted-foreground text-xs'>
            {t('Ready')} · {number(data.ready_models)}　{t('Waiting for data')}{' '}
            · {number(data.waiting_models.length)}
          </span>
        </div>
      </section>
      <Block
        title={t('Cost and intelligence')}
        description={t(
          'Blank fields use automatic values. Manual entries stay in this group until cleared. Model overrides take priority.'
        )}
        actions={
          <div className='flex items-center gap-2'>
            <Pick
              label={t('Model')}
              compact
              value={data.model}
              items={[
                { value: '*', label: t('All models') },
                ...data.models.map((v) => ({ label: v, value: v })),
              ]}
              onChange={props.change}
              disabled={dirty || busy}
            />
            <Button
              variant='outline'
              size='icon'
              aria-label={t('Refresh')}
              disabled={props.loading || busy}
              onClick={props.retry}
            >
              <RefreshCw aria-hidden='true' />
            </Button>
          </div>
        }
      >
        <div className='bg-muted/50 flex flex-wrap items-center gap-x-5 gap-y-2 rounded-lg p-3 text-xs'>
          <span>
            {t('Quality API')} ·{' '}
            {data.quality_at ? clock(data.quality_at) : t('Awaiting API data')}
          </span>
          <span>
            {t(
              'Intelligence is the non-degraded percentage. Enter 99.5 for 99.5%.'
            )}
          </span>
          <span>
            {data.fixed_gateway
              ? t(
                  'DMIT1 uses a shared read-only snapshot. Cache priority is manual, the verified SUB account across all groups and models over 60 minutes, then V7 measurements.'
                )
              : t(
                  'Automatic cache uses a one-hour account average; intelligence uses a six-hour account average.'
                )}
          </span>
        </div>
        {props.userId != null && !data.fixed_gateway && (
          <QualityRefreshControl userId={props.userId} />
        )}
        {pending && (
          <Alert variant='destructive'>
            <AlertTriangle />
            <AlertDescription>
              {t(
                'Configuration changed or the preview expired. Reload and compare before retrying.'
              )}
            </AlertDescription>
          </Alert>
        )}
        <InputTable
          channel={props.initialChannel}
          data={data}
          edits={edits}
          edit={edit}
          locked={busy || pending}
        />
        {invalid && (
          <Alert variant='destructive'>
            <AlertDescription>
              {t(
                'Use 0–100%. Rates must be positive. Up to six decimal places.'
              )}
            </AlertDescription>
          </Alert>
        )}
        <div className='bg-background sticky bottom-0 z-10 flex flex-wrap items-center justify-between gap-2 border-t py-3'>
          <div className='text-muted-foreground flex flex-wrap items-center gap-2 text-xs'>
            <span>
              {t('Changes')} · {number(entries.length + Number(manual))}
            </span>
            {(dirty || stale) && (
              <Button size='sm' variant='ghost' onClick={discard}>
                {t('Discard changes')}
              </Button>
            )}
          </div>
          <div className='flex flex-wrap items-center gap-2'>
            {data.armed_models > 0 && (
              <Button
                size='sm'
                variant='outline'
                disabled={busy || pending}
                onClick={() => confirm('stop')}
              >
                <CirclePause />
                {t('Stop automatic routing')}
              </Button>
            )}
            <Button
              size='sm'
              variant='outline'
              disabled={!dirty || pending || busy || invalid}
              onClick={() => confirm('save')}
            >
              <Save />
              {t('Save inputs')}
            </Button>
            <Button
              size='sm'
              disabled={
                !data.online ||
                pending ||
                busy ||
                invalid ||
                !total ||
                (data.fixed_gateway &&
                  (data.model === '*' ||
                    dirty ||
                    !data.ready_models ||
                    !!data.active_models))
              }
              onClick={() => confirm('start')}
            >
              <CirclePlay />
              {data.fixed_gateway
                ? t('Start automatic routing')
                : t('Save and start')}
            </Button>
          </div>
        </div>
        {data.unroutable_models.length > 0 && (
          <div className='text-muted-foreground text-xs'>
            {t('No enabled channel')} · {data.unroutable_models.join(' · ')}
          </div>
        )}
        {data.waiting_models.length > 0 && (
          <p className='text-muted-foreground text-xs break-words'>
            {t('Waiting for data')} · {data.waiting_models.join(' · ')}
          </p>
        )}
        {!data.online && (
          <Alert>
            <AlertDescription>
              {t('Check the group binding and global stop before starting.')}
            </AlertDescription>
          </Alert>
        )}
        {action && (
          <ConfirmChange
            action={action}
            allowed={!pending}
            close={() => setAction(undefined)}
          />
        )}
      </Block>
    </div>
  )
}
