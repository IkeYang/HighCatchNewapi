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
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { afterEach, beforeAll, expect, it, vi } from 'vitest'

import en from '@/i18n/locales/en.json'

import { change, preview, read } from '../../pools/api'
import type { Pool } from '../../pools/types'
import { Accounts } from '../Accounts'
import { GroupDesk } from '../index'
import { Editor } from '../InputDesk'
import { type InputData, prepareRows } from '../operating'
import { ReplayPanel } from '../ReplayPanel'
import type { SourceSnapshot } from '../types'

vi.mock('../../pools/api', () => ({
  change: vi.fn(),
  operationKey: vi.fn(() => 'test-operation-key'),
  preview: vi.fn(),
  read: vi.fn(),
}))
vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@tanstack/react-router')>()
  return { ...actual, Link: () => null }
})

const i18n = i18next.createInstance()
beforeAll(async () => {
  await i18n.init({ lng: 'en', resources: { en }, initAsync: false })
})
afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})
function fixture() {
  const pool: Pool = {
    pool_id: 'R',
    version: 1,
    routing_version: 1,
    binding: {
      hc_group: 'rapid',
      station_id: 'sub-main',
      sub_group_id: 42,
      generation: 1,
    },
    models: {},
    drains: {},
    effective_modes: {},
    catalog: [],
    engine_mode: 'observe',
    token_valid: true,
    leader: true,
    ledger_ready: true,
    global_stop: false,
    last_request_at: 0,
    journal_pending: 0,
    reservations: 0,
    oldest_pending_ms: 0,
    trusted_ingress: true,
    defaults: {
      thresholds: {
        first_pct: 99,
        final_pct: 99.5,
        q_pct: 95,
        cache_pct: 80,
        cache_ideal_pct: 81,
        buffer_pp: 1,
        failure_buffer_pp: 2.4,
      },
      limits: {
        new_pct: 100,
        bad_pct: 0,
        cumulative_pct: [0, 5, 15, 30],
        avoid_consecutive_weak: true,
      },
      weights: { cost: 1, quality: 1, cache: 1, risk_lambda: 0 },
      reserve_bp: 100,
    },
  }
  const data: SourceSnapshot = {
    pool_id: 'R',
    version: 1,
    digest: 'unusable-fixture',
    as_of: 1,
    accounts: [
      {
        account_id: 13,
        name: 'Maple',
        channel_id: 0,
        priority: 5,
        concurrency: 10,
        model_count: 2,
        authorized_models: 1,
        state: 'new',
      },
      {
        account_id: 14,
        name: 'Cedar',
        channel_id: 8,
        priority: 1,
        concurrency: 20,
        model_count: 1,
        authorized_models: 1,
        state: 'attach',
      },
      {
        account_id: 15,
        name: 'Hazel',
        channel_id: 0,
        priority: 3,
        concurrency: 9,
        model_count: 1,
        authorized_models: 0,
        state: 'restricted',
      },
    ],
    local_only: [],
    models: [],
  }
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  function Wrapper(props: { children: React.ReactNode }) {
    return (
      <I18nextProvider i18n={i18n}>
        <QueryClientProvider client={client}>
          {props.children}
        </QueryClientProvider>
      </I18nextProvider>
    )
  }
  return { Wrapper, pool, data }
}

