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
  render,
  screen,
  within,
  waitFor,
  cleanup,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, it, expect, vi } from 'vitest'

import GatewayDesk from '..'
import { read, change } from '../../pools/api'
import { Accounts } from '../Accounts'
import Dispatch from '../Dispatch'
import Inventory from '../Inventory'
import { SubCacheSync } from '../SubCacheSync'
import type { Props, Directory, View } from '../types'

vi.mock('../../pools/api', () => ({
  read: vi.fn(),
  change: vi.fn(),
  operationKey: () => 'mapping-new',
}))

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})
function accounts(withPlan = true) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const rows = [17, 26].map((id) => ({
    entry: {
      channel_id: id,
      name: id === 17 ? 'Rapid A' : 'Primary B',
      enabled: true,
      multi_key: false,
      supported: true,
      models: ['alias'],
      credential_revision: `key${id}`,
      mapping: { alias: 'actual' },
    },
    lane: withPlan
      ? {
          channel_id: id,
          actual_model: 'actual',
          share: id === 17 ? 0.6 : 0.4,
          reason: 'normal',
        }
      : undefined,
  }))
  const streams = [74, 75].map((id) => ({
    channel_id: id,
    actual_model: 'actual',
    credential_revision: `feed${id}`,
    monitor_only: id === 75,
    latest: { name: `Remote ${id}`, score: 1 },
  }))
  const link = {
    channel_id: 17,
    model: 'alias',
    actual_model: 'actual',
    credential_revision: 'key17',
    remote_channel_id: 74,
    remote_revision: 'feed74',
    from_ms: 100,
    generation: 1,
    binding_version: 2,
  }
  const dir = {
    version: 3,
    fresh: true,
    synced_ms: 70000,
    links: [link],
    streams,
    suggestions: [],
  } as unknown as Directory
  const props = {
    id: 'R',
    userId: 1,
    name: 'alias',
    sensitive: true,
    group: {
      version: 3,
      binding: { generation: 1 },
      models: { alias: { current: { members: rows.map((r) => r.entry) } } },
    },
    cfg: { version: 3 },
    directory: dir,
    rows: [
      { ...rows[0], link, previous: link, remote: { ...streams[0] } },
      rows[1],
    ],
    update: vi.fn(),
    navigateTab: vi.fn(),
  } as unknown as View
  vi.mocked(read).mockResolvedValue({ items: [] })
  vi.mocked(change).mockResolvedValue({ version: 4 })
  const user = userEvent.setup()
  const now = Date.now()
  const wrap = () => (
    <QueryClientProvider client={client}>
      <Accounts {...props} now={now} />
    </QueryClientProvider>
  )
  const { rerender } = render(wrap())
  async function choose(name: string, value: RegExp) {
    await user.click(screen.getByRole('combobox', { name }))
    await user.click(await screen.findByRole('option', { name: value }))
  }
  const button = (name: string | RegExp) => screen.getByRole('button', { name })
  return { props, dir, user, button, choose, refresh: () => rerender(wrap()) }
}

