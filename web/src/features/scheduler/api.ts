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
import type { QuarantineUpstream } from '@/features/quarantine/types'
import { api } from '@/lib/api'
import { requireServerSuccess } from '@/lib/server-error-message'

import type { HealthObservationSnapshot } from './health-observation-types'
import type {
  ChannelPolicy,
  HistoryFilters,
  SchedulerHistory,
  SchedulerConfig,
  SchedulerSnapshot,
  RoutePlan,
  ProbeModelCatalog,
} from './types'

interface Result<T> {
  success: boolean
  message?: string
  data: T
}

export interface SchedulerRateStats {
  start: number
  end: number
  requests: number
  tokens: number
  rated_tokens: number
  unknown_tokens: number
  data_export_enabled: boolean
  average_rate: number | null
  accounts: {
    channel_id: number
    name: string
    rate: number | null
    requests: number
    tokens: number
  }[]
}

export async function getSchedulerRateStats(
  range: { start: number; end: number },
  signal?: AbortSignal
): Promise<SchedulerRateStats> {
  const response = await api.get<Result<SchedulerRateStats>>(
    '/api/channel/scheduler/rate-stats',
    { params: range, signal, timeout: 10000 }
  )
  return requireServerSuccess(response.data).data
}

export async function getScheduler(
  signal?: AbortSignal
): Promise<SchedulerSnapshot> {
  const response = await api.get<Result<SchedulerSnapshot>>(
    '/api/channel/scheduler',
    {
      signal,
      disableDuplicate: true,
    }
  )
  return requireServerSuccess(response.data).data
}

export async function getSchedulerHistory(
  filters: HistoryFilters,
  signal?: AbortSignal
): Promise<SchedulerHistory> {
  const response = await api.get<Result<SchedulerHistory>>(
    '/api/channel/scheduler/history',
    {
      params: filters,
      signal,
      disableDuplicate: true,
    }
  )
  return requireServerSuccess(response.data).data
}

export async function setSchedulerConfig(
  config: Partial<SchedulerConfig>
): Promise<number> {
  const response = await api.put<Result<{ version: number }>>(
    '/api/channel/scheduler/config',
    config
  )
  return requireServerSuccess(response.data).data.version
}

export async function getProbeModelCatalog(
  signal?: AbortSignal
): Promise<ProbeModelCatalog> {
  const response = await api.get<Result<ProbeModelCatalog>>(
    '/api/channel/scheduler/probe-models',
    { signal, disableDuplicate: true }
  )
  return requireServerSuccess(response.data).data
}

export async function syncProbeModelCatalog(): Promise<ProbeModelCatalog> {
  const response = await api.post<Result<ProbeModelCatalog>>(
    '/api/channel/scheduler/probe-models/sync',
    {},
    { disableDuplicate: true }
  )
  return requireServerSuccess(response.data).data
}

export async function requestChannelProbe(
  channelId: number,
  model: string,
  group: string
): Promise<void> {
  const response = await api.post<Result<{ requested: boolean }>>(
    `/api/channel/scheduler/channels/${channelId}/probe`,
    { model, group }
  )
  requireServerSuccess(response.data)
}

export async function getRoutePlan(
  model: string,
  group: string,
  signal?: AbortSignal
): Promise<RoutePlan> {
  const response = await api.get<Result<RoutePlan>>(
    '/api/channel/scheduler/routes',
    {
      params: { model, group },
      signal,
      disableDuplicate: true,
    }
  )
  return requireServerSuccess(response.data).data
}

export async function setChannelPolicy(
  channelId: number,
  policy: ChannelPolicy & { reason?: string }
): Promise<number> {
  const response = await api.put<Result<{ version: number }>>(
    `/api/channel/scheduler/channels/${channelId}`,
    policy
  )
  return requireServerSuccess(response.data).data.version
}

export async function setChannelSoftExit(
  channelId: number,
  enabled: boolean
): Promise<number> {
  const response = await api.put<Result<{ version: number }>>(
    `/api/channel/scheduler/channels/${channelId}/soft-exit`,
    { enabled }
  )
  return requireServerSuccess(response.data).data.version
}

export async function restoreChannelAdmission(
  channelId: number
): Promise<number> {
  const response = await api.put<Result<{ version: number }>>(
    `/api/channel/scheduler/channels/${channelId}/restore-admission`
  )
  return requireServerSuccess(response.data).data.version
}

export async function getHealthObservation(
  signal?: AbortSignal
): Promise<HealthObservationSnapshot> {
  const response = await api.get<Result<HealthObservationSnapshot>>(
    '/api/channel/scheduler/health-observation',
    { signal, disableDuplicate: true }
  )
  return requireServerSuccess(response.data).data
}

export async function setHealthObservationInterval(
  intervalSeconds: number
): Promise<void> {
  const response = await api.put<Result<unknown>>(
    '/api/channel/scheduler/health-observation/config',
    { interval_seconds: intervalSeconds }
  )
  requireServerSuccess(response.data)
}

export async function requestHealthObservationProbe(
  channelId: number
): Promise<void> {
  const response = await api.post<Result<{ requested: boolean }>>(
    `/api/channel/scheduler/health-observation/channels/${channelId}/probe`,
    {}
  )
  requireServerSuccess(response.data)
}

export async function quarantineObservedChannel(
  channelId: number
): Promise<QuarantineUpstream> {
  const response = await api.post<Result<QuarantineUpstream>>(
    `/api/channel/scheduler/health-observation/channels/${
      channelId
    }/quarantine`,
    {}
  )
  return requireServerSuccess(response.data).data
}
