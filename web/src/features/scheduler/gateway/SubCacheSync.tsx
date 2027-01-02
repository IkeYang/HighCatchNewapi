import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { RefreshCw } from 'lucide-react'
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { change, operationKey, read } from '../pools/api'
import { Pick } from '../pools/Fields'
import { usePoolText } from '../pools/labels'
import type { PoolId } from '../pools/types'

type SyncStatus = {
  configured: boolean
  version: number
  enabled: boolean
  interval_minutes: number
  pending: boolean
  running: boolean
  published: boolean
  cooldown: number
  as_of: number
  fresh: boolean
  last_attempt: number
  manual: boolean
  valid_until: number
  next_at: number
  failure: string
  scope: number
  verified: number
  changed: number
  unavailable: number
  samples: number
}

export function SubCacheSync(props: { userId: number; id: PoolId }) {
  const { t } = useTranslation()
  const { clock, number } = usePoolText()
  const client = useQueryClient()
  const key = ['scheduler', props.userId, 'v7', 'sub-cache']
  const query = useQuery({
    queryKey: key,
    queryFn: ({ signal }) => read<SyncStatus>('/sub-cache', signal),
    retry: false,
    refetchIntervalInBackground: false,
    refetchInterval: (q) => {
      const s = q.state.data
      if (!s?.configured || q.state.error) return false
      if (
        s.running ||
        s.pending ||
        (s.fresh && !s.published && s.cooldown > 0)
      ) {
        return 1500
      }
      return 30000
    },
    meta: { errorToast: false },
  })
  const data = query.data
  const [draft, setDraft] = useState<{ version: number; value: string }>()
  const [now, setNow] = useState(() => Date.now())
  const due = query.dataUpdatedAt + (data?.cooldown ?? 0) * 1000
  const cooling = Math.max(
    0,
    Math.ceil((due - Math.max(now, query.dataUpdatedAt)) / 1000)
  )
  const counting = cooling > 0
  useEffect(() => {
    if (!counting) return
    const tick = () => {
      if (!document.hidden) setNow(Date.now())
    }
    const timer = window.setInterval(tick, 1000)
    document.addEventListener('visibilitychange', tick)
    return () => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', tick)
    }
  }, [counting])
  const published = data?.published ? data.as_of : 0
  useEffect(() => {
    if (!published) return
    for (const part of ['group-desk', 'inputs']) {
      void client.invalidateQueries({
        queryKey: ['scheduler', props.userId, 'v7', props.id, part],
      })
    }
  }, [client, props.id, props.userId, published])
  const write = useMutation({
    mutationFn: (value: string | null) => {
      if (!data) throw new Error('sub_cache_unconfigured')
      if (value === null) {
        return change(
          '/sub-cache/run',
          'post',
          { base_version: data.version },
          operationKey()
        )
      }
      return change(
        '/sub-cache',
        'put',
        {
          base_version: data.version,
          enabled: value !== 'off',
          interval_minutes:
            value === 'off' ? data.interval_minutes : Number(value),
        },
        operationKey()
      )
    },
    retry: false,
    onSuccess: (_, value) => {
      setDraft(undefined)
      if (value !== null) toast.success(t('Update successful'))
    },
    onSettled: () => client.invalidateQueries({ queryKey: key }),
  })
  if (query.isPending) return <LoadingState inline />
  if (query.isError) {
    return (
      <div
        role='alert'
        className='text-destructive flex flex-wrap items-center gap-2 text-xs'
      >
        {t('SUB cache')} · {getServerErrorMessage(query.error)}
        <Button
          variant='outline'
          size='sm'
          onClick={() => void query.refetch()}
        >
          {t('Retry')}
        </Button>
      </div>
    )
  }
  if (!data?.configured) {
    return (
      <span className='text-muted-foreground text-xs'>
        {t('SUB cache')} · {t('Not configured')}
      </span>
    )
  }
  const fetching = data.pending || data.running
  const waiting = data.fresh && !data.published && !data.failure
  const busy = fetching || write.isPending
  const saved = data.enabled ? String(data.interval_minutes) : 'off'
  const selected = draft?.version === data.version ? draft.value : saved
  const dirty = selected !== saved
  return (
    <section
      aria-label={t('SUB cache')}
      className='bg-muted/30 flex flex-wrap items-center gap-x-5 gap-y-2 rounded-lg border px-3 py-2 text-xs'
    >
      <div className='min-w-0 flex-1 space-y-1 max-md:basis-full'>
        <div
          className='flex flex-wrap items-center gap-x-3 gap-y-1'
          role='status'
        >
          <strong className='text-sm'>{t('SUB cache')}</strong>
          <span>
            R / F / K ·{' '}
            {t(
              'Rolling 60 min · All groups and models per account, weighted by input tokens'
            )}
          </span>
          {fetching && <span>{t('Fetching...')}</span>}
          {waiting && <span>{t('Waiting for plan update')}</span>}
          {data.as_of > 0 && (
            <span>
              {t('Last successful pull')} {clock(data.as_of)} ·{' '}
              {number(data.samples)} {t('Account groups with usage')}
            </span>
          )}
          {!data.fresh && data.as_of > 0 && (
            <span className='text-amber-700 dark:text-amber-300'>
              {t('Expired')}
            </span>
          )}
        </div>
        <div className='text-muted-foreground flex flex-wrap gap-x-3 gap-y-1'>
          {data.as_of > 0 && (
            <span>
              {t('Verified account links')} {number(data.verified)} /{' '}
              {number(data.scope)}
            </span>
          )}
          {data.unavailable > 0 && (
            <span>
              {t('SUB account unavailable')} {number(data.unavailable)}
            </span>
          )}
          {data.changed > 0 && (
            <span className='text-amber-700 dark:text-amber-300'>
              {t('Revision changed')} {number(data.changed)}
            </span>
          )}
          {data.fresh && (
            <span>
              {t('Valid until')} {clock(data.valid_until)}
            </span>
          )}
          {data.next_at > 0 && (
            <span>
              {t('Next pull')} {clock(data.next_at)}
            </span>
          )}
          {!data.enabled && <span>{t('Automatic pull disabled')}</span>}
          {data.last_attempt > 0 && (
            <span>
              {data.manual ? t('Manual') : t('Automatic')} · {t('Beijing time')}
            </span>
          )}
        </div>
        {data.failure && (
          <p role='alert' className='text-amber-700 dark:text-amber-300'>
            {t('Refresh failed')} · {clock(data.last_attempt)} ·{' '}
            {t('Only unexpired references can be used.')}
          </p>
        )}
      </div>
      <div className='flex flex-wrap items-center gap-2'>
        <Pick
          compact
          label={t('SUB cache schedule')}
          disabled={busy}
          value={selected}
          items={[
            { value: 'off', label: t('Manual only') },
            ...Array.from({ length: 10 }, (_, i) => ({
              value: String(i + 1),
              label: t('Every {{minutes}} minutes', { minutes: number(i + 1) }),
            })),
          ]}
          onChange={(value) => setDraft({ version: data.version, value })}
        />
        {dirty && (
          <Button
            size='sm'
            disabled={busy}
            onClick={() => write.mutate(selected)}
          >
            {t('Save')}
          </Button>
        )}
        <Button
          size='sm'
          variant='outline'
          disabled={busy || dirty || cooling > 0}
          onClick={() => write.mutate(null)}
        >
          <RefreshCw
            aria-hidden='true'
            className={fetching ? 'animate-spin' : ''}
          />
          {t('Pull SUB cache now')}
          {cooling > 0 && !fetching && ` · ${number(cooling)}s`}
        </Button>
      </div>
    </section>
  )
}