it('shows the first import when the group is empty and prevents restricted rows from being selected', async () => {
  const { Wrapper, pool, data } = fixture()
  const user = userEvent.setup()
  const view = render(
    <Accounts disabled={false} group={pool} afterImport={() => {}} />,
    { wrapper: Wrapper }
  )
  expect(screen.getByText('No matching accounts')).toBeVisible()
  view.rerender(
    <Accounts
      disabled={false}
      group={pool}
      data={data}
      afterImport={() => {}}
    />
  )
  expect(screen.getAllByRole('checkbox')).toHaveLength(2)
  expect(screen.getByText('Check permissions')).toBeVisible()
  const submit = screen.getByRole('button', { name: /Import selected/ })
  expect(submit).toBeDisabled()
  await user.click(screen.getByRole('checkbox', { name: /Maple/ }))
  await user.click(submit)
  const dialog = screen.getByRole('alertdialog')
  expect(within(dialog).getByText(/#13/)).toBeVisible()
  expect(within(dialog).queryByText(/#14/)).toBeNull()
  const confirm = within(dialog).getByRole('button', { name: 'Confirm' })
  expect(confirm).toBeDisabled()
  await user.type(within(dialog).getByRole('textbox'), 'add approved account')
  expect(confirm).toBeEnabled()
})

it('refreshes the SUB preview after an import conflict', async () => {
  const { Wrapper, pool, data } = fixture()
  const refreshSource = vi.fn()
  const user = userEvent.setup()
  vi.mocked(change).mockRejectedValue({ response: { status: 409 } } as never)
  render(
    <Accounts
      group={pool}
      data={data}
      disabled={false}
      refreshSource={refreshSource}
      afterImport={() => {}}
    />,
    { wrapper: Wrapper }
  )
  await user.click(screen.getByRole('checkbox', { name: /Maple/ }))
  await user.click(screen.getByRole('button', { name: /Import selected/ }))
  const dialog = screen.getByRole('alertdialog')
  await user.type(within(dialog).getByRole('textbox'), 'retry after refresh')
  await user.click(within(dialog).getByRole('button', { name: 'Confirm' }))
  await screen.findByText(
    'Configuration changed or the preview expired. Reload and compare before retrying.'
  )
  await user.click(
    within(screen.getByRole('alertdialog')).getByRole('button', {
      name: 'Reload',
    })
  )
  expect(refreshSource).toHaveBeenCalledTimes(1)
})

it('opens the SUB account comparison after fetching new accounts from another tab', async () => {
  const { Wrapper, pool, data } = fixture()
  vi.mocked(read).mockResolvedValue(pool as never)
  vi.mocked(preview).mockResolvedValue(data as never)
  const navigateTab = vi.fn()
  const user = userEvent.setup()
  render(
    <GroupDesk
      id='R'
      userId={1}
      tab='inputs'
      navigateTab={navigateTab}
      sensitive
    />,
    { wrapper: Wrapper }
  )
  await user.click(
    await screen.findByRole('button', { name: 'Fetch new accounts from SUB' })
  )
  expect(await screen.findByText('SUB comparison')).toBeVisible()
  expect(screen.getByText('Maple')).toBeVisible()
  expect(navigateTab).toHaveBeenCalledWith(undefined)
  expect(preview).toHaveBeenCalledWith('/pools/R/source/preview', {
    model: '',
  })
})

it('protects an active engine from edits and narrows search without losing existing channels', async () => {
  const { Wrapper, pool, data } = fixture()
  pool.engine_mode = 'auto'
  pool.catalog = [
    {
      channel_id: 12,
      name: 'Existing',
      models: ['demo'],
      groups: ['rapid'],
      credential_revision: 'rev-12',
      multi_key: false,
      enabled: true,
      supported: true,
    },
  ]
  data.local_only = [12]
  const user = userEvent.setup()
  render(
    <Accounts
      group={pool}
      data={data}
      disabled={false}
      afterImport={() => {}}
    />,
    { wrapper: Wrapper }
  )
  expect(screen.getByText('Only in V7')).toBeVisible()
  expect(
    screen.getByRole('button', { name: 'Select new accounts' })
  ).toBeDisabled()
  for (const checkbox of screen.getAllByRole('checkbox')) {
    expect(checkbox).toHaveAttribute('aria-disabled', 'true')
    await user.click(checkbox)
    expect(checkbox).toHaveAttribute('aria-checked', 'false')
  }
  await user.type(
    screen.getByRole('textbox', { name: 'Search by name or ID' }),
    'cedar'
  )
  expect(screen.getByText('Cedar')).toBeVisible()
  expect(screen.queryByText('Maple')).toBeNull()
})

it('keeps an in-range priority change visible without offering to re-import the channel', () => {
  const { Wrapper, pool, data } = fixture()
  data.accounts = [
    {
      account_id: 1007,
      channel_id: 1007,
      name: 'Existing',
      priority: 3,
      priority_at_import: 2,
      concurrency: 10,
      model_count: 1,
      authorized_models: 1,
      state: 'linked',
    },
  ]
  pool.catalog = [
    {
      channel_id: 1007,
      name: 'Existing',
      models: ['mini'],
      groups: ['rapid'],
      credential_revision: 'rev-1',
      multi_key: false,
      enabled: true,
      supported: true,
    },
  ]
  render(
    <Accounts
      group={pool}
      data={data}
      disabled={false}
      afterImport={() => {}}
    />,
    { wrapper: Wrapper }
  )
  expect(screen.getByText('2 → 3')).toBeVisible()
  expect(screen.getByText('SUB priority changed')).toBeVisible()
  expect(screen.queryByRole('checkbox')).toBeNull()
  expect(screen.queryByRole('button', { name: /Import selected/ })).toBeNull()
})

it('marks missing sources, validates fractional scores, and keeps real zero distinct from automatic', async () => {
  const { Wrapper } = fixture()
  const user = userEvent.setup()
  const data = operationData()
  render(
    <Editor
      data={data}
      loading={false}
      failed={false}
      change={() => {}}
      retry={() => {}}
      path='/pools/F/inputs'
    />,
    { wrapper: Wrapper }
  )
  expect(screen.getByText('0.3×')).toBeVisible()
  expect(screen.getAllByText('API unavailable').length).toBeGreaterThan(0)
  expect(screen.getByText('No matching usage')).toBeVisible()
  const q = screen.getByRole('textbox', { name: 'Intelligence (%) #184' })
  const cost = screen.getByRole('textbox', { name: 'Purchase rate #184' })
  const start = screen.getByRole('button', { name: 'Save and start' })
  await user.type(q, '100.5')
  expect(q).toHaveAttribute('aria-invalid', 'true')
  expect(start).toBeDisabled()
  await user.clear(q)
  await user.type(q, '0')
  expect(q).toHaveAttribute('aria-invalid', 'false')
  await user.type(cost, '0')
  expect(start).toBeDisabled()
  await user.clear(cost)
  await user.type(cost, '0.125')
  await user.click(start)
  const dialog = screen.getByRole('alertdialog')
  expect(
    within(dialog).getByText(/Use live routing for eligible models/)
  ).toBeVisible()
  expect(within(dialog).getByRole('button', { name: 'Confirm' })).toBeEnabled()
})
it('shows automatic cache and intelligence as account averages across contributing models', () => {
  const { Wrapper } = fixture()
  const data = operationData()
  data.entries[0].q_pct = 92.5
  data.entries[0].quality_source = 'quality_api'
  data.entries[0].scored = 1
  data.entries[0].quality_models = 1
  data.entries[0].cache_pct = 87
  data.entries[0].cache_source = 'sub_hourly_account_average'
  data.entries[0].cached = 2
  data.entries[0].cache_models = 2
  render(
    <Editor
      data={data}
      loading={false}
      failed={false}
      change={() => {}}
      retry={() => {}}
      path='/pools/F/inputs'
    />,
    { wrapper: Wrapper }
  )
  expect(
    screen.getByRole('textbox', { name: 'Intelligence (%) #184' })
  ).toHaveAttribute('placeholder', '92.5')
  expect(
    screen.getByRole('textbox', { name: 'Cache hit (%) #184' })
  ).toHaveAttribute('placeholder', '87')
  expect(screen.getAllByText(/Models contributing to average/)).toHaveLength(2)
  expect(screen.getByText(/SUB one-hour account average/)).toBeVisible()
})

it('shows the site-wide hour with a compact placeholder and separate local sample', () => {
  const { Wrapper } = fixture()
  const data = operationData()
  data.fixed_gateway = true
  const row = data.entries[0]
  row.cache_pct = 88.653875143599
  row.cache_source = 'sub_account_all_groups_60m'
  row.sub_cache = {
    scope: 'all_groups',
    as_of: data.sub_at,
    valid_until: data.sub_at + 900,
    latest: data.sub_at - 1,
    requests: 108,
    model_count: 2,
    cached: 13748606,
    input: 15508184,
    cache_pct: row.cache_pct,
    group_hour: {
      latest: data.sub_at - 2,
      requests: 4,
      model_count: 1,
      input: 74300,
      cached: 19452,
      cache_pct: 26.18035,
    },
  }
  render(
    <Editor
      data={data}
      loading={false}
      failed={false}
      change={() => {}}
      retry={() => {}}
      path='/pools/F/inputs'
    />,
    { wrapper: Wrapper }
  )
  const field = screen.getByRole('textbox', { name: 'Cache hit (%) #184' })
  expect(field).toHaveAttribute('placeholder', '88.65')
  expect(field).toHaveValue('')
  expect(screen.getByText(/All groups.*88.65%.*108/)).toBeVisible()
  expect(screen.getByText(/This group.*26.18%.*4/)).toBeVisible()
})

it('keeps existing fields on partial edits, protects stale data and allows returning to API values', async () => {
  const { Wrapper } = fixture()
  const user = userEvent.setup()
  const data = operationData()
  data.entries[0].saved = { q_pct: 98.2, cost_rate: 0.125 }
  data.entries[0].q_pct = 98.2
  data.entries[0].cost_rate = 0.125
  const view = render(
    <Editor
      data={data}
      loading={false}
      failed={false}
      change={() => {}}
      retry={() => {}}
      path='/pools/F/inputs'
    />,
    { wrapper: Wrapper }
  )
  const q = screen.getByRole('textbox', { name: 'Intelligence (%) #184' })
  expect(q).toHaveValue('98.2')
  await user.clear(q)
  expect(screen.getByText('Restore automatic')).toBeVisible()
  const edits = prepareRows(data, { 184: { q_pct: '', cache_pct: '0' } })
  expect(edits.entries).toEqual([
    {
      channel_id: 184,
      credential_revision: 'rc-184',
      actual_model: '',
      model: '*',
      cost_rate: 0.125,
      cache_pct: 0,
    },
  ])
  view.rerender(
    <Editor
      data={{ ...data, version: 23 }}
      loading={false}
      failed={false}
      change={() => {}}
      retry={() => {}}
      path='/pools/F/inputs'
    />
  )
  expect(screen.getByRole('button', { name: 'Save and start' })).toBeDisabled()
  expect(screen.getByRole('button', { name: 'Save inputs' })).toBeDisabled()
  await user.click(screen.getByRole('button', { name: 'Discard changes' }))
  expect(q).toHaveValue('98.2')
})

function operationData(): InputData {
  return {
    pool_id: 'F',
    version: 21,
    model: '*',
    sub_rate: 1.5,
    manual_sub_rate: null,
    net_rate: 0.3,
    revenue_source: 'sub',
    as_of: 0,
    sub_at: 1730000000,
    quality_at: 0,
    engine_mode: 'observe',
    online: true,
    armed_models: 0,
    active_models: 0,
    ready_models: 0,
    models: ['test-1', 'test-2'],
    waiting_models: ['test-1'],
    unroutable_models: ['test-2'],
    entries: [
      {
        channel_id: 184,
        credential_revision: 'rc-184',
        name: 'Cedar',
        actual_model: '',
        saved: {},
        cost_rate: null,
        cost_source: 'unavailable',
        cost_until: 0,
        q_pct: null,
        quality_source: '',
        cache_pct: null,
        cache_source: '',
        model_count: 1,
        scored: 0,
        quality_models: 0,
        cached: 0,
        cache_models: 0,
        eligible: 0,
        selected: 0,
        state: 'missing_cost',
        share: 0,
      },
    ],
  }
}

it('distinguishes missing usage from a simulated pick and labels assumed quality', () => {
  const { Wrapper, data } = fixture()
  const view = render(
    <ReplayPanel snapshot={data} disabled={false} onModel={() => {}} />,
    { wrapper: Wrapper }
  )
  expect(screen.getByText('No eligible usage samples')).toBeVisible()
  data.models = ['mini']
  data.replay = {
    model: 'mini',
    sampled: 20,
    upstream_errors: 1,
    quality_source: 'assumed_pass',
    weights_version: 'V6',
    observed_cache_pct: 88,
    projected_cache_pct: 88,
    cache_goal_pct: 80,
    status: 'advice',
    joint_models: 1,
    billed_multiplier: 1.1,
    first_ten: [13, 13],
    simulated_dispatches: 100,
    items: [
      {
        account_id: 13,
        samples: 20,
        upstream_errors: 1,
        cache_pct: 88,
        reference_multiplier: 1,
        multiplier_only: true,
        share: 1,
        allocated: 100,
      },
    ],
  }
  view.rerender(
    <ReplayPanel snapshot={data} disabled={false} onModel={() => {}} />
  )
  expect(screen.getByText('100 / 100')).toBeVisible()
  expect(screen.getByText(/Test assumption/)).toBeVisible()
  expect(screen.getByText(/Simulation only/)).toBeVisible()
  expect(screen.getByText('Maple')).toBeVisible()
  expect(screen.queryByText('Cedar')).toBeNull()
})

it('shows the shared snapshot on a fixed gateway without offering a second collector', async () => {
  const user = userEvent.setup()
  const retry = vi.fn()
  const data = {
    ...operationData(),
    fixed_gateway: true,
    model: 'test-1',
    quality_at: 1730000100,
  }
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <Editor
          data={data}
          loading={false}
          failed={false}
          change={() => {}}
          retry={retry}
          path='/pools/F/inputs'
          userId={42}
        />
      </QueryClientProvider>
    </I18nextProvider>
  )
  expect(screen.queryByText(/six-hour account average/)).not.toBeInTheDocument()
  expect(screen.getByText(/DMIT1/)).toBeVisible()
  expect(
    screen.queryByRole('button', { name: 'Pull all now' })
  ).not.toBeInTheDocument()
  expect(
    screen.getByRole('button', { name: 'Start automatic routing' })
  ).toBeDisabled()
  await user.click(screen.getByRole('button', { name: 'Refresh' }))
  expect(retry).toHaveBeenCalledTimes(1)
  expect(read).not.toHaveBeenCalled()
})

it('brings an account selected in the gateway to the first editable row without changing other inputs', () => {
  const { Wrapper } = fixture()
  const data = operationData()
  data.fixed_gateway = true
  data.entries.push({
    ...data.entries[0],
    name: 'Other',
    cost_rate: 0.5,
    channel_id: 512,
    credential_revision: 'new',
  })
  render(
    <Editor
      initialChannel={512}
      data={data}
      loading={false}
      failed={false}
      change={() => {}}
      retry={() => {}}
      path='/pools/F/inputs'
    />,
    { wrapper: Wrapper }
  )
  const rows = screen.getAllByRole('row')
  expect(
    within(rows[1]).getByRole('textbox', { name: 'Purchase rate #512' })
  ).toBeVisible()
  expect(
    within(rows[2]).getByRole('textbox', { name: 'Purchase rate #184' })
  ).toHaveValue('')
})

it('displays a real zero, hides an unknown cache rate and updates the draft intelligence meter', async () => {
  const { Wrapper } = fixture()
  const user = userEvent.setup()
  const data = operationData()
  data.fixed_gateway = true
  data.entries[0].q_pct = 0
  render(
    <Editor
      data={data}
      loading={false}
      failed={false}
      change={vi.fn()}
      retry={vi.fn()}
      path='/pools/F/inputs'
    />,
    { wrapper: Wrapper }
  )
  const name = 'Intelligence (%) #184'
  expect(screen.getByRole('progressbar', { name })).toHaveAttribute(
    'aria-valuenow',
    '0'
  )
  expect(
    screen.queryByRole('progressbar', { name: 'Cache hit (%) #184' })
  ).toBeNull()
  const input = screen.getByRole('textbox', { name })
  await user.type(input, '82')
  expect(screen.getByRole('progressbar', { name })).toHaveAttribute(
    'aria-valuenow',
    '82'
  )
  await user.type(input, '0')
  expect(input).toHaveAttribute('aria-invalid', 'true')
  expect(screen.queryByRole('progressbar', { name })).toBeNull()
  expect(change).not.toHaveBeenCalled()
})
