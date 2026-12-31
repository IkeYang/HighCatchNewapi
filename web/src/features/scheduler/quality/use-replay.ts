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
import { useEffect, useRef, useState } from 'react'

import { preview } from '../pools/api'
import type { Policy, Replay, Snapshot, TrialRules } from './types'

export function useReplay(
  path: string,
  data: Snapshot | undefined,
  policy: Policy,
  valid: boolean,
  flush: number,
  profile?: string,
  constraints?: TrialRules
) {
  const [completed, setCompleted] = useState<{ result: Replay; body: string }>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>()
  const seq = useRef(0)
  const lastCommit = useRef(flush)
  const lastData = useRef<string | undefined>(undefined)
  const body = JSON.stringify({ policy, profile, ...constraints })
  useEffect(() => {
    const id = ++seq.current
    setError(undefined)
    if (!data || !valid) {
      setBusy(false)
      return
    }
    const controller = new AbortController()
    const delay =
      lastCommit.current !== flush || lastData.current !== data.data_id
        ? 0
        : 180
    lastCommit.current = flush
    lastData.current = data.data_id
    setBusy(true)
    const timer = setTimeout(async () => {
      try {
        const response = await preview<Replay>(
          `${path}/replay`,
          {
            data_id: data.data_id,
            base_version: data.version,
            seq: id,
            ...JSON.parse(body),
          },
          controller.signal
        )
        if (controller.signal.aborted || seq.current !== id) return
        if (response.seq !== id || response.data_id !== data.data_id) {
          throw new Error('stale_snapshot')
        }
        setCompleted({ result: response, body })
      } catch (cause) {
        if (!controller.signal.aborted && seq.current === id) setError(cause)
      } finally {
        if (!controller.signal.aborted && seq.current === id) setBusy(false)
      }
    }, delay)
    return () => {
      clearTimeout(timer)
      controller.abort()
    }
  }, [body, path, data, valid, flush])
  return {
    result:
      completed?.result.data_id === data?.data_id
        ? completed?.result
        : undefined,
    current: completed?.body === body,
    busy,
    error,
  }
}
