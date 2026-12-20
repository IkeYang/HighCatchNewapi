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
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { CopyButton } from '@/components/copy-button'
import { Dialog } from '@/components/dialog'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'

import {
  approveQuarantineUpstream,
  deleteQuarantineUpstream,
  getQuarantineResults,
  setQuarantinePaused,
} from '../api'
import { formatQuarantineTime } from '../lib/time'
import type {
  QuarantineList,
  QuarantineResult,
  QuarantineResults,
} from '../types'
import { EditUpstreamDialog } from './edit-upstream-dialog'
import { HtmlPreview } from './html-preview'
import { ResultCard } from './result-card'

type ReviewAction =
  | { kind: 'approve'; resultId: string }
  | { kind: 'delete' | 'delete_source' | 'pause' | 'resume' }
export function ReviewGallery(props: {
  upstreamId: number
  userId?: number
  canManage: boolean
  canOperate: boolean
  autoRefresh: boolean
  onRemoved?: (id: number) => void
}) {
  const { t, i18n } = useTranslation()
  const client = useQueryClient()
  const [page, setPage] = useState(1)
  const [inspecting, setInspecting] = useState<QuarantineResult | null>(null)
  const [showSource, setShowSource] = useState(false)
  const [confirmation, setConfirmation] = useState<ReviewAction | null>(null)
  const [editing, setEditing] = useState(false)
  const query = useQuery({
    queryKey: ['quarantine', props.userId, 'results', props.upstreamId, page],
    queryFn: ({ signal }) =>
      getQuarantineResults(props.upstreamId, page, signal),
    refetchInterval: props.autoRefresh && !editing ? 5000 : false,
    retry: false,
    gcTime: 0,
    meta: { errorToast: false },
  })
  const mutation = useMutation({
    mutationFn: (action: ReviewAction) => {
      if (action.kind === 'approve') {
        return approveQuarantineUpstream(props.upstreamId, action.resultId)
      }
      if (action.kind === 'delete') {
        return deleteQuarantineUpstream(props.upstreamId)
      }
      if (action.kind === 'delete_source') {
        return deleteQuarantineUpstream(props.upstreamId, true)
      }
      return setQuarantinePaused(props.upstreamId, action.kind === 'pause')
    },
    meta: { errorToast: false },
    onSuccess: async (_data, action) => {
      setConfirmation(null)
      if (
        action.kind === 'approve' ||
        action.kind === 'delete' ||
        action.kind === 'delete_source'
      ) {
        const listKey = ['quarantine', props.userId, 'list']
        await client.cancelQueries({ queryKey: listKey, exact: true })
        client.setQueryData<QuarantineList>(listKey, (previous) =>
          previous
            ? {
                ...previous,
                items: previous.items.filter(
                  (item) => item.id !== props.upstreamId
                ),
              }
            : previous
        )
        props.onRemoved?.(props.upstreamId)
      }
      toast.success(
        action.kind === 'approve'
          ? t('Upstream admitted to production')
          : t('Quarantine updated')
      )
      await Promise.all([
        client.invalidateQueries({ queryKey: ['quarantine'] }),
        client.invalidateQueries({ queryKey: ['scheduler'] }),
        client.invalidateQueries({ queryKey: ['channels'] }),
      ])
    },
  })
  const data = query.data
  if (!data && query.isPending) {
    return <LoadingState message={t('Loading review results...')} />
  }
  if (!data) {
    return (
      <ErrorState
        title={t('Could not load review results')}
        onRetry={() => void query.refetch()}
      />
    )
  }
  const upstream = data.upstream
  const isolated = upstream.status === 'pending' || upstream.status === 'paused'
  const busy = mutation.isPending || query.isError
  const monitoringUnsupported =
    upstream.monitoring_unavailable_reason === 'probe_protocol_unsupported' ||
    upstream.monitoring_unavailable_reason === 'multikey_requires_split'
  const canApprove =
    props.canManage &&
    !busy &&
    isolated &&
    !upstream.in_flight &&
    upstream.can_approve
  const canDeleteSource =
    isolated &&
    Boolean(upstream.can_delete_source) &&
    Boolean(upstream.source_channel_id) &&
    !upstream.source_missing
  const latestResultId = upstream.last_result?.id
  const confirmingResult =
    confirmation?.kind === 'approve'
      ? data.results.find((result) => result.id === confirmation.resultId)
      : undefined
  const approvalStillValid =
    canApprove &&
    confirmingResult?.success &&
    Boolean(confirmingResult.html) &&
    (confirmingResult.can_approve === true ||
      (confirmingResult.can_approve === undefined &&
        confirmingResult.id === latestResultId &&
        upstream.last_result?.can_approve !== false))
  const pages = Math.max(1, Math.ceil(data.total / data.size))
  const deletingHistory = upstream.status === 'approved'
  let emptyDescription = t('Turn on monitoring to start review tasks.')
  if (upstream.probe_models?.length === 0) {
    emptyDescription = t(
      'Automatic review is waiting for an eligible model in the shared probe selection.'
    )
  } else if (upstream.monitoring_enabled) {
    emptyDescription = t(
      'The first task is queued. Later tasks run every 30 minutes.'
    )
  }
  let confirmTitle = t('Delete {{name}} and its review history?', {
    name: upstream.name,
  })
  let confirmDescription = t(
    'This permanently removes the quarantined upstream and its retained results.'
  )
  let confirmText = t('Delete upstream')
  let confirmDisabled = !props.canManage || busy || !upstream.can_delete
  if (deletingHistory) {
    confirmDescription = t(
      'This removes only review history. The production channel remains unchanged.'
    )
    confirmText = t('Delete review history')
  }
  if (confirmation?.kind === 'delete_source') {
    confirmTitle = t('Delete quarantined account and its original channel?')
    confirmDescription = t(
      'This permanently deletes original channel #{{id}}, this quarantined account and all retained review results. It cannot be undone.',
      { id: upstream.source_channel_id }
    )
    confirmText = t('Permanently delete both')
    confirmDisabled = !props.canManage || busy || !canDeleteSource
  }
  if (confirmation?.kind === 'approve') {
    confirmTitle = t('Admit {{name}} to production?', { name: upstream.name })
    confirmDescription = t(
      'Your approval stops quarantine monitoring and allows this upstream to receive user requests in its target groups.'
    )
    confirmText = t('Confirm admission')
    confirmDisabled = !approvalStillValid
  }

  return (
    <section
      aria-label={t('Upstream review gallery')}
      className='space-y-4 rounded-xl border p-4 sm:p-5'
    >
      <div className='flex flex-wrap items-start justify-between gap-4'>
        <div className='min-w-0'>
          <h2 className='text-lg font-semibold break-all'>{upstream.name}</h2>
          <p className='text-muted-foreground mt-1 text-xs break-all'>
            {upstream.groups.join(' · ')} · {t('Reasoning effort: low')}
          </p>
          {upstream.source_channel_id && !upstream.source_missing && (
            <p className='text-muted-foreground mt-1 text-xs'>
              {t('Original channel #{{id}} is preserved during quarantine.', {
                id: upstream.source_channel_id,
              })}
            </p>
          )}
        </div>
        <div className='flex flex-wrap items-center gap-4'>
          {props.canManage && isolated && (
            <Button
              variant='outline'
              size='sm'
              disabled={busy || upstream.source_missing}
              onClick={() => setEditing(true)}
            >
              {t('Edit account')}
            </Button>
          )}
          {isolated && (
            <div className='flex items-center gap-2'>
              <Switch
                id={`quarantine-monitoring-${upstream.id}`}
                checked={upstream.monitoring_enabled}
                disabled={
                  !props.canOperate ||
                  busy ||
                  monitoringUnsupported ||
                  upstream.source_missing
                }
                onCheckedChange={(checked) =>
                  mutation.mutate({ kind: checked ? 'resume' : 'pause' })
                }
              />
              <Label htmlFor={`quarantine-monitoring-${upstream.id}`}>
                {t('Background monitoring')}
              </Label>
            </div>
          )}
          {upstream.can_delete && (
            <Button
              variant='outline'
              size='sm'
              disabled={!props.canManage || busy}
              onClick={() => {
                mutation.reset()
                setConfirmation({ kind: 'delete' })
              }}
            >
              {upstream.status === 'approved'
                ? t('Delete review history')
                : t('Delete upstream')}
            </Button>
          )}
          {canDeleteSource && (
            <Button
              variant='outline'
              size='sm'
              disabled={!props.canManage || busy}
              onClick={() => {
                mutation.reset()
                setConfirmation({ kind: 'delete_source' })
              }}
            >
              {t('Delete account and original channel')}
            </Button>
          )}
        </div>
      </div>
      {query.isError && (
        <Alert variant='destructive'>
          <AlertDescription>
            {t(
              'Refresh failed. Showing saved results; review actions are disabled until refresh succeeds.'
            )}
          </AlertDescription>
        </Alert>
      )}
      {mutation.isError && (
        <Alert variant='destructive'>
          <AlertDescription>
            {t(
              'Operation was not saved. Refresh to check the current result and permissions, then retry.'
            )}
          </AlertDescription>
        </Alert>
      )}
      <div className='bg-muted/40 space-y-1 rounded-lg p-3 text-xs'>
        <p>
          {t(
            'Monitoring is independent of admission. Turning it on never sends customer traffic.'
          )}
        </p>
        <p className='break-words'>
          {t('Eligible selected models: {{models}}', {
            models:
              (upstream.probe_models ?? ['gpt-6-astra']).join(', ') ||
              t('None'),
          })}
        </p>
        {upstream.probe_models?.length === 0 && (
          <p role='status'>
            {t(
              'No selected model is available for this upstream. Check the shared probe selection and sync upstream models.'
            )}
          </p>
        )}
        {upstream.monitoring_unavailable_reason === 'probe_selection_empty' && (
          <p>
            {t(
              'Automatic probes are paused because the shared model selection is empty.'
            )}
          </p>
        )}
        {!!upstream.unsupported_probe_models?.length && (
          <p className='break-words'>
            {t(
              'Skipped because low-reasoning text probes are unsupported: {{models}}',
              { models: upstream.unsupported_probe_models.join(', ') }
            )}
          </p>
        )}
        {!!upstream.model_schedule?.length && (
          <details>
            <summary className='cursor-pointer'>
              {t('Per-model probe schedule')}
            </summary>
            <ul className='mt-2 space-y-1'>
              {upstream.model_schedule.map((schedule) => (
                <li key={schedule.model} className='break-words'>
                  {schedule.model} ·{' '}
                  {t('Next review: {{time}}', {
                    time: schedule.next_probe_at
                      ? formatQuarantineTime(
                          schedule.next_probe_at,
                          i18n.resolvedLanguage || i18n.language
                        )
                      : t('Queued'),
                  })}
                </li>
              ))}
            </ul>
          </details>
        )}
        {upstream.in_flight && (
          <p className='font-medium' role='status'>
            {t('Review task running. Wait for completion before approving.')}
          </p>
        )}
        {upstream.status === 'pending' &&
          upstream.probe_models?.length !== 0 && (
            <p>
              {t('Next review: {{time}}', {
                time: upstream.next_probe_at
                  ? formatQuarantineTime(
                      upstream.next_probe_at,
                      i18n.resolvedLanguage || i18n.language
                    )
                  : t('Queued'),
              })}
            </p>
          )}
        {upstream.status === 'paused' && (
          <p>{t('Monitoring is off. This upstream remains isolated.')}</p>
        )}
        {upstream.status === 'importing' && (
          <p>{t('Moving into quarantine')}</p>
        )}
        {upstream.source_missing && (
          <p>
            {t(
              'The original channel was deleted. This review entry cannot be admitted.'
            )}
          </p>
        )}
        {(upstream.monitoring_unavailable_reason ===
          'probe_model_unavailable' ||
          upstream.monitoring_unavailable_reason ===
            'probe_selected_models_unavailable') && (
          <p>
            {t(
              'Monitoring is unavailable: none of the selected probe models is available on this upstream. It remains isolated.'
            )}
          </p>
        )}
        {upstream.monitoring_unavailable_reason === 'probe_low_unsupported' && (
          <p>
            {t(
              'Automatic probes skipped: this route cannot send a low-reasoning text probe'
            )}
          </p>
        )}
        {upstream.monitoring_unavailable_reason ===
          'probe_protocol_unsupported' && (
          <p>
            {t(
              'Monitoring is unavailable: this review task requires an OpenAI-compatible Responses or Chat Completions channel. It remains isolated.'
            )}
          </p>
        )}
        {upstream.monitoring_unavailable_reason ===
          'multikey_requires_split' && (
          <p>
            {t(
              'Monitoring is unavailable: split this multi-key channel into individual accounts before review. It remains isolated.'
            )}
          </p>
        )}
        {upstream.status === 'admitting' && <p>{t('Approval in progress')}</p>}
        {upstream.status === 'approved' && (
          <p className='font-medium'>
            {t('Admitted to production')} ·{' '}
            {t('Production channel #{{id}}', { id: upstream.channel_id })}
          </p>
        )}
        <p className='text-muted-foreground'>
          {t(
            'Previews support HTML, CSS and SVG animation. Scripts and network access are disabled; JavaScript-only output may appear blank. Inspect original source when needed.'
          )}
        </p>
        {isolated && !upstream.can_approve && !upstream.in_flight && (
          <p>
            {t(
              'Admission requires a selected model’s latest successful HTML result for the current upstream configuration and probe policy.'
            )}
          </p>
        )}
      </div>
      {!data.results.length && (
        <EmptyState
          title={t('No review results yet')}
          description={emptyDescription}
          className='min-h-48'
        />
      )}
      <div className='grid gap-4 md:grid-cols-2 xl:grid-cols-3'>
        {data.results.map((result) => (
          <ResultCard
            key={result.id}
            result={result}
            latest={result.id === latestResultId}
            canApprove={
              canApprove &&
              result.success &&
              Boolean(result.html) &&
              (result.can_approve === true ||
                (result.can_approve === undefined &&
                  result.id === latestResultId))
            }
            onInspect={() => {
              setInspecting(result)
              setShowSource(false)
            }}
            onApprove={() => {
              mutation.reset()
              setConfirmation({ kind: 'approve', resultId: result.id })
            }}
          />
        ))}
      </div>
      {data.total > 0 && (
        <nav
          aria-label={t('Review result pages')}
          className='flex flex-wrap items-center justify-between gap-3'
        >
          <p className='text-muted-foreground text-xs'>
            {t('Page {{page}} of {{pages}} · {{total}} results', {
              page: data.page,
              pages,
              total: data.total,
            })}
          </p>
          <div className='flex gap-2'>
            <Button
              variant='outline'
              size='sm'
              disabled={page <= 1 || query.isFetching}
              onClick={() => setPage((value) => Math.max(1, value - 1))}
            >
              {t('Previous')}
            </Button>
            <Button
              variant='outline'
              size='sm'
              disabled={page >= pages || query.isFetching}
              onClick={() => setPage((value) => value + 1)}
            >
              {t('Next')}
            </Button>
          </div>
        </nav>
      )}
      {inspecting && (
        <Dialog
          open
          onOpenChange={(open) => {
            if (!open) setInspecting(null)
          }}
          title={t('Review result {{time}}', {
            time: formatQuarantineTime(
              inspecting.timestamp,
              i18n.resolvedLanguage || i18n.language
            ),
          })}
          description={t(
            'Inspect the generated output before deciding whether this upstream belongs in production.'
          )}
          contentClassName='sm:max-w-5xl'
          footer={
            <>
              <CopyButton
                value={inspecting.html ?? ''}
                size='sm'
                variant='outline'
                aria-label={t('Copy original HTML')}
              >
                {t('Copy original HTML')}
              </CopyButton>
              <Button
                variant='outline'
                onClick={() => setShowSource((value) => !value)}
              >
                {showSource ? t('Show preview') : t('Show original source')}
              </Button>
              <Button onClick={() => setInspecting(null)}>{t('Close')}</Button>
            </>
          }
        >
          <p className='mb-2 text-sm font-medium break-all'>
            {t('Probe model: {{model}} · low', {
              model: inspecting.model || 'gpt-6-astra',
            })}
          </p>
          <p className='text-muted-foreground mb-3 text-xs'>
            {t(
              'Previews support HTML, CSS and SVG animation. Scripts and network access are disabled; JavaScript-only output may appear blank. Inspect original source when needed.'
            )}
          </p>
          {showSource ? (
            <pre
              tabIndex={0}
              aria-label={t('Original HTML source')}
              className='bg-muted/30 max-h-[60vh] overflow-auto rounded-lg border p-4 text-xs break-all whitespace-pre-wrap'
            >
              {inspecting.html}
            </pre>
          ) : (
            <HtmlPreview
              html={inspecting.html ?? ''}
              title={t('Expanded restricted HTML preview')}
              expanded
            />
          )}
        </Dialog>
      )}
      {editing && props.canManage && isolated && !upstream.source_missing && (
        <EditUpstreamDialog
          upstreamId={props.upstreamId}
          userId={props.userId}
          canManage={props.canManage && !busy}
          onClose={() => setEditing(false)}
          onSaved={async (saved) => {
            await client.cancelQueries({ queryKey: ['quarantine'] })
            setConfirmation(null)
            setInspecting(null)
            setPage(1)
            client.setQueriesData<QuarantineResults>(
              {
                queryKey: [
                  'quarantine',
                  props.userId,
                  'results',
                  props.upstreamId,
                ],
              },
              (previous) =>
                previous
                  ? {
                      ...previous,
                      upstream: { ...saved, can_approve: false },
                      results: previous.results.map((item) => ({
                        ...item,
                        can_approve: false,
                      })),
                    }
                  : previous
            )
            client.setQueryData<QuarantineList>(
              ['quarantine', props.userId, 'list'],
              (previous) =>
                previous
                  ? {
                      ...previous,
                      items: previous.items.map((item) =>
                        item.id === saved.id ? saved : item
                      ),
                    }
                  : previous
            )
            setEditing(false)
            toast.success(t('Account configuration saved'))
            await Promise.all([
              client.invalidateQueries({ queryKey: ['quarantine'] }),
              client.invalidateQueries({ queryKey: ['scheduler'] }),
              client.invalidateQueries({ queryKey: ['channels'] }),
              client.invalidateQueries({ queryKey: ['probe-model-catalog'] }),
            ])
          }}
        />
      )}
      {confirmation && (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open && !mutation.isPending) setConfirmation(null)
          }}
          title={confirmTitle}
          desc={confirmDescription}
          confirmText={confirmText}
          destructive={
            confirmation.kind === 'delete' ||
            confirmation.kind === 'delete_source'
          }
          isLoading={mutation.isPending}
          disabled={confirmDisabled}
          handleConfirm={() => {
            if (confirmation.kind === 'approve' && !approvalStillValid) return
            if (
              confirmation.kind === 'delete' &&
              (!props.canManage || busy || !upstream.can_delete)
            ) {
              return
            }
            if (
              confirmation.kind === 'delete_source' &&
              (!props.canManage || busy || !canDeleteSource)
            ) {
              return
            }
            mutation.mutate(confirmation)
          }}
        >
          {confirmation.kind === 'approve' && (
            <p className='text-sm'>
              {t('Probe model: {{model}} · low', {
                model:
                  data.results.find(
                    (result) => result.id === confirmation.resultId
                  )?.model ||
                  upstream.last_result?.model ||
                  'gpt-6-astra',
              })}
            </p>
          )}
          {confirmation.kind === 'approve' && !upstream.source_channel_id && (
            <p className='text-muted-foreground text-xs'>
              {t(
                'Only the reviewed result model is admitted for a new upstream. Other selected models are not certified by this result.'
              )}
            </p>
          )}
          {confirmation.kind === 'approve' && !approvalStillValid && (
            <p role='status' className='text-destructive text-sm'>
              {t(
                'The latest result or upstream state changed. Refresh and review it before approving.'
              )}
            </p>
          )}
        </ConfirmDialog>
      )}
    </section>
  )
}
