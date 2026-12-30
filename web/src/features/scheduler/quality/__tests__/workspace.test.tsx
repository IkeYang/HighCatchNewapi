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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'

import { change, preview, read } from '../../pools/api'
import type { Pool } from '../../pools/types'
import QualityDesk from '../QualityDesk'
import type { Config, Policy, Snapshot } from '../types'

vi.mock('../../pools/api', () => ({
  read: vi.fn(),
  preview: vi.fn(),
  change: vi.fn(),
  operationKey: () => 'stable-operation',
}))

const base: Policy = {
  alpha: 0.5,
  up: 0.7,
  y0: 2,
  y50: 10,
  y80: 35,
  y90: 75,
  top: 95,
  fastOn: true,
  fastX: 20,
  fastN: 1,
  fastCap: 8,
  stopOn: true,
  stopX: 20,
  stopN: 2,
  openN: 2,
  step: 50,
}
const path = '/pools/F/quality'
const pool = {
  pool_id: 'F',
  leader: true,
  binding: { hc_group: 'flagship' },
} as Pool
async function setup(disabled = false) {
  const user = userEvent.setup()
  let config: Config = {
    version: 4,
    group: base,
    defaults: { R: base, F: base, K: base },
    models: ['M', 'M2'],
    overrides: { M2: { ...base, top: 97 } },
    enabled: false,
    versions: [
      {
        version: 2,
        model: '*',
        inherit: false,
        policy: { ...base, alpha: 0.35 },
      },
    ],
  }
  vi.mocked(read).mockImplementation(async () => config)
  vi.mocked(preview).mockImplementation(async (url, body) => {
    if (url === `${path}/preview`) {
      return {
        input_digest: 'plan-4',
        targets: ['M'],
        preserved: ['M2'],
        warnings: [],
      }
    }
    if (url === `${path}/history`) {
      const { synthetic, scenario, estimate } = body as {
        synthetic: boolean
        scenario?: number
        estimate: boolean
      }
      let source = 'unconfigured'
      if (synthetic) source = 'synthetic'
      if (estimate) source = 'estimate'
      return {
        data_id: 'locked',
        source,
        dual_cadence: synthetic && scenario === 8,
        version: config.version,
        valid: 0,
        unmapped: 0,
        unknown: 0,
        duplicates: 0,
        from_ms: Date.UTC(2026, 0, 1),
        to_ms: Date.UTC(2026, 0, 2),
        synced_ms: 0,
        gaps: ['no_history'],
        accounts: [],
      } satisfies Snapshot
    }
    const request = body as { seq: number; data_id: string; policy: Policy }
    return {
      seq: request.seq,
      data_id: request.data_id,
      digest: `replay-${request.policy.alpha}`,
      rows: [],
      gaps: [],
    }
  })
  vi.mocked(change).mockImplementation(async (_url, _method, body) => {
    config = {
      ...config,
      version: 5,
      group: (body as { policy?: Policy }).policy ?? { ...base, alpha: 0.35 },
    }
    return { version: 5 }
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0 } },
  })
  const router = createRouter({
    history: createMemoryHistory({ initialEntries: ['/'] }),
    routeTree: createRootRoute({
      component: () => (
        <QualityDesk
          pool={pool}
          userId={7}
          initialModel='M'
          channel={42}
          disabled={disabled}
        />
      ),
    }),
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  await screen.findByText(/replay-0.5/)
  expect(screen.getByText('No synthetic data was substituted.')).toBeVisible()
  await user.click(screen.getByText('Edit short-term policy'))
  return user
}

it('defaults to real history, uses a frozen dataset while tuning and confirms only group policy fields', async () => {
  const user = await setup()
  expect(preview).toHaveBeenCalledWith(
    `${path}/history`,
    expect.objectContaining({ model: 'M', synthetic: false, estimate: false }),
    expect.any(AbortSignal)
  )
  const input = screen.getByRole('spinbutton', { name: /Below 100/ })
  fireEvent.change(input, { target: { value: '.75' } })
  await waitFor(() =>
    expect(preview).toHaveBeenCalledWith(
      `${path}/replay`,
      expect.objectContaining({
        data_id: 'locked',
        base_version: 4,
        policy: { ...base, alpha: 0.75 },
      }),
      expect.any(AbortSignal)
    )
  )
  expect(
    vi.mocked(preview).mock.calls.filter(([url]) => url === `${path}/history`)
  ).toHaveLength(1)
  expect(change).not.toHaveBeenCalled()
  await user.click(screen.getByRole('button', { name: 'Save to group F' }))
  const dialog = await screen.findByRole('alertdialog')
  expect(dialog).toHaveTextContent('alpha 0.5 → 0.75')
  expect(dialog).toHaveTextContent('Preserved overrides · M2')
  await user.click(within(dialog).getByRole('button', { name: 'Confirm' }))
  await screen.findByText('v5')
  expect(change).toHaveBeenCalledTimes(1)
  expect(change).toHaveBeenCalledWith(
    `${path}/policy`,
    'put',
    {
      base_version: 4,
      model: '*',
      operation: 'save',
      policy: { ...base, alpha: 0.75 },
      input_digest: 'plan-4',
      reason: 'Save to group F',
    },
    'stable-operation'
  )
  expect(input).toHaveValue(0.75)
})

it('moves a curve point from the keyboard and prevents saving a decreasing curve', async () => {
  const user = await setup()
  const node = screen.getByRole('slider', { name: 'C(50)' })
  node.focus()
  await user.keyboard('{ArrowUp}')
  const input = screen.getByRole('spinbutton', { name: 'C(50) %' })
  expect(input).toHaveValue(11)
  fireEvent.change(input, { target: { value: 40 } })
  expect(screen.getByRole('button', { name: 'Save to group F' })).toBeDisabled()
  expect(screen.getByRole('alert')).toHaveTextContent(
    'curve values never decrease'
  )
  await user.click(screen.getByRole('button', { name: 'Discard' }))
  expect(input).toHaveValue(10)
})

it('leaves edits intact when the current plan rejects the save preview', async () => {
  const user = await setup()
  const input = screen.getByRole('spinbutton', { name: /Below 100/ })
  fireEvent.change(input, { target: { value: '.25' } })
  await screen.findByText(/replay-0.2/)
  vi.mocked(preview).mockRejectedValueOnce(new Error('preview_stale'))
  await user.click(screen.getByRole('button', { name: 'Save to group F' }))
  expect(await screen.findByRole('alert')).toHaveTextContent('preview_stale')
  expect(input).toHaveValue(0.25)
  expect(change).not.toHaveBeenCalled()
})

it('cancels superseded requests and ignores a late response even if the transport still resolves', async () => {
  await setup()
  let release: () => void = () => {}
  let signal: AbortSignal | undefined
  vi.mocked(preview).mockImplementationOnce((_url, body, cancel) => {
    signal = cancel
    return new Promise((resolve) => {
      release = () =>
        resolve({ ...(body as object), digest: 'obsolete', rows: [], gaps: [] })
    })
  })
  const input = screen.getByRole('spinbutton', { name: /Below 100/ })
  fireEvent.change(input, { target: { value: '.25' } })
  await waitFor(() => expect(signal).toBeDefined())
  fireEvent.change(input, { target: { value: '.75' } })
  await screen.findByText(/replay-0.7/)
  expect(signal?.aborted).toBe(true)
  await act(async () => release())
  expect(screen.queryByText(/obsolete/)).toBeNull()
  expect(screen.getByText(/replay-0.7/)).toBeVisible()
})

it('allows a read-only operator to tune a hypothetical policy without enabling either write action', async () => {
  await setup(true)
  const input = screen.getByRole('spinbutton', { name: /Below 100/ })
  fireEvent.change(input, { target: { value: '.25' } })
  await screen.findByText(/replay-0.2/)
  expect(screen.getByRole('button', { name: 'Save to group F' })).toBeDisabled()
  expect(screen.getByRole('button', { name: 'Save draft only' })).toBeDisabled()
  expect(change).not.toHaveBeenCalled()
})

it('previews a prior group version and submits a rollback by reference only', async () => {
  const user = await setup()
  await user.click(screen.getByText('Drafts, inheritance and version history'))
  await user.click(screen.getByRole('combobox', { name: 'Version history' }))
  await user.click(await screen.findByRole('option', { name: 'v2' }))
  await user.click(
    screen.getByRole('button', { name: 'Roll back as a new version' })
  )
  const dialog = await screen.findByRole('alertdialog')
  expect(dialog).toHaveTextContent('alpha 0.5 → 0.35')
  await user.click(within(dialog).getByRole('button', { name: 'Confirm' }))
  await screen.findByText('v5')
  expect(change).toHaveBeenCalledWith(
    `${path}/policy`,
    'put',
    {
      base_version: 4,
      model: '*',
      operation: 'rollback',
      target_version: 2,
      input_digest: 'plan-4',
      reason: 'Roll back as a new version',
    },
    'stable-operation'
  )
  expect(screen.getByRole('spinbutton', { name: /Below 100/ })).toHaveValue(
    0.35
  )
})

it('starts synthetic replay with the dual cadence and keeps legacy scenarios selectable', async () => {
  const user = await setup(true)
  await user.click(screen.getByRole('combobox', { name: 'Data source' }))
  await user.click(
    await screen.findByRole('option', { name: 'Synthetic exercise' })
  )
  await waitFor(() =>
    expect(preview).toHaveBeenCalledWith(
      `${path}/history`,
      expect.objectContaining({ synthetic: true, scenario: 8 }),
      expect.any(AbortSignal)
    )
  )
  expect(
    await screen.findByText(/This replay simulates weight changes/)
  ).toBeVisible()
  await user.click(screen.getByRole('combobox', { name: 'Scenario' }))
  await user.click(
    await screen.findByRole('option', { name: 'Two zeros then recovery' })
  )
  await waitFor(() =>
    expect(preview).toHaveBeenCalledWith(
      `${path}/history`,
      expect.objectContaining({ synthetic: true, scenario: 2 }),
      expect.any(AbortSignal)
    )
  )
  expect(change).not.toHaveBeenCalled()
})

it('labels a legacy history file when using the current baseline estimate', async () => {
  const user = await setup(true)
  expect(screen.queryByText(/QUALITY_REPLAY_PATH/)).toBeNull()
  await user.click(screen.getByRole('combobox', { name: 'Data source' }))
  await user.click(
    await screen.findByRole('option', {
      name: 'Real probes with the current V7 baseline estimate',
    })
  )
  expect(await screen.findByText(/QUALITY_REPLAY_PATH/)).toBeVisible()
})
