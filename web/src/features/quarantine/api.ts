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
import { api } from '@/lib/api'

import type {
  QuarantineEditConfig,
  QuarantineEditInput,
  QuarantineInput,
  QuarantineList,
  QuarantineResults,
  QuarantineUpstream,
} from './types'

interface Result<T> {
  success: boolean
  data: T
}
const endpoint = '/api/channel/quarantine'
const options = {
  skipErrorHandler: true,
  skipBusinessError: true,
  disableDuplicate: true,
}

// Discard request-bearing HTTP errors and upstream messages. Credentials never
// enter a query/mutation error, notification, or developer-tools error payload.
async function quarantineRequest<T>(
  request: () => Promise<{ data: Result<T> }>,
  conflictAware = false
): Promise<T> {
  try {
    const response = await request()
    if (!response.data.success) throw new Error('Quarantine operation failed')
    return response.data.data
  } catch (error) {
    if (
      conflictAware &&
      typeof error === 'object' &&
      error !== null &&
      (error as { response?: { status?: unknown } }).response?.status === 409
    ) {
      throw new QuarantineEditConflictError()
    }
    throw new Error('Quarantine operation failed')
  }
}

export class QuarantineEditConflictError extends Error {
  constructor() {
    super('Quarantine configuration changed')
  }
}
export function getQuarantineConfig(
  id: number,
  signal?: AbortSignal
): Promise<QuarantineEditConfig> {
  return quarantineRequest(() =>
    api.get(`${endpoint}/${id}/config`, { ...options, signal })
  )
}
export function updateQuarantineConfig(
  id: number,
  input: QuarantineEditInput
): Promise<QuarantineUpstream> {
  return quarantineRequest(
    () => api.put(`${endpoint}/${id}/config`, input, options),
    true
  )
}

export function getQuarantine(signal?: AbortSignal): Promise<QuarantineList> {
  return quarantineRequest(() => api.get(endpoint, { ...options, signal }))
}
export function getQuarantineResults(
  id: number,
  page: number,
  signal?: AbortSignal
): Promise<QuarantineResults> {
  return quarantineRequest(() =>
    api.get(`${endpoint}/${id}/results`, {
      ...options,
      signal,
      params: { page, size: 6 },
    })
  )
}
export function addQuarantineUpstream(
  input: QuarantineInput
): Promise<QuarantineUpstream> {
  return quarantineRequest(() => api.post(endpoint, input, options))
}
export function importQuarantineChannel(
  channelId: number,
  monitoringEnabled: boolean
): Promise<QuarantineUpstream> {
  return quarantineRequest(() =>
    api.post(
      `${endpoint}/import`,
      { channel_id: channelId, monitoring_enabled: monitoringEnabled },
      options
    )
  )
}
export function approveQuarantineUpstream(
  id: number,
  resultId: string
): Promise<QuarantineUpstream> {
  return quarantineRequest(() =>
    api.post(`${endpoint}/${id}/approve`, { result_id: resultId }, options)
  )
}
export function setQuarantinePaused(
  id: number,
  paused: boolean
): Promise<QuarantineUpstream> {
  return quarantineRequest(() =>
    api.post(`${endpoint}/${id}/${paused ? 'pause' : 'resume'}`, {}, options)
  )
}
export function deleteQuarantineUpstream(
  id: number,
  deleteSource = false
): Promise<unknown> {
  return quarantineRequest(() =>
    api.delete(
      `${endpoint}/${id}`,
      deleteSource ? { ...options, params: { delete_source: true } } : options
    )
  )
}
