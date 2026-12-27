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

import { api } from '@/lib/api'
import { requireServerSuccess } from '@/lib/server-error-message'

import type { Desk, Operation } from './types'

const root = '/api/channel/scheduler/v7'
type Envelope<T> = { success: boolean; message?: string; data: T }

export async function read<T>(path: string, signal: AbortSignal): Promise<T> {
  const response = await api.get<Envelope<T>>(root + path, {
    signal,
    disableDuplicate: true,
    timeout: 15000,
  })
  return requireServerSuccess(response.data).data
}

export function usePoolQuery<T>(
  desk: Desk,
  path: string,
  enabled = true,
  version = 0,
  live = true
) {
  return useQuery({
    queryKey: [
      'scheduler',
      desk.userId,
      'v7',
      desk.route.pool,
      desk.route.model ?? '',
      path,
      version,
    ],
    queryFn: ({ signal }) => read<T>(path, signal),
    enabled,
    refetchInterval: desk.refresh && live ? 5000 : false,
    refetchIntervalInBackground: false,
    retry: false,
    meta: { errorToast: false },
  })
}

export async function preview<T>(
  path: string,
  body: unknown,
  signal?: AbortSignal
): Promise<T> {
  const response = await api.post<Envelope<T>>(root + path, body, {
    signal,
    timeout: 20000,
  })
  return requireServerSuccess(response.data).data
}

export function operationKey(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  return Array.from(bytes, (v) => v.toString(16).padStart(2, '0')).join('')
}
export async function change<T = Operation>(
  path: string,
  method: 'put' | 'post',
  body: unknown,
  operation: string
): Promise<T> {
  const url = path.startsWith('/api/channel/scheduler/channels/')
    ? path
    : root + path
  const response = await api.request<Envelope<T>>({
    url,
    method,
    data: body,
    headers: { 'Idempotency-Key': operation },
    timeout: 30000,
  })
  return requireServerSuccess(response.data).data
}