it('searches, sorts, filters and opens the selected account history with the same channel and request model', async () => {
  const { user, choose, button, props } = accounts()
  const first = () =>
    within(screen.getAllByRole('table')[0]).getAllByRole('row')[1]
  expect(first()).toHaveTextContent('#17')
  await choose('Sort by', /^Channel$/)
  expect(first()).toHaveTextContent('#26')
  await user.click(button('Descending'))
  expect(first()).toHaveTextContent('#17')
  await choose('Status', /^Unbound$/)
  expect(first()).toHaveTextContent('#26')
  expect(screen.queryByRole('button', { name: /^#17/ })).toBeNull()
  await choose('Status', /^All statuses$/)
  await user.type(screen.getByRole('textbox', { name: 'Search' }), 'remote 74')
  expect(screen.queryByRole('button', { name: /^#26/ })).toBeNull()
  await user.click(button(/^#17/))
  await screen.findByText('No plans in this period')
  expect(read).toHaveBeenCalledWith(
    '/pools/R/plans?model=alias&limit=96',
    expect.any(AbortSignal)
  )
  await user.click(button('Dispatch replay'))
  expect(props.navigateTab).toHaveBeenCalledWith('replay', 'alias', 17)
})

it('counts a zero score in the model mean and keeps missing scores out of the denominator', () => {
  const { props, refresh } = accounts()
  const remote = props.rows[0].remote
  if (!remote) throw new Error('Missing linked fixture')
  const mean = screen.getByText('Mean valid score').nextElementSibling
  expect(mean).toHaveTextContent(/100.*Scored accounts 1 \/ 2/)
  remote.latest.score = 0
  refresh()
  expect(mean).toHaveTextContent(/^0.*Scored accounts 1 \/ 2/)
  remote.latest.score = null
  refresh()
  expect(mean).toHaveTextContent(/—.*Scored accounts 0 \/ 2/)
})

it('compares target and measured shares without drawing a missing measurement at zero', async () => {
  const { props, user, button, refresh } = accounts()
  const account = button(/^#17/).closest('tr')
  if (!account) throw new Error('Missing account')
  const row = within(account)
  expect(
    row.getByRole('progressbar', { name: 'Target share' })
  ).toHaveAttribute('aria-valuenow', '60')
  expect(row.queryByRole('progressbar', { name: 'Actual share' })).toBeNull()
  props.rows[0].volume = {
    attempts: 1,
    first_share: 0,
    cache_pct: null,
    success_pct: 0,
    latency_p95_ms: null,
  }
  refresh()
  expect(
    row.getByRole('progressbar', { name: 'Actual share' })
  ).toHaveAttribute('aria-valuenow', '0')
  const all = button('All metrics')
  expect(all).toHaveAttribute('aria-pressed', 'false')
  expect(
    screen.queryByRole('columnheader', { name: 'Protected weight' })
  ).toBeNull()
  await user.click(all)
  expect(all).toHaveAttribute('aria-pressed', 'true')
  expect(
    screen.getByRole('columnheader', { name: 'Protected weight' })
  ).toBeVisible()
  expect(read).not.toHaveBeenCalled()
})

it('opens the matching credential history, toggles its curves locally and returns focus on close', async () => {
  const { user, button } = accounts()
  const account = button(/^#17/)
  vi.mocked(read).mockResolvedValue({
    items: [
      {
        data_as_of: 600,
        plan: {},
        lanes: [
          {
            channel_id: 17,
            credential_revision: 'old',
            actual_model: 'actual',
            q_pct: 12,
            share: 0.9,
          },
          {
            channel_id: 17,
            credential_revision: 'key17',
            actual_model: 'actual',
            q_pct: 98,
            share: 0.35,
          },
        ],
      },
    ],
  })
  await user.click(account)
  expect(account).toHaveAttribute('aria-expanded', 'true')
  expect(screen.getByRole('heading', { name: '#17 Rapid A' })).toHaveFocus()
  const controls = within(
    await screen.findByRole('group', { name: 'Latest plan' })
  )
  const q = controls.getByRole('button', { name: /Long-term intelligence.*98/ })
  expect(
    controls.getByRole('button', { name: /Target share.*35%/ })
  ).toBeVisible()
  expect(q).toHaveAttribute('aria-pressed', 'true')
  await user.click(q)
  expect(q).toHaveAttribute('aria-pressed', 'false')
  expect(read).toHaveBeenCalledTimes(1)
  await user.click(button('Close'))
  expect(account).toHaveFocus()
  expect(account).toHaveAttribute('aria-expanded', 'false')
})

it('finds active incidents on demand and separates the fingerprint from the pelican verdict', async () => {
  const { user, props, refresh, button } = accounts()
  const stream = props.rows[0].remote
  if (!stream) throw new Error('Missing linked fixture')
  Object.assign(stream.latest, {
    fingerprint: 'pass',
    pelican: 'alert',
    mode: 'review',
    alert: true,
    score: 0,
  })
  refresh()
  const toggle = screen.getByRole('checkbox', { name: /Needs attention/ })
  await user.click(toggle)
  expect(screen.queryByRole('button', { name: /^#26/ })).toBeNull()
  const table = within(screen.getAllByRole('table')[0])
  const first = within(table.getByRole('row', { name: /#17 Rapid A/ }))
  expect(first.getByText('Failed')).toBeVisible()
  expect(first.getByText('Manual review')).toBeVisible()
  expect(first.getByText(/Passed/)).toBeVisible()
  await user.click(toggle)
  expect(button(/^#26/)).toBeVisible()
  expect(change).not.toHaveBeenCalled()
})

it('restores the original selection by stable identity after the remote row is refreshed', async () => {
  const { user, choose, button } = accounts()
  await user.click(screen.getByText(/^Account mappings/))
  expect(
    screen.getByText(/Monitoring only, no V7 channel linked · 1/)
  ).toBeVisible()
  expect(screen.getByText('#75 · actual')).toBeVisible()
  await choose('DMIT1 · 17', /^Unbound$/)
  expect(button('Apply mappings (1)')).toBeEnabled()
  await choose('DMIT1 · 17', /^#74/)
  expect(button('Apply mappings (0)')).toBeDisabled()
  expect(change).not.toHaveBeenCalled()
})

it('maps a published member before any plan exists and sends its exact revisions only after confirmation', async () => {
  const { user, choose, button, props } = accounts(false)
  await user.click(screen.getByText(/^Account mappings/))
  await choose('DMIT1 · 26', /^#75/)
  await user.click(button('Apply mappings (1)'))
  expect(change).not.toHaveBeenCalled()
  await user.click(button('Continue'))
  await waitFor(() => expect(props.update).toHaveBeenCalledOnce())
  expect(change).toHaveBeenCalledExactlyOnceWith(
    '/pools/R/quality/mappings',
    'put',
    expect.objectContaining({
      base_version: 3,
      edits: [
        {
          channel_id: 26,
          model: 'alias',
          credential_revision: 'key26',
          actual_model: 'actual',
          remote_channel_id: 75,
          remote_revision: 'feed75',
          confirm: true,
          unbind: false,
        },
      ],
    }),
    'mapping-new'
  )
})

it('confirms a quality-only mapping separately from the upstream key and can undo a scope-only change', async () => {
  const { user, choose, button, props } = accounts()
  await user.click(screen.getByText(/^Account mappings/))
  await choose('Binding scope · 17', /^Quality only/)
  expect(button('Apply mappings (1)')).toBeEnabled()
  await choose('Binding scope · 17', /^Same key/)
  expect(button('Apply mappings (0)')).toBeDisabled()
  await choose('DMIT1 · 26', /^#75/)
  await choose('Binding scope · 26', /^Quality only/)
  await user.click(button('Apply mappings (1)'))
  const dialog = await screen.findByRole('alertdialog')
  expect(dialog).toHaveTextContent('Quality only · Independent pricing')
  expect(change).not.toHaveBeenCalled()
  await user.click(button('Continue'))
  await waitFor(() => expect(props.update).toHaveBeenCalledOnce())
  expect(change).toHaveBeenCalledExactlyOnceWith(
    '/pools/R/quality/mappings',
    'put',
    expect.objectContaining({
      base_version: 3,
      edits: [
        {
          channel_id: 26,
          credential_revision: 'key26',
          model: 'alias',
          actual_model: 'actual',
          remote_channel_id: 75,
          remote_revision: 'feed75',
          quality_only: true,
          unbind: false,
          confirm: true,
        },
      ],
    }),
    'mapping-new'
  )
})

it.each(['version', 'remote'] as const)(
  'invalidates a mapping confirmation after a %s change without sending it',
  async (kind) => {
    const { user, choose, button, props, dir, refresh } = accounts()
    await user.click(screen.getByText(/^Account mappings/))
    await choose('DMIT1 · 26', /^#75/)
    await user.click(button('Apply mappings (1)'))
    if (kind === 'version') {
      props.directory = { ...dir, version: 4 }
      props.group = { ...props.group, version: 4 }
    } else {
      props.directory = {
        ...dir,
        streams: dir.streams.map((s) => ({
          ...s,
          credential_revision: `${s.credential_revision}-rotated`,
        })),
      }
    }
    refresh()
    expect(button('Continue')).toBeDisabled()
    await user.click(button('Cancel'))
    expect(
      await screen.findByRole('button', { name: 'Apply mappings (1)' })
    ).toBeDisabled()
    await user.click(button('Undo'))
    expect(button('Apply mappings (0)')).toBeDisabled()
    expect(change).not.toHaveBeenCalled()
  }
)

it('displays measured account cache and success while keeping planner thresholds separate', () => {
  const { props, refresh, button } = accounts()
  const row = props.rows[0]
  if (!row.lane) throw new Error('missing lane')
  row.lane.cache_pct = 97
  row.lane.final_pct = 99
  row.volume = {
    attempts: 17,
    delivered: 16,
    cache_samples: 12,
    cache_pct: 82,
    success_pct: 93,
    latency_p95_ms: 373,
    first_share: 33,
  }
  refresh()
  const current = button(/^#17/).closest('tr')
  if (!current) throw new Error('Missing account row')
  const cells = within(current)
  expect(cells.getByText(/^82(?:\.0+)?%$/)).toBeVisible()
  expect(cells.getByText(/^93(?:\.0+)?%$/)).toBeVisible()
  expect(cells.queryByText(/^97(?:\.0+)?%$/)).not.toBeInTheDocument()
  expect(cells.getByText('373 ms')).toBeVisible()
  expect(cells.getByText(/Cache samples.*12\s*\/\s*16/)).toBeVisible()
})

it('separates unavailable cache data from an explicit zero on delivered requests', () => {
  const { props, refresh, button } = accounts()
  const row = props.rows[0]
  row.volume = {
    attempts: 2,
    delivered: 2,
    cache_samples: 0,
    cache_pct: null,
    success_pct: 100,
    latency_p95_ms: 21,
    first_share: 100,
  }
  refresh()
  const current = button(/^#17/).closest('tr')
  if (!current) throw new Error('Missing account row')
  const cells = within(current)
  const info = cells.getByText(/Cache samples.*0\s*\/\s*2/).closest('td')
  expect(info).toHaveTextContent('—')
  row.volume.cache_samples = 1
  row.volume.cache_pct = 0
  refresh()
  const reported = cells.getByText(/Cache samples.*1\s*\/\s*2/).closest('td')
  if (!reported) throw new Error('Missing cache cell')
  expect(within(reported).getByText(/^0(?:\.0+)?%$/)).toBeVisible()
  row.volume.delivered = 0
  row.volume.cache_samples = 0
  row.volume.cache_pct = null
  refresh()
  expect(cells.queryByText(/Cache samples/)).not.toBeInTheDocument()
})

it('keeps the cache coverage denominator visible in the group statistics', () => {
  const props = {
    id: 'F',
    userId: 10,
    name: 'alias',
    tab: 'records',
    group: { catalog: [] },
    summary: {
      stats: {
        hc: { accepted: 9 },
        delivered: 8,
        trusted: 5,
        window: '60m',
        cache_pct: 90,
        final_pct: 89,
        latency_p95_ms: 219,
      },
    },
  } as unknown as View
  vi.mocked(read).mockResolvedValue({ items: [], complete: true })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <Dispatch {...props} />
    </QueryClientProvider>
  )
  expect(screen.getByText(/Cache samples.*5\s*\/\s*8/)).toBeVisible()
})

function openDesk(expired = false, withOtherModel = false) {
  const entry = {
    channel_id: 17,
    enabled: true,
    models: ['alias'],
    name: 'Rapid A',
    credential_revision: 'key17',
  }
  const props = {
    id: 'R',
    userId: 4,
    sensitive: false,
    navigateTab: vi.fn(),
    reload: vi.fn(),
    group: {
      version: 7,
      routing_version: 6,
      catalog: [entry],
      effective_modes: { alias: 'active' },
      published_plans: {
        alias: {
          plan_id: 'current-plan',
          status: 'ready',
          config_version: 6,
          valid_until: Math.floor(Date.now() / 1000) + (expired ? -2 : 120),
          lanes: [{ ...entry, share: 0.6, actual_model: 'alias' }],
        },
      },
    },
  } as unknown as Props
  const plans = props.group.published_plans
  if (withOtherModel && plans) {
    const other = [
      { channel_id: 81, credential_revision: 'rev1', model_count: 3 },
      { channel_id: 82, credential_revision: 'rev2', model_count: 3 },
      { channel_id: 83, credential_revision: 'rev1', model_count: undefined },
    ]
    for (const a of other) {
      props.group.catalog.push({
        ...props.group.catalog[0],
        channel_id: a.channel_id,
        credential_revision: 'rev1',
        models: ['other'],
      })
    }
    plans.other = {
      ...plans.alias,
      plan_id: 'other-plan',
      lanes: other.map((a) => ({
        ...plans.alias.lanes[0],
        channel_id: a.channel_id,
        credential_revision: a.credential_revision,
        actual_model: 'other',
        cache_source: 'sub_hourly_account_average',
        sub_cache: {
          cache_pct: 81,
          requests: 7,
          input: 100,
          cached: 81,
          model_count: a.model_count,
          latest: 10,
          as_of: 12,
          valid_until: plans.alias.valid_until,
        },
      })),
    }
  }
  vi.mocked(read).mockImplementation(async (path) => {
    if (path.endsWith('/quality/config')) {
      return { version: 7, models: ['alias'] }
    }
    if (path.includes('window=24h')) {
      throw { response: { data: { code: 'report_timeout' } } }
    }
    if (path.includes('window=60m')) {
      return {
        version: 7,
        complete: false,
        stats: {
          window: '60m',
          until: 1798720000,
          measurements: {
            17: {
              cache_pct: 92,
              success_pct: 100,
              attempts: 1,
              first_share: 100,
            },
          },
        },
        plan: { plan_id: 'outdated', lanes: [] },
      }
    }
    throw new Error('unexpected request')
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const router = createRouter({
    history: createMemoryHistory({ initialEntries: ['/'] }),
    routeTree: createRootRoute({ component: () => <GatewayDesk {...props} /> }),
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return userEvent.setup()
}

it('keeps an account average visible on unsupported models without importing a sibling share or a different revision', async () => {
  openDesk(false, true)
  await screen.findByRole('alert')
  const table = within(screen.getAllByRole('table')[0])
  const row = (id: number) => {
    const account = table
      .getByRole('button', { name: new RegExp(`^#${id}`) })
      .closest('tr')
    if (!account) throw new Error('no account')
    return within(account)
  }
  expect(row(81).getByText(/81(?:\.0+)?%/)).toBeVisible()
  expect(row(81).getByText('Reference only')).toBeVisible()
  expect(row(81).getByText('Model not supported')).toBeVisible()
  expect(row(81).queryByText(/60(?:\.0+)?%/)).toBeNull()
  expect(row(82).queryByText(/81(?:\.0+)?%/)).toBeNull()
  expect(row(83).queryByText(/81(?:\.0+)?%/)).toBeNull()
})

it('keeps the published plan on report timeout, then recovers with the selected shorter window', async () => {
  const user = openDesk()
  await screen.findByRole('alert')
  expect(screen.getByText(/current-/)).toBeVisible()
  const table = within(screen.getAllByRole('table')[0])
  expect(table.getAllByText(/60(?:\.0+)?%/)[0]).toBeVisible()
  await user.click(screen.getByRole('combobox', { name: 'Statistics period' }))
  await user.click(await screen.findByRole('option', { name: 'Last hour' }))
  await screen.findByText(/Totals are provisional/)
  expect(screen.queryByRole('alert')).toBeNull()
  expect(table.getByText(/92(?:\.0+)?%/)).toBeVisible()
  expect(screen.getByText(/current-/)).toBeVisible()
  expect(screen.queryByText(/outdated/)).toBeNull()
})
it('does not present an expired target or its cached active mode as current', async () => {
  openDesk(true)
  expect(await screen.findByText(/Plan expired/)).toBeVisible()
  expect(screen.queryByText(/current-/)).toBeNull()
  expect(screen.queryByText('active')).toBeNull()
  expect(screen.queryByText(/60(?:\.0+)?%/)).toBeNull()
})

it('ties only actual dispatches to the exact plan and can open all request phases', async () => {
  const user = userEvent.setup()
  const props = {
    id: 'F',
    userId: 10,
    name: 'alias',
    tab: 'replay',
    channel: 17,
    group: { catalog: [{ channel_id: 17, name: 'A' }] },
    followPlan: vi.fn(),
  } as unknown as View
  const event = {
    record_kind: 'dispatch',
    record_id: 33,
    record_version: 5,
    plan_id: 'published-plan-5',
    selected_plan_id: 'original-plan-4',
    request_id: 'request-xyz',
    channel_id: 17,
    attempt_no: 1,
    record_model: 'alias',
    stamp_ms: 1798720000123,
    user_outcome: 'pending',
    latency_ms: 0,
    mode: 'active',
    decision: 'normal',
  }
  const urls: URL[] = []
  vi.mocked(read).mockImplementation(async (path) => {
    const u = new URL(path, 'https://example.test')
    urls.push(u)
    if (u.pathname.endsWith('/plans')) {
      return {
        items: [
          { ...event, record_kind: 'plan', request_id: undefined, lanes: [] },
        ],
        complete: true,
      }
    }
    const dispatch = {
      ...event,
      attempt_result: {
        user_outcome: 'failed',
        latency_ms: 378,
        stamp_ms: event.stamp_ms + 378,
        ttft_ms: 68,
        input_tokens: 160,
        cache_read_tokens: 120,
      },
    }
    return {
      items: [u.searchParams.has('phase') ? dispatch : event],
      complete: true,
    }
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <Dispatch {...props} />
    </QueryClientProvider>
  )
  await user.click(
    await screen.findByRole('button', {
      name: 'Intelligence history and tuning',
    })
  )
  expect(props.followPlan).toHaveBeenCalledWith(
    'quality',
    { id: event.plan_id, at: event.stamp_ms },
    17
  )
  expect(screen.getByText('Failed')).toBeInTheDocument()
  expect(screen.getByText('378 ms')).toBeInTheDocument()
  await user.click(screen.getByRole('button', { name: /Initial plan/ }))
  expect(props.followPlan).toHaveBeenLastCalledWith(
    'quality',
    { id: event.selected_plan_id, at: event.stamp_ms },
    17
  )
  expect(screen.getByText(/TTFT.*68 ms/)).toBeInTheDocument()
  expect(screen.getByText(/120 cached.*160 input tokens/)).toBeInTheDocument()
  expect(urls[0].searchParams.get('phase')).toBe('dispatch')
  expect(urls[0].searchParams.get('channel_id')).toBe('17')
  expect(
    urls.some(
      (u) =>
        u.pathname.endsWith('/plans') &&
        u.searchParams.get('plan_id') === event.plan_id
    )
  ).toBe(true)
  await user.click(screen.getByRole('button', { name: event.request_id }))
  await waitFor(() =>
    expect(
      urls.some((u) => u.searchParams.get('request_id') === event.request_id)
    ).toBe(true)
  )
  expect(await screen.findByText('Pending')).toBeInTheDocument()
  expect(screen.queryByText('Failed')).toBeNull()
  const receipt = '20261231120000987654321abcdefgh1234wxyz'
  const field = screen.getByRole('textbox', { name: 'Request ID' })
  await user.type(field, receipt.slice(0, 12))
  expect(screen.getByRole('button', { name: 'Search' })).toBeDisabled()
  await user.type(field, receipt.slice(12))
  await user.click(screen.getByRole('button', { name: 'Search' }))
  await waitFor(() =>
    expect(urls.some((u) => u.searchParams.get('request_id') === receipt)).toBe(
      true
    )
  )
  expect(field).toHaveValue('')
  const all = urls.find(
    (u) => u.searchParams.get('request_id') === event.request_id
  )
  for (const k of ['phase', 'channel_id', 'start', 'end']) {
    expect(all?.searchParams.has(k)).toBe(false)
  }
  await user.click(screen.getByRole('button', { name: 'Clear filters' }))
  await user.click(screen.getByRole('combobox', { name: 'Event' }))
  await user.click(
    await screen.findByRole('option', { name: 'Published plans' })
  )
  await user.click(
    await screen.findByRole('button', { name: 'Dispatches for this plan' })
  )
  await waitFor(() =>
    expect(
      urls.some(
        (u) =>
          u.pathname.endsWith('/decisions') &&
          u.searchParams.get('plan_id') === event.plan_id &&
          u.searchParams.get('phase') === 'dispatch'
      )
    ).toBe(true)
  )
})

it('distinguishes an eligible handoff from an original share or a missing mapping', () => {
  const { props, refresh, button } = accounts()
  const row = props.rows[0]
  if (!row.lane) throw new Error('missing lane')
  row.lane.reason = 'lower_delivery_tier'
  row.lane.low_sample = true
  row.lane.source_id = 'verified source'
  row.lane.short_quality = { base: 0, target: 0, standby: true }
  row.lane.share = 0.92
  props.rows[1].unsupported = true
  refresh()
  const tr = button(/^#17/).closest('tr')
  if (!tr) throw new Error('missing row')
  const cells = within(tr)
  expect(cells.getByText('Quality handoff')).toBeVisible()
  expect(cells.getByText('Low sample')).toBeVisible()
  expect(cells.getByText('verified source')).toBeVisible()
  expect(cells.getByText(/^92(?:\.0+)?%$/)).toBeVisible()
  expect(screen.getByText(/Linked for this model 1\/1/)).toBeVisible()
  row.lane.short_quality.standby = false
  row.lane.share = 0
  refresh()
  expect(cells.getByText('No normal share')).toBeVisible()
})

it('explains zero allocations by credential and model even with healthy protection', () => {
  const { props, refresh, button } = accounts()
  const lane = props.rows[0].lane
  if (!lane) throw new Error('missing lane')
  Object.assign(lane, {
    share: 0,
    reason: 'zero_target',
    credential_revision: 'current',
    short_quality: { state: { h: 100, mode: 'live', why: 'normal' } },
  })
  const basis = { blocked: ['insufficient_cache', 'new'], fallback: false }
  props.published = {
    lanes: [{ ...lane, credential_revision: 'old' }, lane],
    plan: { allocation_basis: basis },
  } as unknown as View['published']
  refresh()
  const tr = button(/^#17/).closest('tr')
  if (!tr) throw new Error('missing row')
  const cells = within(tr)
  expect(cells.getByText('New channel')).toBeVisible()
  expect(cells.queryByText('Insufficient cache contribution')).toBeNull()
  basis.blocked[1] = 'insufficient_cache'
  refresh()
  expect(cells.getByText('Insufficient cache contribution')).toBeVisible()
  basis.fallback = true
  refresh()
  expect(cells.getByText('No weight in this mix')).toBeVisible()
  lane.reason = 'technical_hold'
  refresh()
  expect(cells.getByText('Technical hold')).toBeVisible()
})

function accountInbox(
  state: string,
  open: boolean,
  writable = true,
  conflicts?: Record<string, number>
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const user = userEvent.setup()
  const data = {
    synced_ms: Date.now(),
    fresh: writable,
    writable,
    configured: true,
    rows: [
      {
        monitor_id: 43,
        name: 'New source',
        channel_id: 23,
        channel_name: 'Local A',
        models: ['alpha'],
        pools: state === 'waiting' ? [] : ['K'],
        state,
        first_ms: Date.now() - 50000,
        removed_ms: state === 'removed' ? Date.now() - 1200 : undefined,
        conflicts,
        input_digest: 'scope-v1',
      },
    ],
  }
  vi.mocked(read).mockResolvedValue(data)
  vi.mocked(change).mockResolvedValue({ version: 2 })
  render(
    <QueryClientProvider client={client}>
      <Inventory userId={7} open={open} setOpen={vi.fn()} />
    </QueryClientProvider>
  )
  return { user, client, data }
}
it('never preselects a group and sends only the reviewed account and chosen memberships', async () => {
  const { user } = accountInbox('waiting', true)
  const picks = await screen.findAllByRole('button', { name: 'Assign groups' })
  await user.click(picks[0])
  const confirm = await screen.findByRole('button', {
    name: 'Assign and enable',
  })
  expect(confirm).toBeDisabled()
  expect(change).not.toHaveBeenCalled()
  const dialog = within(screen.getByRole('alertdialog'))
  const options = dialog.getAllByRole('checkbox')
  expect(options).toHaveLength(3)
  for (const box of options) expect(box).not.toBeChecked()
  await user.click(options[0])
  await user.click(options[2])
  await user.click(confirm)
  await waitFor(() =>
    expect(change).toHaveBeenCalledWith(
      '/accounts',
      'put',
      {
        action: 'assign',
        monitor_id: 43,
        channel_id: 23,
        confirm: true,
        input_digest: 'scope-v1',
        pools: ['R', 'K'],
      },
      'mapping-new'
    )
  )
})
it('preselects the current groups and applies only the final selection after review', async () => {
  const { user } = accountInbox('assigned', true)
  const picks = await screen.findAllByRole('button', { name: 'Adjust groups' })
  await user.click(picks[0])
  const dialog = within(await screen.findByRole('alertdialog'))
  const submit = dialog.getByRole('button', { name: 'Apply groups' })
  const [rapid, flagship, official] = dialog.getAllByRole('checkbox')
  expect(rapid).not.toBeChecked()
  expect(flagship).not.toBeChecked()
  expect(official).toBeChecked()
  expect(dialog.getByText('Current groups')).toBeVisible()
  expect(submit).toBeDisabled()
  expect(dialog.getByText('Keep')).toBeVisible()
  await user.click(rapid)
  expect(submit).toBeEnabled()
  expect(dialog.getByText('Add')).toBeVisible()
  await user.click(official)
  expect(dialog.getByText('Remove')).toBeVisible()
  await user.click(rapid)
  expect(submit).toBeDisabled()
  expect(dialog.getByText('Select at least one group.')).toBeVisible()
  await user.click(flagship)
  expect(change).not.toHaveBeenCalled()
  await user.click(submit)
  await waitFor(() =>
    expect(change).toHaveBeenCalledWith(
      '/accounts',
      'put',
      {
        action: 'reassign',
        monitor_id: 43,
        channel_id: 23,
        confirm: true,
        input_digest: 'scope-v1',
        pools: ['F'],
      },
      'mapping-new'
    )
  )
})
it('cancels edits and keeps the original group when adding another group from the mobile action', async () => {
  const { user } = accountInbox('assigned', true)
  const picks = await screen.findAllByRole('button', { name: 'Adjust groups' })
  expect(picks).toHaveLength(2)
  await user.click(picks[1])
  let dialog = within(await screen.findByRole('alertdialog'))
  await user.click(dialog.getByRole('checkbox', { name: /Rapid group/ }))
  await user.click(dialog.getByRole('button', { name: 'Cancel' }))
  expect(change).not.toHaveBeenCalled()
  await user.click(picks[0])
  dialog = within(await screen.findByRole('alertdialog'))
  expect(
    dialog.getByRole('checkbox', { name: /Rapid group/ })
  ).not.toBeChecked()
  const flagship = dialog.getByRole('checkbox', { name: /Flagship group/ })
  flagship.focus()
  await user.keyboard(' ')
  expect(flagship).toBeChecked()
  await user.click(dialog.getByRole('button', { name: 'Apply groups' }))
  await waitFor(() =>
    expect(change).toHaveBeenCalledWith(
      '/accounts',
      'put',
      expect.objectContaining({ action: 'reassign', pools: ['F', 'K'] }),
      'mapping-new'
    )
  )
})
it('blocks a duplicate channel and a selection made against an older account roster', async () => {
  const { user, client, data } = accountInbox('assigned', true, true, { R: 88 })
  const picks = await screen.findAllByRole('button', { name: 'Adjust groups' })
  await user.click(picks[0])
  const dialog = within(await screen.findByRole('alertdialog'))
  const [rapid, flagship] = dialog.getAllByRole('checkbox')
  expect(rapid).toHaveAttribute('aria-disabled', 'true')
  await user.click(rapid)
  expect(rapid).not.toBeChecked()
  expect(dialog.getByText(/#88/)).toBeVisible()
  await user.click(flagship)
  const submit = dialog.getByRole('button', { name: 'Apply groups' })
  expect(submit).toBeEnabled()
  client.setQueryData(['scheduler', 7, 'v7', 'inventory'], {
    ...data,
    rows: [{ ...data.rows[0], pools: ['F'], input_digest: 'newer' }],
  })
  await waitFor(() => expect(submit).toBeDisabled())
  expect(dialog.getByRole('alert')).toBeVisible()
  await user.click(submit)
  expect(change).not.toHaveBeenCalled()
})
it('keeps the selected groups open for review when the server rejects a move', async () => {
  const { user } = accountInbox('assigned', true)
  vi.mocked(change).mockRejectedValueOnce(new Error('active_plan_infeasible'))
  const picks = await screen.findAllByRole('button', { name: 'Adjust groups' })
  await user.click(picks[0])
  const dialog = within(await screen.findByRole('alertdialog'))
  await user.click(dialog.getByRole('checkbox', { name: /Rapid group/ }))
  await user.click(dialog.getByRole('button', { name: 'Apply groups' }))
  expect(await dialog.findByRole('alert')).toBeVisible()
  expect(dialog.getByRole('checkbox', { name: /Rapid group/ })).toBeChecked()
  expect(
    dialog.getByRole('checkbox', { name: /Official K group/ })
  ).toBeChecked()
})
it('prompts once for removal and can retain an existing channel', async () => {
  const { user } = accountInbox('removed', false)
  const keep = await screen.findByRole('button', { name: 'Keep in V7' })
  expect(change).not.toHaveBeenCalled()
  await user.click(keep)
  await waitFor(() =>
    expect(change).toHaveBeenCalledWith(
      '/accounts',
      'put',
      {
        action: 'keep',
        monitor_id: 43,
        channel_id: 23,
        confirm: true,
        input_digest: 'scope-v1',
        pools: [],
      },
      'mapping-new'
    )
  )
  await waitFor(() =>
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  )
})
it('requires final deletion confirmation and cannot apply a stale decision', async () => {
  const { user, client, data } = accountInbox('removed', false)
  await user.click(
    await screen.findByRole('button', { name: 'Delete from V7' })
  )
  const commit = await screen.findByRole('button', { name: 'Confirm deletion' })
  expect(change).not.toHaveBeenCalled()
  client.setQueryData(['scheduler', 7, 'v7', 'inventory'], {
    ...data,
    rows: [{ ...data.rows[0], state: 'assigned', input_digest: 'newer' }],
  })
  await waitFor(() => expect(commit).toBeDisabled())
  await user.click(commit)
  expect(change).not.toHaveBeenCalled()
})
it('deletes only the confirmed V7 channel after both actions', async () => {
  const { user } = accountInbox('removed', false)
  await user.click(
    await screen.findByRole('button', { name: 'Delete from V7' })
  )
  expect(change).not.toHaveBeenCalled()
  await user.click(
    await screen.findByRole('button', { name: 'Confirm deletion' })
  )
  await waitFor(() =>
    expect(change).toHaveBeenCalledWith(
      '/accounts',
      'put',
      {
        action: 'delete',
        monitor_id: 43,
        channel_id: 23,
        confirm: true,
        input_digest: 'scope-v1',
        pools: [],
      },
      'mapping-new'
    )
  )
})
it('does not prompt on loss of the monitoring connection', async () => {
  accountInbox('removed', false, false)
  await waitFor(() => expect(read).toHaveBeenCalled())
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  expect(change).not.toHaveBeenCalled()
})

it('does not report independent pricing as a monitor outage or mask a genuine fallback', () => {
  const { props, refresh } = accounts()
  const [shared, other] = props.rows
  if (!shared.link || !shared.lane || !other.lane || !shared.remote) {
    throw new Error('missing pair')
  }
  props.published = {
    warnings: ['direct_key_billing'],
  } as unknown as View['published']
  shared.link.quality_only = true
  shared.lane.cost_status = 'supplier_api'
  refresh()
  const warning = /Monitoring rates are missing or delayed/
  expect(screen.queryByText(warning)).toBeNull()
  other.link = { ...shared.link, channel_id: 18, quality_only: false }
  other.remote = {
    ...shared.remote,
    latest: { ...shared.remote.latest, rate: null },
  }
  other.lane.cost_status = 'supplier_api'
  refresh()
  expect(screen.getByText(warning)).toBeVisible()
  other.remote.latest.rate = 0.083
  refresh()
  expect(screen.queryByText(warning)).toBeNull()
})

it('distinguishes a live supplier quote from an expired monitoring price', async () => {
  const { props, button, refresh, user } = accounts()
  const row = props.rows[0]
  if (!row.lane || !row.remote) throw new Error('missing lane')
  props.published = {
    pricing_basis: 'sub_rate_5',
    score_scale_micros: 1_000_000,
    warnings: ['direct_key_billing'],
  } as unknown as View['published']
  row.remote.latest.rate = null
  Object.assign(row.lane, {
    cost_status: 'supplier_api',
    cost_micros: 81000,
    cost_until: Math.floor(Date.now() / 1000) + 180,
  })
  refresh()
  const tr = button(/^#17/).closest('tr')
  if (!tr) throw new Error('missing row')
  expect(
    screen.getByText(/Monitoring rates are missing or delayed/)
  ).toBeVisible()
  expect(within(tr).getByText(/Supplier API/)).toBeVisible()
  await user.click(button(/^#17/))
  expect(screen.getByText('Supplier API · 0.081×')).toBeVisible()
  Object.assign(row.lane, { cost_until: 1 })
  refresh()
  expect(screen.queryByText(/0\.081×/)).not.toBeInTheDocument()
})

it('distinguishes a historical zero, an unused reference and a missing account from V7 traffic', () => {
  const { props, refresh, button } = accounts()
  const row = props.rows[0]
  if (!row.lane) throw new Error('missing lane')
  row.lane.cache_source = 'sub_hourly_account_average'
  row.lane.sub_cache_status = 'matched'
  row.lane.sub_cache = {
    model_count: 2,
    cache_pct: 0,
    requests: 3,
    cached: 0,
    input: 12,
    as_of: 123,
    latest: 120,
    valid_until: 1023,
  }
  row.volume = undefined
  refresh()
  const account = button(/^#17/).closest('tr')
  if (!account) throw new Error('missing row')
  const cells = within(account)
  expect(cells.getByText('Used in plan').closest('td')).toHaveTextContent(
    /0(?:\.0+)?%/
  )
  expect(cells.getByText(/Models 2/)).toHaveTextContent(/Requests 3/)
  expect(cells.queryByText(/Cache samples/)).not.toBeInTheDocument()
  row.lane.cache_source = 'manual'
  refresh()
  expect(cells.getByText('Reference only')).toBeVisible()
  row.lane.sub_cache = undefined
  row.lane.sub_cache_status = 'unavailable'
  refresh()
  expect(cells.getByText('SUB account unavailable')).toBeVisible()
  row.lane.sub_cache_status = 'empty'
  refresh()
  expect(cells.getByText('No matching usage')).toBeVisible()
})

it('shows the site-wide scheduling input alongside the group sample, including a zero', async () => {
  const { props, refresh, button } = accounts()
  const row = props.rows[0]
  if (!row.lane) throw new Error('missing lane')
  row.lane.cache_source = 'sub_account_all_groups_60m'
  row.lane.sub_cache = {
    scope: 'all_groups',
    model_count: 1,
    cache_pct: 88.653875,
    requests: 108,
    cached: 13748606,
    input: 15508184,
    as_of: 1798859706,
    latest: 1798859620,
    valid_until: 1798860606,
    group_hour: {
      model_count: 1,
      cache_pct: 26.18035,
      requests: 4,
      input: 74300,
      cached: 19452,
      latest: 1798859577,
    },
  }
  refresh()
  const tr = button(/^#17/).closest('tr')
  if (!tr) throw new Error('missing row')
  const cell = within(tr).getByText('Used in plan').closest('td')
  expect(cell).toHaveTextContent('88.65%')
  expect(cell).toHaveTextContent(/This group.*26.18%.*4/)
  row.lane.sub_cache.group_hour = undefined
  refresh()
  expect(cell).toHaveTextContent(/This group.*—/)
  row.lane.sub_cache.group_hour = {
    model_count: 1,
    cache_pct: 0,
    requests: 1,
    cached: 0,
    input: 10,
    latest: 1798859577,
  }
  refresh()
  expect(cell).toHaveTextContent(/This group.*0(?:\.0+)?%/)
  await userEvent.setup().click(button(/^#17/))
  expect(screen.getAllByText(/All groups/).length).toBeGreaterThan(0)
})

it('queues a single cache-only pull, respects cooldown and saves the shared SUB schedule', async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const user = userEvent.setup()
  const initial = {
    configured: true,
    version: 3,
    enabled: true,
    interval_minutes: 5,
    cooldown: 0,
    pending: false,
    running: false,
    as_of: 0,
  }
  vi.mocked(read).mockResolvedValue(initial)
  vi.mocked(change).mockResolvedValue({ version: 4 })
  render(
    <QueryClientProvider client={client}>
      <SubCacheSync id='R' userId={42} />
    </QueryClientProvider>
  )
  const pull = await screen.findByRole('button', { name: 'Pull SUB cache now' })
  expect(change).not.toHaveBeenCalled()
  vi.mocked(read).mockResolvedValue({ ...initial, version: 4, pending: true })
  await user.click(pull)
  expect(change).toHaveBeenCalledWith(
    '/sub-cache/run',
    'post',
    { base_version: 3 },
    'mapping-new'
  )
  await waitFor(() => expect(pull).toBeDisabled())
  await user.click(pull)
  expect(change).toHaveBeenCalledTimes(1)
  vi.mocked(read).mockResolvedValue({
    ...initial,
    version: 4,
    cooldown: 56,
    failure: 'unavailable',
    last_attempt: 200,
  })
  await client.invalidateQueries()
  expect(await screen.findByRole('alert')).toHaveTextContent(/Refresh failed/)
  expect(pull).toBeDisabled()
  await user.click(screen.getByRole('combobox', { name: 'SUB cache schedule' }))
  await user.click(await screen.findByRole('option', { name: 'Manual only' }))
  await user.click(screen.getByRole('button', { name: 'Save' }))
  expect(change).toHaveBeenLastCalledWith(
    '/sub-cache',
    'put',
    { base_version: 4, enabled: false, interval_minutes: 5 },
    'mapping-new'
  )
  expect(read).toHaveBeenCalledWith('/sub-cache', expect.any(AbortSignal))
})

it('keeps the gateway controls scoped to the active group and permitted views', async () => {
  openDesk()
  const tabs = await screen.findByRole('tablist', { name: 'Scheduling views' })
  expect(
    within(tabs).getByRole('tab', { name: 'Group accounts' })
  ).toHaveAttribute('aria-selected', 'true')
  expect(
    within(tabs).queryByRole('tab', { name: 'Cost and intelligence' })
  ).toBeNull()
  expect(
    within(tabs).getByRole('tab', { name: 'Intelligence replay and tuning' })
  ).toBeVisible()
  const groups = screen.getByRole('navigation', {
    name: 'Scheduling workbench',
  })
  expect(within(groups).getByText('R').closest('a')).toHaveAttribute(
    'aria-current',
    'page'
  )
  expect(
    within(groups).getByText('K').closest('a')?.getAttribute('href')
  ).toContain('/pools/K')
})

it('marks a failed dispatch and follows the next anomaly to the correct historical plan', async () => {
  const user = userEvent.setup()
  const followPlan = vi.fn()
  const props = {
    id: 'F',
    userId: 10,
    name: 'alias',
    tab: 'replay',
    group: { catalog: [] },
    followPlan,
  } as unknown as View
  const start = Date.UTC(2026, 11, 30)
  vi.mocked(read).mockImplementation(async (path) => {
    if (path.includes('/plans?')) return { items: [] }
    return {
      items: [2, 1, 0].map((i) => ({
        record_kind: 'dispatch',
        record_id: i + 1,
        record_model: 'alias',
        stamp_ms: start + i * 1000,
        channel_id: 10 + i,
        plan_id: `historical-${i}`,
        decision: 'normal',
        attempt_result: {
          stamp_ms: start + i * 1000 + 40,
          user_outcome: i === 1 ? 'failed' : 'success',
          latency_ms: 40,
          ttft_ms: i === 0 ? 0 : 12,
        },
      })),
    }
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <Dispatch {...props} />
    </QueryClientProvider>
  )
  expect(
    await screen.findByRole('group', {
      name: 'Dispatch latency by event on this page',
    })
  ).toBeVisible()
  expect(screen.getByText(/Flagged events 1/)).toBeVisible()
  const next = screen.getByRole('button', { name: 'Next anomaly' })
  await user.click(next)
  expect(next).toBeDisabled()
  await user.click(
    screen.getByRole('button', { name: 'Intelligence history and tuning' })
  )
  expect(followPlan).toHaveBeenCalledWith(
    'quality',
    { id: 'historical-1', at: start + 1000 },
    11
  )
  expect(change).not.toHaveBeenCalled()
})
