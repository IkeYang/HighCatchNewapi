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
import { Link, useNavigate } from '@tanstack/react-router'
import { Pause, Play, RefreshCw } from 'lucide-react'
import { lazy, Suspense, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ErrorState } from '@/components/error-state'
import { SectionPageLayout } from '@/components/layout'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { MoveToQuarantineDialog } from '@/features/quarantine/components/move-to-quarantine-dialog'
import { useStatus } from '@/hooks/use-status'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  hasPermission,
} from '@/lib/admin-permissions'
import { formatTimestamp } from '@/lib/format'
import { Route } from '@/routes/_authenticated/scheduler'
import { useAuthStore } from '@/stores/auth-store'

import { getScheduler, setSchedulerConfig } from './api'
import { AffinityRetrySettings } from './components/affinity-retry-settings'
import { ChannelPolicyDialog } from './components/channel-policy-dialog'
import { CircuitBreakerSettings } from './components/circuit-breaker-settings'
import { HealthObservation } from './components/health-observation'
import { HighCachePoolSettings } from './components/high-cache-pool-settings'
import { ProbeModelSettings } from './components/probe-model-settings'
import { RateStatistics } from './components/rate-statistics'
import { RecoverySettings } from './components/recovery-settings'
import { RouteVisualization } from './components/route-visualization'
import { SchedulerChannels } from './components/scheduler-channels'
import { SchedulerHistory } from './components/scheduler-history'
import { SchedulerSummary } from './components/scheduler-summary'
import { schedulerLabel } from './lib/labels'
import type { SchedulerChannel, SchedulerMode } from './types'

const PoolWorkbench = lazy(() => import('./pools'))

