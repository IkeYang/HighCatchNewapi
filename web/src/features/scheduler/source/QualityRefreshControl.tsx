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
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { AlertCircle, CloudDownload, LoaderCircle, Save } from 'lucide-react'
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { getServerErrorStatus } from '@/lib/server-error-message'

import { change, operationKey, read } from '../pools/api'
import { usePoolText } from '../pools/labels'

type RefreshSettings = {
  version: number
  enabled: boolean
  interval_minutes: number
  min_interval_minutes: number
  max_interval_minutes: number
  last_attempt_at: number
  last_success_at: number
  last_status: 'waiting' | 'running' | 'success' | 'failed' | 'skipped'
  last_error: string
  scores: number
  running: boolean
  queued: boolean
  next_run_at: number
  rates_last_attempt_at: number
  rates_last_success_at: number
  rates_last_status: 'waiting' | 'running' | 'success' | 'failed' | 'skipped'
  rates_last_error: string
  rates_checked: number
  rates_available: number
  rates_manual_needed: number
  cache_last_success_at: number
  cache_groups_updated: number
  cooldown_until_at: number
}

export function QualityRefreshControl(props: { userId: number }) {
  const { t } = useTranslation()
  const { number, clock } = usePoolText()
  const client = useQueryClient()
  const key = ['scheduler', props.userId, 'v7', 'quality-refresh'] as const
  const query = useQuery({
    queryKey: key,
    queryFn: ({ signal }) => read<RefreshSettings>('/quality/refresh', signal),
    retry: false,
    refetchInterval: (value) => {
      const current = value.state.data
      if (current?.queued || current?.running) return 1200
      if (current && current.cooldown_until_at > Math.floor(Date.now() / 1000)) {
        return 1000
      }
      return 12000
    },
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: false,
    meta: { errorToast: false },
  })
  const [intervalText, setIntervalText] = useState('5')
  const [enabled, setEnabled] = useState(true)
  const [draftVersion, setDraftVersion] = useState<number | null>(null)
  const data = query.data
  const stale = Boolean(
    data && draftVersion != null && draftVersion !== data.version
  )
  const dirty = Boolean(
    data &&
    draftVersion != null &&
    (stale ||
      intervalText !== String(data.interval_minutes) ||
      enabled !== data.enabled)
  )
  const interval = Number(intervalText)
  const intervalValid =
    Number.isInteger(interval) &&
    interval >= (data?.min_interval_minutes ?? 5) &&
    interval <= (data?.max_interval_minutes ?? 360)
  const valid = intervalText.trim() !== '' && intervalValid
  const cooldownRemaining = Math.max(
    0,
    (data?.cooldown_until_at ?? 0) - Math.floor(Date.now() / 1000)
  )
  useEffect(() => {
    if (!data || draftVersion != null) return
    setIntervalText(String(data.interval_minutes))
    setEnabled(data.enabled)
    setDraftVersion(data.version)
  }, [data, draftVersion])
  const save = useMutation({
    mutationFn: () => {
      if (!data) throw new Error('settings_unavailable')
      return change<RefreshSettings>(
        '/quality/refresh',
        'put',
        {
          base_version: data.version,
          enabled,
          interval_minutes: interval,
          reason: 'Update quality refresh schedule',
        },
        operationKey()
      )
    },
    retry: false,
    meta: { errorToast: false },
    onSuccess: async (saved) => {
      await client.invalidateQueries({ queryKey: key })
      setIntervalText(String(saved.interval_minutes))
      setEnabled(saved.enabled)
      setDraftVersion(saved.version)
      toast.success(t('Quality schedule saved'))
    },
  })
  const run = useMutation({
    mutationFn: () => {
      if (!data) throw new Error('settings_unavailable')
      return change<{ version: number; queued: boolean }>(
        '/quality/refresh/run',
        'post',
        { base_version: data.version, reason: 'Fetch quality data now' },
        operationKey()
      )
    },
    retry: false,
    meta: { errorToast: false },
    onSuccess: async (queued) => {
      setDraftVersion(queued.version)
      await client.invalidateQueries({ queryKey: key })
      toast.success(t('Quality pull queued'))
    },
    onError: async (error) => {
      if (getServerErrorStatus(error) === 409) {
        await client.invalidateQueries({ queryKey: key })
      }
    },
  })
  function pullButtonText() {
    if (data?.queued) return t('Pull queued')
    if (data?.running || run.isPending) return t('Pulling automatic data')
    return t('Pull all now')
  }
  if (query.isError && !data) {
    return (
      <Alert variant='destructive'>
        <AlertCircle aria-hidden='true' />
        <AlertDescription>
          {t('Could not load refresh settings')}
        </AlertDescription>
      </Alert>
    )
  }
  if (!data) {
    return (
      <div
        role='status'
        className='text-muted-foreground rounded-lg border px-3 py-2 text-xs'
      >
        {t('Loading refresh settings')}
      </div>
    )
  }
  const runConflict = getServerErrorStatus(run.error) === 409
  const error = save.error ?? (runConflict ? null : run.error)
  return (
    <section className='bg-background flex min-w-0 flex-col gap-3 rounded-lg border p-3'>
      <div className='flex min-w-0 flex-wrap items-start justify-between gap-3'>
        <div className='flex min-w-0 flex-col gap-1'>
          <h3 className='text-sm font-semibold'>
            {t('Automatic data refresh')}
          </h3>
          <p className='text-muted-foreground text-xs leading-relaxed'>
            {t('Manual scores in this group keep priority over API scores.')}
          </p>
          <p className='text-muted-foreground text-xs leading-relaxed'>
            {t('This schedule refreshes all available cache, supplier price, and quality data for all groups.')}
          </p>
        </div>
        <div className='flex flex-wrap items-center gap-3'>
          <label
            htmlFor='quality-refresh-enabled'
            className='text-muted-foreground text-xs'
          >
            {enabled
              ? t('Automatic pull enabled')
              : t('Automatic pull disabled')}
          </label>
          <Switch
            id='quality-refresh-enabled'
            aria-label={t('Automatic data refresh')}
            checked={enabled}
            disabled={save.isPending || run.isPending}
            onCheckedChange={(checked) => {
              setDraftVersion(data.version)
              setEnabled(checked)
            }}
          />
        </div>
      </div>
      <div className='flex min-w-0 flex-wrap items-end justify-between gap-3'>
        <div className='flex flex-wrap items-end gap-2'>
          <div className='flex flex-col gap-1.5'>
            <label
              htmlFor='quality-refresh-interval'
              className='text-muted-foreground text-xs'
            >
              {t('Refresh interval in minutes')}
            </label>
            <Input
              id='quality-refresh-interval'
              type='number'
              inputMode='numeric'
              min={data.min_interval_minutes}
              max={data.max_interval_minutes}
              step={1}
              className='h-8 w-24 tabular-nums'
              value={intervalText}
              aria-invalid={!valid}
              disabled={save.isPending || run.isPending || stale}
              onChange={(event) => {
                setDraftVersion(data.version)
                setIntervalText(event.currentTarget.value)
              }}
            />
          </div>
          <Button
            size='sm'
            variant='outline'
            disabled={
              stale ||
              !dirty ||
              !valid ||
              save.isPending ||
              run.isPending ||
              query.isError
            }
            onClick={() => save.mutate()}
          >
            {save.isPending ? (
              <LoaderCircle className='animate-spin' aria-hidden='true' />
            ) : (
              <Save aria-hidden='true' />
            )}
            {t('Save interval')}
          </Button>
          <Button
            size='sm'
            variant='default'
            disabled={
              run.isPending ||
              data.queued ||
              data.running ||
              cooldownRemaining > 0 ||
              stale ||
              dirty ||
              !intervalValid ||
              save.isPending ||
              query.isError
            }
            onClick={() => run.mutate()}
          >
            {run.isPending || data.running ? (
              <LoaderCircle className='animate-spin' aria-hidden='true' />
            ) : (
              <CloudDownload aria-hidden='true' />
            )}
            {cooldownRemaining > 0
              ? t('Available in {{seconds}} sec', { seconds: cooldownRemaining })
              : pullButtonText()}
          </Button>
        </div>
        <div className='text-muted-foreground flex min-w-0 flex-col gap-1 text-xs sm:items-end'>
          <span>
            {t('Last successful pull')} ·{' '}
            {data.last_success_at
              ? clock(data.last_success_at)
              : t('No successful pull yet')}
          </span>
          {data.next_run_at > 0 && data.enabled && (
            <span>
            {t('Next automatic data refresh')} · {clock(data.next_run_at)}
            </span>
          )}
          {data.last_status === 'success' && (
            <span>
              {t('Quality scores received')} · {number(data.scores)}
            </span>
          )}
        </div>
      </div>
      <div className='grid min-w-0 gap-2 border-t pt-3 text-xs sm:grid-cols-3'>
        <div className='flex min-w-0 flex-col gap-1'>
          <span className='font-medium'>{t('Cache and SUB group usage')}</span>
          <span className='text-muted-foreground'>
            {data.cache_last_success_at > 0
              ? `${number(data.cache_groups_updated)}/3 ${t('groups updated')} · ${clock(data.cache_last_success_at)}`
              : t('Waiting for SUB usage data')}
          </span>
        </div>
        <div className='flex min-w-0 flex-col gap-1'>
          <span className='font-medium'>{t('Supplier prices')}</span>
          <span className='text-muted-foreground'>
            {data.rates_last_success_at > 0
              ? `${clock(data.rates_last_success_at)} · ${number(data.rates_available)} ${t('available')} · ${number(data.rates_manual_needed)} ${t('need manual')}`
              : t('No supplier price refresh yet')}
          </span>
        </div>
        <div className='flex min-w-0 flex-col gap-1'>
          <span className='font-medium'>{t('Quality scores from API')}</span>
          <span className='text-muted-foreground'>
            {data.last_success_at > 0
              ? `${clock(data.last_success_at)} · ${number(data.scores)} ${t('scores received')}`
              : t('No quality score refresh yet')}
          </span>
        </div>
      </div>
      {!valid && (
        <p role='alert' className='text-destructive text-xs'>
          {t('Interval must be between {{min}} and {{max}} minutes.', {
            min: data.min_interval_minutes,
            max: data.max_interval_minutes,
          })}
        </p>
      )}
      {data.queued && (
        <p role='status' className='text-muted-foreground text-xs'>
          {t('Pull queued')}
        </p>
      )}
      {runConflict && (
        <p role='status' className='text-muted-foreground text-xs'>
          {t('A full data refresh is queued or was just completed. The refresh limit prevents duplicate requests.')}
        </p>
      )}
      {query.isError && (
        <p role='status' className='text-destructive text-xs'>
          {t(
            'Could not refresh pull status. Previously received scores remain available.'
          )}
        </p>
      )}
      {data.running && (
        <p role='status' className='text-muted-foreground text-xs'>
          {t('Pulling automatic data')}
        </p>
      )}
      {data.last_status === 'failed' && (
        <p role='status' className='text-destructive text-xs'>
          {t('The last pull failed. Existing scores are kept.')}
        </p>
      )}
      {stale && (
        <Alert variant='destructive'>
          <AlertCircle aria-hidden='true' />
          <AlertDescription className='flex flex-wrap items-center justify-between gap-2'>
            {t(
              'Configuration changed or the preview expired. Reload and compare before retrying.'
            )}
            <Button
              size='sm'
              variant='outline'
              onClick={() => {
                setDraftVersion(null)
                void query.refetch()
              }}
            >
              {t('Reload')}
            </Button>
          </AlertDescription>
        </Alert>
      )}
      {error && (
        <Alert variant='destructive'>
          <AlertCircle aria-hidden='true' />
          <AlertDescription>
            {t('The quality request could not be saved. Reload and retry.')}
          </AlertDescription>
        </Alert>
      )}
    </section>
  )
}
