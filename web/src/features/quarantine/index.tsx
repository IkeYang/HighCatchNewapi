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
import { Pause, Play, Plus, RefreshCw } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ErrorState } from '@/components/error-state'
import { SectionPageLayout } from '@/components/layout'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { setSchedulerConfig } from '@/features/scheduler/api'
import { ProbeModelSettings } from '@/features/scheduler/components/probe-model-settings'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  hasPermission,
} from '@/lib/admin-permissions'
import { useAuthStore } from '@/stores/auth-store'

import { getQuarantine } from './api'
import { AddUpstreamDialog } from './components/add-upstream-dialog'
import { ReviewGallery } from './components/review-gallery'
import { UpstreamList } from './components/upstream-list'
import type { QuarantineList } from './types'

export function Quarantine() {
  const { t } = useTranslation()
  const client = useQueryClient()
  const user = useAuthStore((state) => state.auth.user)
  const [adding, setAdding] = useState(false)
  const [autoRefresh, setAutoRefresh] = useState(true)
  const [selectedId, setSelectedId] = useState<number | null>(null)
  const [movedOutIds, setMovedOutIds] = useState<ReadonlySet<number>>(
    () => new Set()
  )
  const canManage = hasPermission(
    user,
    ADMIN_PERMISSION_RESOURCES.CHANNEL,
    ADMIN_PERMISSION_ACTIONS.SENSITIVE_WRITE
  )
  const canOperate = hasPermission(
    user,
    ADMIN_PERMISSION_RESOURCES.CHANNEL,
    ADMIN_PERMISSION_ACTIONS.OPERATE
  )
  const query = useQuery({
    queryKey: ['quarantine', user?.id, 'list'],
    queryFn: ({ signal }) => getQuarantine(signal),
    refetchInterval: autoRefresh ? 5000 : false,
    retry: false,
    meta: { errorToast: false },
  })
  const data = query.data
  // A completed transfer cannot reappear through a late list response. A later
  // return to quarantine receives a new review ID from the server.
  const activeItems =
    data?.items.filter(
      (item) => item.status !== 'approved' && !movedOutIds.has(item.id)
    ) ?? []
  const selected =
    activeItems.find((item) => item.id === selectedId) ?? activeItems[0]
  return (
    <SectionPageLayout stackActionsOnMobile>
      <SectionPageLayout.Title>
        {t('Upstream quarantine')}
      </SectionPageLayout.Title>
      <SectionPageLayout.Actions>
        <Button size='sm' variant='outline' render={<Link to='/scheduler' />}>
          {t('Scheduling workbench')}
        </Button>
        <Button
          size='sm'
          variant='outline'
          aria-pressed={!autoRefresh}
          onClick={() => setAutoRefresh((value) => !value)}
        >
          {autoRefresh ? (
            <Pause aria-hidden='true' />
          ) : (
            <Play aria-hidden='true' />
          )}
          {autoRefresh ? t('Pause refresh') : t('Resume refresh')}
        </Button>
        <Button
          size='sm'
          variant='outline'
          disabled={query.isFetching}
          onClick={() =>
            void client.invalidateQueries({ queryKey: ['quarantine'] })
          }
        >
          <RefreshCw aria-hidden='true' />
          {t('Refresh')}
        </Button>
        <Button
          size='sm'
          disabled={!canManage || query.isError}
          onClick={() => setAdding(true)}
        >
          <Plus aria-hidden='true' />
          {t('Add upstream')}
        </Button>
      </SectionPageLayout.Actions>
      <SectionPageLayout.Content>
        {!data && query.isPending && (
          <LoadingState message={t('Loading quarantined upstreams...')} />
        )}
        {!data && query.isError && (
          <ErrorState
            title={t('Could not load quarantined upstreams')}
            onRetry={() => void query.refetch()}
          />
        )}
        {data && (
          <div className='space-y-5 pb-4'>
            <div className='bg-muted/20 space-y-3 rounded-xl border p-4'>
              <div className='flex flex-wrap items-center gap-2'>
                <Badge>{t('Manual admission only')}</Badge>
                <Badge variant='outline'>
                  {t('Every {{minutes}} minutes', {
                    minutes: data.interval_minutes,
                  })}
                </Badge>
                <Badge variant='outline'>{t('Reasoning effort: low')}</Badge>
              </div>
              <p className='text-sm'>
                {t(
                  'New upstreams stay outside the production pool. Review their generated results, then explicitly approve admission.'
                )}
              </p>
              <p className='text-muted-foreground text-xs'>
                {t('All review times are shown in Beijing time.')}
              </p>
              <p className='text-muted-foreground text-xs'>
                {t(
                  'Background tasks can incur upstream costs. They never charge customers or enter customer cache metrics.'
                )}
              </p>
              <details className='text-xs'>
                <summary className='cursor-pointer font-medium'>
                  {t('Review task and retention')}
                </summary>
                <p className='mt-2 break-words whitespace-pre-wrap'>
                  {data.prompt}
                </p>
                <p className='text-muted-foreground mt-2'>
                  {t(
                    'Retains up to {{count}} results per upstream. Older results may be removed when storage reaches its limit.',
                    { count: data.retained_results_per_upstream }
                  )}
                </p>
              </details>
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
            {!canManage && (
              <p className='text-muted-foreground text-xs'>
                {t(
                  'Channel sensitive-write permission is required to add, import, delete or admit upstreams.'
                )}
              </p>
            )}
            <ProbeModelSettings
              models={data.probe_models ?? ['gpt-6-astra']}
              userId={user?.id}
              disabled={!canOperate || query.isError}
              onSave={async (models) => {
                await setSchedulerConfig({ probe_models: models })
                client.setQueryData<QuarantineList>(
                  ['quarantine', user?.id, 'list'],
                  (current) =>
                    current ? { ...current, probe_models: models } : current
                )
                await Promise.all([
                  client.invalidateQueries({ queryKey: ['scheduler'] }),
                  client.invalidateQueries({ queryKey: ['quarantine'] }),
                ])
              }}
            />
            <UpstreamList
              items={activeItems}
              selectedId={selected?.id}
              onSelect={setSelectedId}
            />
            {selected && (
              <ReviewGallery
                key={selected.id}
                upstreamId={selected.id}
                userId={user?.id}
                canManage={canManage && !query.isError}
                canOperate={canOperate && !query.isError}
                autoRefresh={autoRefresh}
                onRemoved={(id) => {
                  setMovedOutIds((previous) => new Set(previous).add(id))
                  setSelectedId((previous) =>
                    previous === id ? null : previous
                  )
                }}
              />
            )}
          </div>
        )}
        {adding && (
          <AddUpstreamDialog
            canAdd={canManage && !query.isError}
            probeModels={data?.probe_models ?? ['gpt-6-astra']}
            onClose={() => setAdding(false)}
            onAdded={(upstream) => {
              setAdding(false)
              setSelectedId(upstream.id)
              toast.success(t('Upstream added to quarantine'))
              void client.invalidateQueries({ queryKey: ['quarantine'] })
            }}
          />
        )}
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
