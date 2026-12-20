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
import { RefreshCw } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { MultiSelect } from '@/components/multi-select'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Label } from '@/components/ui/label'
import { formatQuarantineTime } from '@/features/quarantine/lib/time'

import { getProbeModelCatalog, syncProbeModelCatalog } from '../api'

export function ProbeModelSettings(props: {
  models: string[]
  userId?: number
  disabled: boolean
  onSave: (models: string[]) => Promise<unknown>
}) {
  const { t, i18n } = useTranslation()
  const client = useQueryClient()
  const [draft, setDraft] = useState<string[] | null>(null)
  const [saving, setSaving] = useState(false)
  const [saveFailed, setSaveFailed] = useState(false)
  const queryKey = ['probe-model-catalog', props.userId]
  const catalog = useQuery({
    queryKey,
    queryFn: ({ signal }) => getProbeModelCatalog(signal),
    retry: false,
    refetchInterval: (query) =>
      query.state.data?.sync_in_progress ? 3000 : false,
    meta: { errorToast: false },
  })
  const sync = useMutation({
    mutationFn: syncProbeModelCatalog,
    meta: { errorToast: false },
    onSuccess: (data) => {
      client.setQueryData(queryKey, data)
      void client.invalidateQueries({ queryKey: ['quarantine'] })
      toast.message(
        data.sync_in_progress
          ? t(
              'Model list refresh is running. Source status will update automatically.'
            )
          : t('Model list refresh completed. Check source status below.')
      )
    },
  })
  const selected = draft ?? props.models
  const dirty =
    selected.length !== props.models.length ||
    selected.some((model) => !props.models.includes(model))
  const options = (catalog.data?.models ?? []).map((model) => ({
    value: model,
    label: model,
    hint: t('Reported by {{count}} upstreams', {
      count:
        catalog.data?.sources.filter((source) => source.models.includes(model))
          .length ?? 0,
    }),
  }))
  for (const model of selected) {
    if (!options.some((option) => option.value === model))
      options.push({
        value: model,
        label: model,
        hint: t('Selected name is not in the latest upstream list'),
      })
  }
  const disabled = props.disabled || saving
  const syncing = sync.isPending || catalog.data?.sync_in_progress === true
  const failedSources =
    catalog.data?.sources.filter((source) => source.status !== 'ok') ?? []
  const invalidSelection = selected.length > 64
  const sourceStatus = {
    ok: t('Models synchronized'),
    stale: t('Refresh failed; previous names retained'),
    error: t('Model refresh failed'),
    unsupported: t('Model listing unsupported'),
    unsynced: t('Not synchronized yet'),
  }

  async function save() {
    if (disabled || !dirty || invalidSelection) return
    const submitted = [...selected]
    setSaving(true)
    setSaveFailed(false)
    try {
      await props.onSave(submitted)
      setDraft(null)
      toast.success(t('Probe models saved'))
    } catch {
      setSaveFailed(true)
    } finally {
      setSaving(false)
    }
  }

  return (
    <section
      className='space-y-3 rounded-xl border p-4'
      aria-label={t('Automatic probe models')}
    >
      <div className='flex flex-wrap items-center justify-between gap-3'>
        <div className='flex flex-wrap items-center gap-2'>
          <h3 className='text-sm font-semibold'>
            {t('Automatic probe models')}
          </h3>
          <Badge variant='outline'>{t('Reasoning effort: low')}</Badge>
        </div>
        <Button
          size='sm'
          variant='outline'
          disabled={disabled || syncing}
          onClick={() => sync.mutate()}
        >
          <RefreshCw
            aria-hidden='true'
            className={syncing ? 'animate-spin' : undefined}
          />
          {syncing ? t('Synchronizing models...') : t('Sync upstream models')}
        </Button>
      </div>
      <p className='text-muted-foreground text-xs'>
        {t(
          'One selection controls idle health checks, circuit recovery and quarantine reviews. Only selected upstream model names are probed; reasoning stays low.'
        )}
      </p>
      <p className='text-muted-foreground text-xs'>
        {t(
          'Sync refreshes available names only. It never selects new models or changes customer routing models.'
        )}
      </p>
      <p className='text-muted-foreground text-xs'>
        {t(
          'Only text models supporting low reasoning can be probed. Unsupported choices are skipped and shown in probe status.'
        )}
      </p>
      <div className='space-y-2'>
        <Label htmlFor='automatic-probe-models'>
          {t('Probe model selection')}
        </Label>
        <MultiSelect
          id='automatic-probe-models'
          ariaLabel={t('Probe model selection')}
          options={options}
          selected={selected}
          onChange={(models) => {
            setDraft(models)
            setSaveFailed(false)
          }}
          disabled={disabled}
          maxVisibleChips={8}
          placeholder={t('Search upstream models')}
          emptyText={t(
            'No matching upstream model. Sync the model list first.'
          )}
        />
        <p className='text-muted-foreground text-xs' aria-live='polite'>
          {t('{{count}} probe models selected', { count: selected.length })}
        </p>
        {selected.length === 0 && (
          <p role='status' className='text-sm'>
            {t(
              'No models selected: saving this selection pauses all automatic probes. Customer routing continues.'
            )}
          </p>
        )}
        {invalidSelection && (
          <p role='alert' className='text-destructive text-sm'>
            {t('Select at most 64 probe models')}
          </p>
        )}
      </div>
      <div className='flex flex-wrap gap-2'>
        <Button
          size='sm'
          disabled={disabled || !dirty || invalidSelection}
          onClick={() => void save()}
        >
          {saving ? t('Saving...') : t('Save probe models')}
        </Button>
        <Button
          size='sm'
          variant='outline'
          disabled={disabled || selected.length === 0}
          onClick={() => {
            setDraft([])
            setSaveFailed(false)
          }}
        >
          {t('Clear probe selection')}
        </Button>
        {draft !== null && (
          <Button
            size='sm'
            variant='ghost'
            disabled={disabled}
            onClick={() => {
              setDraft(null)
              setSaveFailed(false)
            }}
          >
            {t('Discard probe changes')}
          </Button>
        )}
      </div>
      {saveFailed && (
        <Alert variant='destructive'>
          <AlertDescription>
            {t(
              'Probe model selection was not saved. Your changes are retained; retry when ready.'
            )}
          </AlertDescription>
        </Alert>
      )}
      {(catalog.isError || sync.isError) && (
        <Alert variant='destructive'>
          <AlertDescription>
            {t(
              'Could not synchronize upstream models. Existing names and your selection are retained.'
            )}
          </AlertDescription>
        </Alert>
      )}
      {catalog.isPending && (
        <p className='text-muted-foreground text-xs' role='status'>
          {t('Loading available probe models...')}
        </p>
      )}
      {failedSources.length > 0 && (
        <p className='text-muted-foreground text-xs' role='status'>
          {t(
            '{{count}} upstreams could not be refreshed. Previous names are retained where available.',
            { count: failedSources.length }
          )}
        </p>
      )}
      {catalog.data && (
        <details className='text-xs'>
          <summary className='cursor-pointer font-medium'>
            {t('Upstream model sync status')}
          </summary>
          <p className='text-muted-foreground my-2'>
            {t('Last model sync: {{time}}', {
              time: catalog.data.synced_at
                ? formatQuarantineTime(
                    catalog.data.synced_at,
                    i18n.resolvedLanguage || i18n.language
                  )
                : t('Not synchronized yet'),
            })}
          </p>
          <ul className='space-y-2'>
            {catalog.data.sources.map((source) => (
              <li
                key={source.kind + ':' + source.id}
                className='bg-muted/30 flex flex-wrap items-center justify-between gap-2 rounded-lg px-3 py-2'
              >
                <span className='min-w-0 break-all'>
                  {source.name} ·{' '}
                  {source.kind === 'quarantine'
                    ? t('Upstream quarantine')
                    : t('Production pool')}
                </span>
                <span>
                  {sourceStatus[source.status]} ·{' '}
                  {t('{{count}} models', { count: source.models.length })}
                </span>
              </li>
            ))}
          </ul>
        </details>
      )}
    </section>
  )
}