export function Scheduler() {
  const search = Route.useSearch()
  const { status } = useStatus()
  const navigate = useNavigate()
  const views = new Set([
    'overview',
    'pools',
    'health-observation',
    'rate-statistics',
  ])
  const view = views.has(search.view ?? '') ? search.view : 'overview'
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const user = useAuthStore((state) => state.auth.user)
  const canOperate = hasPermission(
    user,
    ADMIN_PERMISSION_RESOURCES.CHANNEL,
    ADMIN_PERMISSION_ACTIONS.OPERATE
  )
  const canQuarantine = hasPermission(
    user,
    ADMIN_PERMISSION_RESOURCES.CHANNEL,
    ADMIN_PERMISSION_ACTIONS.SENSITIVE_WRITE
  )
  const [autoRefresh, setAutoRefresh] = useState(true)
  const [draftMode, setDraftMode] = useState<SchedulerMode | null>(null)
  const [editingChannel, setEditingChannel] = useState<SchedulerChannel | null>(
    null
  )
  const [quarantiningChannel, setQuarantiningChannel] =
    useState<SchedulerChannel | null>(null)
  const query = useQuery({
    queryKey: ['scheduler', user?.id, 'snapshot'],
    queryFn: ({ signal }) => getScheduler(signal),
    refetchInterval: autoRefresh ? 5000 : false,
    retry: false,
    meta: { errorToast: false },
  })
  const mutation = useMutation({
    mutationFn: setSchedulerConfig,
    onSuccess: async () => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['scheduler'] }),
        queryClient.invalidateQueries({ queryKey: ['quarantine'] }),
      ])
    },
  })
  const snapshot = query.data
  const config = snapshot?.config ?? snapshot
  const selectedMode = draftMode ?? snapshot?.mode ?? 'observe'
  const modes: SchedulerMode[] = ['observe', 'auto', 'manual']
  const modeDescriptions: Record<SchedulerMode, string> = {
    observe: status?.v7_readiness
      ? t('Observation disables new dispatch for every fixed-group key.')
      : t(
          'Observation records actual outcomes while native routing remains in control.'
        ),
    auto: t(
      'Automatic mode keeps healthy sessions, checks capacity, then selects the lowest eligible procurement rate.'
    ),
    manual: t(
      'Manual mode follows channel priorities and weights while enforcing health and capacity limits.'
    ),
  }

  return (
    <SectionPageLayout stackActionsOnMobile>
      <SectionPageLayout.Title>
        {t('Scheduling workbench')}
      </SectionPageLayout.Title>
      <SectionPageLayout.Actions>
        <Button size='sm' variant='outline' render={<Link to='/quarantine' />}>
          {t('Upstream quarantine')}
        </Button>
        <Button size='sm' variant='outline' render={<Link to='/channels' />}>
          {t('Manage channels')}
        </Button>
        <Button
          size='sm'
          variant='outline'
          aria-pressed={!autoRefresh}
          onClick={() => setAutoRefresh((previous) => !previous)}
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
            void queryClient.invalidateQueries({ queryKey: ['scheduler'] })
          }
        >
          <RefreshCw aria-hidden='true' />
          {t('Refresh')}
        </Button>
      </SectionPageLayout.Actions>
      <SectionPageLayout.Content>
        {!snapshot && query.isPending && (
          <LoadingState message={t('Loading scheduler...')} />
        )}
        {!snapshot && query.isError && (
          <ErrorState
            title={t('Failed to load scheduler')}
            onRetry={() => void query.refetch()}
          />
        )}
        {snapshot && (
          <div className='space-y-6 pb-4'>
            {search.view && !views.has(search.view) && (
              <Alert variant='destructive'>
                <AlertDescription>
                  {t('Invalid scheduling view')}
                </AlertDescription>
              </Alert>
            )}
            <Tabs
              value={view}
              onValueChange={(next) => {
                if (typeof next === 'string') {
                  void navigate({ to: '/scheduler', search: { view: next } })
                }
              }}
              className='min-w-0 gap-4'
            >
              <TabsList
                className='h-auto max-w-full flex-wrap justify-start'
                aria-label={t('Scheduling views')}
              >
                <TabsTrigger value='overview'>
                  {t('Scheduling overview')}
                </TabsTrigger>
                <TabsTrigger value='pools'>{t('Routing pools')}</TabsTrigger>
                <TabsTrigger value='health-observation'>
                  {t('Scheduling pool health observation')}
                </TabsTrigger>
                <TabsTrigger value='rate-statistics'>
                  {t('Approximate rate statistics')}
                </TabsTrigger>
              </TabsList>
              <TabsContent value='pools' className='min-w-0'>
                <Suspense
                  fallback={
                    <LoadingState message={t('Loading scheduler...')} />
                  }
                >
                  <PoolWorkbench
                    native={snapshot}
                    userId={user?.id}
                    canOperate={canOperate && !query.isError}
                    sensitive={canQuarantine && !query.isError}
                    refresh={autoRefresh}
                  />
                </Suspense>
              </TabsContent>
              <TabsContent value='overview' className='space-y-6'>
                <Collapsible>
                  <CollapsibleTrigger
                    render={<Button size='sm' variant='outline' />}
                  >
                    {t('Original scheduler settings')}
                  </CollapsibleTrigger>
                  <CollapsibleContent className='mt-3 flex flex-col gap-4'>
                    <div className='rounded-xl border p-4'>
                      <div className='flex flex-wrap items-end justify-between gap-3'>
                        <div className='space-y-2'>
                          <Label htmlFor='scheduler-global-mode'>
                            {t('Scheduling mode')}
                          </Label>
                          <div className='flex flex-wrap items-center gap-2'>
                            <Select
                              value={selectedMode}
                              onValueChange={(value) => {
                                if (
                                  value === 'observe' ||
                                  value === 'auto' ||
                                  value === 'manual'
                                ) {
                                  setDraftMode(value)
                                }
                              }}
                              items={modes.map((value) => ({
                                value,
                                label: schedulerLabel(value, t),
                              }))}
                              disabled={
                                !canOperate ||
                                mutation.isPending ||
                                query.isError
                              }
                            >
                              <SelectTrigger
                                id='scheduler-global-mode'
                                className='w-52'
                              >
                                <SelectValue />
                              </SelectTrigger>
                              <SelectContent>
                                {modes.map((value) => (
                                  <SelectItem key={value} value={value}>
                                    {schedulerLabel(value, t)}
                                  </SelectItem>
                                ))}
                              </SelectContent>
                            </Select>
                            <Button
                              size='sm'
                              disabled={
                                !canOperate ||
                                mutation.isPending ||
                                selectedMode === snapshot.mode ||
                                query.isError
                              }
                              onClick={() =>
                                mutation.mutate(
                                  { mode: selectedMode },
                                  {
                                    onSuccess: () => {
                                      setDraftMode(null)
                                      toast.success(t('Scheduling mode saved'))
                                    },
                                  }
                                )
                              }
                            >
                              {mutation.isPending
                                ? t('Saving...')
                                : t('Apply mode')}
                            </Button>
                            <Badge variant='outline'>
                              {t('Active: {{mode}}', {
                                mode: schedulerLabel(snapshot.mode, t),
                              })}
                            </Badge>
                          </div>
                        </div>
                        <div className='text-muted-foreground space-y-1 text-xs'>
                          <p aria-live='polite'>
                            {autoRefresh
                              ? t('Refreshes every 5 seconds')
                              : t('Refresh paused; routing continues')}
                          </p>
                          <p>
                            {t('Last refreshed: {{time}}', {
                              time: formatTimestamp(query.dataUpdatedAt / 1000),
                            })}
                          </p>
                          <p>
                            {t('Policy revision {{version}} · {{time}}', {
                              version: snapshot.version,
                              time: formatTimestamp(snapshot.last_updated),
                            })}
                          </p>
                        </div>
                      </div>
                      <p className='text-muted-foreground mt-3 text-sm'>
                        {modeDescriptions[selectedMode]}
                      </p>
                      {!canOperate && (
                        <p className='text-muted-foreground mt-2 text-xs'>
                          {t(
                            'Read-only access. Channel operation permission is required to change policies.'
                          )}
                        </p>
                      )}
                      <CircuitBreakerSettings
                        settings={{
                          consecutive_failure_threshold:
                            config?.consecutive_failure_threshold ?? 3,
                          error_rate_window: config?.error_rate_window ?? 20,
                          error_rate_threshold_percent:
                            config?.error_rate_threshold_percent ?? 50,
                          idle_probe_failure_threshold:
                            config?.idle_probe_failure_threshold ?? 3,
                        }}
                        disabled={
                          !canOperate || mutation.isPending || query.isError
                        }
                        onSave={(settings) => mutation.mutateAsync(settings)}
                      />
                      <AffinityRetrySettings
                        retries={config?.affinity_retry_limit ?? 10}
                        disabled={
                          !canOperate || mutation.isPending || query.isError
                        }
                        onSave={(retries) =>
                          mutation.mutateAsync({
                            affinity_retry_limit: retries,
                          })
                        }
                      />
                      <RecoverySettings
                        minutes={config?.peak_recovery_interval_minutes ?? 30}
                        firstEventSeconds={
                          config?.first_event_timeout_seconds ?? 60
                        }
                        disabled={
                          !canOperate || mutation.isPending || query.isError
                        }
                        onSave={(minutes) =>
                          mutation.mutateAsync({
                            peak_recovery_interval_minutes: minutes,
                          })
                        }
                        onSaveFirstEvent={(seconds) =>
                          mutation.mutateAsync({
                            first_event_timeout_seconds: seconds,
                          })
                        }
                      />
                    </div>
                    {query.isError && (
                      <Alert variant='destructive'>
                        <AlertDescription>
                          {t(
                            'Refresh failed. Showing the last received snapshot; editing is disabled until refresh succeeds.'
                          )}
                        </AlertDescription>
                      </Alert>
                    )}
                    {mutation.isError && (
                      <Alert variant='destructive'>
                        <AlertDescription>
                          {t(
                            'Scheduling configuration was not saved. Your entries are retained; retry when ready.'
                          )}
                        </AlertDescription>
                      </Alert>
                    )}
                    {snapshot.storage_error && (
                      <Alert variant='destructive'>
                        <AlertDescription>
                          {t(
                            'Scheduler persistence is unavailable. Check server storage before changing policies.'
                          )}
                        </AlertDescription>
                      </Alert>
                    )}
                    <HighCachePoolSettings
                      config={config?.high_cache_pool}
                      channels={snapshot.channels}
                      disabled={
                        !canOperate || mutation.isPending || query.isError
                      }
                      onSave={(highCachePool) =>
                        mutation.mutateAsync({ high_cache_pool: highCachePool })
                      }
                    />
                    {status?.scheduler_probes_disabled ? (
                      <p className='text-muted-foreground text-sm'>
                        {t('Paid probes are disabled on this instance.')}
                      </p>
                    ) : (
                      <ProbeModelSettings
                        models={
                          snapshot.probe_policy?.models ??
                          snapshot.config?.probe_models ??
                          snapshot.probe_models ?? ['gpt-6-astra']
                        }
                        userId={user?.id}
                        disabled={
                          !canOperate || mutation.isPending || query.isError
                        }
                        onSave={(models) =>
                          mutation.mutateAsync({ probe_models: models })
                        }
                      />
                    )}
                  </CollapsibleContent>
                </Collapsible>
                <SchedulerSummary summary={snapshot.summary} />
                <p className='text-muted-foreground text-xs'>
                  {t(
                    'Metrics are cumulative recorded attempts for current channels, not a fixed time window or final user success rate. Cached input ratio is token-weighted; no samples are shown as a dash.'
                  )}{' '}
                  {t(
                    'Only upstream-reported input tokens are counted; estimated or missing usage is excluded.'
                  )}
                </p>
                <RouteVisualization
                  channels={snapshot.channels}
                  autoRefresh={autoRefresh}
                  canOperate={canOperate && !query.isError}
                  userId={user?.id}
                  onEdit={setEditingChannel}
                />
                <SchedulerChannels
                  channels={snapshot.channels}
                  schedulerMode={snapshot.mode}
                  canOperate={canOperate && !query.isError}
                  canQuarantine={canQuarantine && !query.isError}
                  isFetching={query.isFetching}
                  onEdit={setEditingChannel}
                  onQuarantine={setQuarantiningChannel}
                />
                <SchedulerHistory autoRefresh={autoRefresh} userId={user?.id} />
              </TabsContent>
              <TabsContent value='health-observation'>
                <HealthObservation
                  channels={snapshot.channels}
                  autoRefresh={autoRefresh}
                  userId={user?.id}
                  canOperate={canOperate && !query.isError}
                  canQuarantine={canQuarantine && !query.isError}
                />
              </TabsContent>
              <TabsContent value='rate-statistics'>
                <RateStatistics userId={user?.id} />
              </TabsContent>
            </Tabs>
            {editingChannel && (
              <ChannelPolicyDialog
                channel={editingChannel}
                schedulerMode={snapshot.mode}
                channelExists={snapshot.channels.some(
                  (channel) => channel.id === editingChannel.id
                )}
                canOperate={canOperate && !query.isError}
                onClose={() => setEditingChannel(null)}
              />
            )}
            {quarantiningChannel && (
              <MoveToQuarantineDialog
                channelId={quarantiningChannel.id}
                channelName={quarantiningChannel.name}
                canManage={canQuarantine && !query.isError}
                channelExists={snapshot.channels.some(
                  (channel) =>
                    channel.id === quarantiningChannel.id &&
                    channel.status !== 4
                )}
                onClose={() => setQuarantiningChannel(null)}
              />
            )}
          </div>
        )}
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
