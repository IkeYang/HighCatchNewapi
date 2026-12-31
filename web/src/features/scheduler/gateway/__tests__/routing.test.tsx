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
import { render, screen, cleanup } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, it, expect } from 'vitest'

import { PoolPage } from '../../pools'
import { Binding } from '../../pools/Binding'
import Recovery from '../../pools/Recovery'
import type { Panel } from '../../pools/types'

afterEach(() => cleanup())

function show(area: 'binding' | 'recovery', fixed = true, valid = true) {
  const pool = {
    pool_id: 'F',
    fixed_gateway: fixed,
    version: 18,
    token_valid: valid,
    trusted_ingress: false,
    binding: { station_id: 'sub-test', hc_group: 'flagship', sub_group_id: 58 },
    drains: {},
  }
  const panel = {
    pool,
    route: { pool: 'F' },
    pools: [pool],
    canOperate: true,
    sensitive: true,
    model: 'alias',
    native: { channels: [] },
    entries: [
      { channel_id: 10, name: 'Demo', models: ['alias'], groups: ['flagship'] },
    ],
    summary: {
      plan: {
        short_quality_applied: true,
        lanes: [
          {
            channel_id: 10,
            short_quality: { state: { h: 35 } },
            quality_n: 33,
          },
        ],
      },
      stats: {},
    },
  } as unknown as Panel
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const router = createRouter({
    history: createMemoryHistory({ initialEntries: ['/'] }),
    routeTree: createRootRoute({
      component: () =>
        area === 'binding' ? <Binding {...panel} /> : <Recovery {...panel} />,
    }),
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
}
it('identifies the internal guard without offering to bind the delivered key', async () => {
  show('binding')
  expect(await screen.findByText('Internal routing token')).toBeVisible()
  expect(screen.getByText(/flagship.*58/)).toBeVisible()
  expect(
    screen.queryByRole('button', { name: 'Rotate binding' })
  ).not.toBeInTheDocument()
  expect(screen.queryByText(/sub-test/)).not.toBeInTheDocument()
})
it('reports an unavailable guard in fixed mode', async () => {
  show('binding', true, false)
  expect(await screen.findByText('Token missing')).toBeVisible()
})
it('keeps the existing station workflow outside the fixed gateway', async () => {
  show('binding', false)
  expect(
    await screen.findByRole('button', { name: 'Rotate binding' })
  ).toBeEnabled()
})
it('offers the read-only monitor and actual H instead of requesting a new test', async () => {
  show('recovery')
  const link = await screen.findByRole('link', { name: 'Live intelligence' })
  expect(link.getAttribute('href')).toContain('/pools/F')
  expect(link.getAttribute('href')).toContain('tab=monitor')
  expect(link.getAttribute('href')).toContain('channel=10')
  expect(screen.getByText(/H · 35/)).toBeVisible()
  expect(screen.queryByText('Distinct test sets')).not.toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: 'Request a different test set' })
  ).not.toBeInTheDocument()
})

it('only lists authorized gateway models when there are archived and unrelated channel models', async () => {
  const user = userEvent.setup()
  const data = {
    pool_id: 'R',
    fixed_gateway: true,
    version: 2,
    token_valid: false,
    models: { archive: {} },
    catalog: [{ models: ['unused', 'business-A', 'business-B'] }],
    gateway_models: ['business-A', 'business-B'],
    effective_modes: {},
    defaults: { thresholds: {} },
  }
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const key = ['scheduler', 13, 'v7', 'R', '']
  client.setQueryData([...key, '/pools', 0], [data])
  client.setQueryData([...key, '/pools/R', 0], data)
  const props = { userId: 13, route: { pool: 'R', tab: 'overview' } } as Panel
  const router = createRouter({
    history: createMemoryHistory({ initialEntries: ['/'] }),
    routeTree: createRootRoute({ component: () => <PoolPage {...props} /> }),
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  const select = await screen.findByRole('combobox', { name: 'Model' })
  expect(select).toHaveTextContent('business-A')
  await user.click(select)
  expect(
    await screen.findByRole('option', { name: 'business-B' })
  ).toBeVisible()
  expect(
    screen.queryByRole('option', { name: 'archive' })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('option', { name: 'unused' })
  ).not.toBeInTheDocument()
})
