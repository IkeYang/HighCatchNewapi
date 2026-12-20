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
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import type { ReactNode } from 'react'
import { I18nextProvider } from 'react-i18next'
import { afterEach, beforeAll, expect, it, vi } from 'vitest'

import en from '@/i18n/locales/en.json'
import { api } from '@/lib/api'
import { useAuthStore } from '@/stores/auth-store'

import { Quarantine } from '..'
import { ReviewGallery } from '../components/review-gallery'
import type {
  QuarantineList,
  QuarantineResults,
  QuarantineResult,
  QuarantineUpstream,
} from '../types'

const i18n = createInstance()
const clients: QueryClient[] = []
beforeAll(async () => {
  await i18n.init({ lng: 'en', resources: { en }, initAsync: false })
})
afterEach(() => {
  cleanup()
  clients.forEach((client) => client.clear())
  clients.length = 0
  useAuthStore.getState().auth.reset()
  vi.restoreAllMocks()
})
const result: QuarantineResult = {
  id: 'r1',
  timestamp: 1793664000,
  latency_ms: 2500,
  success: true,
  reason: 'completed',
  html: '<html><body><svg><circle r="10"/></svg></body></html>',
  input_tokens: 40,
  output_tokens: 200,
}
const upstream: QuarantineUpstream = {
  id: 17,
  name: 'Review supplier',
  base_url: 'https://example.test',
  groups: ['default'],
  multiplier: 0.12,
  protocol: 'responses',
  status: 'pending',
  monitoring_enabled: true,
  can_delete: true,
  source_missing: false,
  created_at: 1793663000,
  next_probe_at: 1793665800,
  last_probe_at: 1793664000,
  in_flight: false,
  last_result: result,
  result_count: 1,
  can_approve: true,
}
function mount(data: QuarantineResults, canManage = true, canOperate = true) {
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValue({ data: { success: true, data } })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  clients.push(client)
  const wrapper = (props: { children: ReactNode }) => (
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        {props.children}
      </QueryClientProvider>
    </I18nextProvider>
  )
  render(
    <ReviewGallery
      upstreamId={17}
      userId={1}
      canManage={canManage}
      canOperate={canOperate}
      autoRefresh={false}
    />,
    { wrapper }
  )
  return { client, get }
}
const response = (): QuarantineResults => ({
  upstream: { ...upstream },
  results: [{ ...result }],
  total: 1,
  page: 1,
  size: 6,
})

it('shows an enabled account editor entry while an isolated account probe is running', async () => {
  const data = response()
  data.upstream.in_flight = true
  mount(data)
  expect(
    await screen.findByRole('button', { name: 'Edit account' })
  ).toBeEnabled()
})

it('hides the account editor entry from users without sensitive-write permission', async () => {
  mount(response(), false)
  await screen.findByRole('heading', { name: upstream.name })
  expect(
    screen.queryByRole('button', { name: 'Edit account' })
  ).not.toBeInTheDocument()
})

async function mountPool(
  items: QuarantineUpstream[],
  refreshGate: () => Promise<void> = () => Promise.resolve()
) {
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'reviewer', role: 100 })
  let listReads = 0
  const list: QuarantineList = {
    items,
    interval_minutes: 30,
    model: 'gpt-6-astra',
    reasoning_effort: 'low',
    prompt: 'Review task',
    retained_results_per_upstream: 48,
  }
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/channel/scheduler/probe-models') {
      return {
        data: {
          success: true,
          data: {
            models: ['gpt-6-astra'],
            sources: [],
            synced_at: 0,
            reasoning_effort: 'low',
          },
        },
      }
    }
    if (url === '/api/channel/quarantine') {
      if (listReads++ > 0) await refreshGate()
      return { data: { success: true, data: list } }
    }
    const selected = items.find(
      (item) => url === `/api/channel/quarantine/${item.id}/results`
    )
    if (selected) {
      return {
        data: { success: true, data: { ...response(), upstream: selected } },
      }
    }
    throw new Error(`Unexpected GET ${url}`)
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  clients.push(client)
  const router = createRouter({
    routeTree: createRootRoute({ component: Quarantine }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  await router.load()
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </I18nextProvider>
  )
  return { get, client }
}

it('omits previously admitted accounts from quarantine even if a cached list still contains them', async () => {
  const archived: QuarantineUpstream = {
    ...upstream,
    id: 16,
    name: 'Already admitted',
    status: 'approved',
    channel_id: 42,
  }
  await mountPool([archived, upstream])
  const list = await screen.findByRole('group', {
    name: 'Quarantine upstreams',
  })
  expect(
    within(list).queryByRole('button', { name: /Already admitted/ })
  ).not.toBeInTheDocument()
  expect(
    await screen.findByRole('heading', { name: 'Review supplier' })
  ).toBeInTheDocument()
})

it('moves an admitted account out immediately and selects the next account before a stale refresh completes', async () => {
  let release!: () => void
  let refreshing = false
  const waiting = new Promise<void>((resolve) => {
    release = resolve
  })
  vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: { ...upstream, status: 'approved', channel_id: 42 },
    },
  })
  const next = { ...upstream, id: 18, name: 'Next supplier' }
  await mountPool([upstream, next], () => {
    refreshing = true
    return waiting
  })
  await userEvent.click(
    await screen.findByRole('button', { name: 'Approve admission' })
  )
  await userEvent.click(
    screen.getByRole('button', { name: 'Confirm admission' })
  )
  expect(
    await screen.findByRole('heading', { name: 'Next supplier' })
  ).toBeInTheDocument()
  await waitFor(() => expect(refreshing).toBe(true))
  expect(
    within(
      screen.getByRole('group', { name: 'Quarantine upstreams' })
    ).queryByRole('button', { name: /Review supplier/ })
  ).not.toBeInTheDocument()
  await act(async () => {
    release()
    await waiting
  })
  await waitFor(() =>
    expect(screen.getByRole('button', { name: 'Refresh' })).toBeEnabled()
  )
  expect(
    within(
      screen.getByRole('group', { name: 'Quarantine upstreams' })
    ).queryByRole('button', { name: /Review supplier/ })
  ).not.toBeInTheDocument()
})

it('shows an empty quarantine after the last account is admitted without waiting for list refresh', async () => {
  let release!: () => void
  const waiting = new Promise<void>((resolve) => {
    release = resolve
  })
  vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: { ...upstream, status: 'approved', channel_id: 42 },
    },
  })
  await mountPool([upstream], () => waiting)
  await userEvent.click(
    await screen.findByRole('button', { name: 'Approve admission' })
  )
  await userEvent.click(
    screen.getByRole('button', { name: 'Confirm admission' })
  )
  expect(
    await screen.findByText('No quarantined upstreams')
  ).toBeInTheDocument()
  expect(
    screen.queryByRole('region', { name: 'Upstream review gallery' })
  ).not.toBeInTheDocument()
  await act(async () => {
    release()
    await waiting
  })
  await waitFor(() =>
    expect(screen.getByRole('button', { name: 'Refresh' })).toBeEnabled()
  )
  expect(screen.getByText('No quarantined upstreams')).toBeInTheDocument()
})

it('shows empty quarantine without suggesting customer traffic should test it', async () => {
  mount({
    ...response(),
    upstream: { ...upstream, last_result: undefined, can_approve: false },
    results: [],
    total: 0,
  })
  expect(await screen.findByText('No review results yet')).toBeInTheDocument()
  expect(
    screen.getByRole('switch', { name: 'Background monitoring' })
  ).toHaveAttribute('aria-checked', 'true')
  expect(
    screen.getByText(
      'The first task is queued. Later tasks run every 30 minutes.'
    )
  ).toBeInTheDocument()
})

it('pauses only the selected upstream monitoring without admitting it', async () => {
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: { ...upstream, status: 'paused', monitoring_enabled: false },
    },
  })
  mount(response())
  await userEvent.click(
    await screen.findByRole('switch', { name: 'Background monitoring' })
  )
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/channel/quarantine/17/pause',
      {},
      expect.any(Object)
    )
  )
  expect(
    post.mock.calls.some(([url]) => String(url).endsWith('/approve'))
  ).toBe(false)
})

it('shows paused review without a queued task when no selected model is eligible', async () => {
  mount({
    ...response(),
    upstream: {
      ...upstream,
      probe_models: [],
      last_result: undefined,
      can_approve: false,
    },
    results: [],
    total: 0,
  })
  expect(
    await screen.findByText(
      'Automatic review is waiting for an eligible model in the shared probe selection.'
    )
  ).toBeInTheDocument()
  expect(
    screen.queryByText(
      'The first task is queued. Later tasks run every 30 minutes.'
    )
  ).not.toBeInTheDocument()
  expect(screen.queryByText(/^Next review:/)).not.toBeInTheDocument()
})

it('allows changing the monitoring switch while the shared model selection is temporarily empty', async () => {
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: { ...upstream, status: 'paused', monitoring_enabled: false },
    },
  })
  mount({
    ...response(),
    upstream: {
      ...upstream,
      probe_models: [],
      monitoring_unavailable_reason: 'probe_selection_empty',
    },
  })
  const toggle = await screen.findByRole('switch', {
    name: 'Background monitoring',
  })
  expect(toggle).not.toHaveAttribute('aria-disabled', 'true')
  expect(
    screen.getByText(
      'Automatic probes are paused because the shared model selection is empty.'
    )
  ).toBeInTheDocument()
  await userEvent.click(toggle)
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/channel/quarantine/17/pause',
      {},
      expect.any(Object)
    )
  )
})

it('identifies selected models skipped for unsupported low reasoning without using them as review tasks', async () => {
  mount({
    ...response(),
    upstream: {
      ...upstream,
      probe_models: [],
      unsupported_probe_models: ['text-embedding-3-small'],
      monitoring_unavailable_reason: 'probe_low_unsupported',
      last_result: undefined,
      can_approve: false,
    },
    results: [],
    total: 0,
  })
  expect(
    await screen.findByText(
      'Skipped because low-reasoning text probes are unsupported: text-embedding-3-small'
    )
  ).toBeInTheDocument()
  expect(
    screen.getByText(
      'Automatic probes skipped: this route cannot send a low-reasoning text probe'
    )
  ).toBeInTheDocument()
  expect(screen.queryByText(/^Next review:/)).not.toBeInTheDocument()
})

it('shows the actual result model in review and admission while certifying only that model', async () => {
  const alternate = { ...result, model: 'gpt-6-luna', can_approve: true }
  mount({
    ...response(),
    upstream: { ...upstream, last_result: alternate },
    results: [alternate],
  })
  expect(
    await screen.findByText('Probe model: gpt-6-luna · low')
  ).toBeInTheDocument()
  await userEvent.click(
    screen.getByRole('button', { name: 'Approve admission' })
  )
  expect(
    within(screen.getByRole('alertdialog')).getByText(
      'Probe model: gpt-6-luna · low'
    )
  ).toBeInTheDocument()
  expect(
    screen.getByText(
      'Only the reviewed result model is admitted for a new upstream. Other selected models are not certified by this result.'
    )
  ).toBeInTheDocument()
})

it('refuses admission of a successful HTML result invalidated by the selected probe policy', async () => {
  const invalidated = { ...result, can_approve: false }
  mount({
    ...response(),
    upstream: { ...upstream, last_result: invalidated },
    results: [invalidated],
  })
  expect(
    await screen.findByRole('button', { name: 'Approve admission' })
  ).toBeDisabled()
  expect(screen.getByRole('button', { name: 'Inspect result' })).toBeEnabled()
})

it('allows reviewing either selected model latest result and submits the chosen model artifact', async () => {
  const firstModel = { ...result, model: 'gpt-6-astra', can_approve: true }
  const secondModel = {
    ...result,
    id: 'r2',
    model: 'gpt-6-luna',
    can_approve: true,
  }
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: { ...upstream, status: 'approved', channel_id: 42 },
    },
  })
  mount({
    ...response(),
    upstream: { ...upstream, last_result: secondModel },
    results: [secondModel, firstModel],
    total: 2,
  })
  const approvals = await screen.findAllByRole('button', {
    name: 'Approve admission',
  })
  expect(approvals).toHaveLength(2)
  expect(approvals[0]).toBeEnabled()
  expect(approvals[1]).toBeEnabled()
  await userEvent.click(approvals[1])
  expect(
    within(screen.getByRole('alertdialog')).getByText(
      'Probe model: gpt-6-astra · low'
    )
  ).toBeInTheDocument()
  await userEvent.click(
    screen.getByRole('button', { name: 'Confirm admission' })
  )
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/channel/quarantine/17/approve',
      { result_id: 'r1' },
      expect.any(Object)
    )
  )
})

it('disables a selected artifact confirmation when it becomes invalid while another model remains eligible', async () => {
  const firstModel = { ...result, model: 'gpt-6-astra', can_approve: true }
  const secondModel = {
    ...result,
    id: 'r2',
    model: 'gpt-6-luna',
    can_approve: true,
  }
  const { client } = mount({
    ...response(),
    upstream: { ...upstream, last_result: secondModel },
    results: [secondModel, firstModel],
    total: 2,
  })
  await userEvent.click(
    (await screen.findAllByRole('button', { name: 'Approve admission' }))[1]
  )
  act(() => {
    client.setQueryData(['quarantine', 1, 'results', 17, 1], {
      ...response(),
      upstream: { ...upstream, last_result: secondModel },
      results: [secondModel, { ...firstModel, can_approve: false }],
      total: 2,
    })
  })
  await waitFor(() =>
    expect(
      screen.getByRole('button', { name: 'Confirm admission' })
    ).toBeDisabled()
  )
})

it('requires explicit confirmation and sends the latest reviewed result ID', async () => {
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: { ...upstream, status: 'approved', channel_id: 42 },
    },
  })
  mount(response())
  await userEvent.click(
    await screen.findByRole('button', { name: 'Approve admission' })
  )
  expect(post).not.toHaveBeenCalled()
  await userEvent.click(
    screen.getByRole('button', { name: 'Confirm admission' })
  )
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/channel/quarantine/17/approve',
      { result_id: 'r1' },
      expect.any(Object)
    )
  )
})

it('disables an open confirmation when a newer failed result replaces the reviewed output', async () => {
  const { client } = mount(response())
  await userEvent.click(
    await screen.findByRole('button', { name: 'Approve admission' })
  )
  const failed = { ...result, id: 'r2', success: false, html: '' }
  act(() => {
    client.setQueryData(['quarantine', 1, 'results', 17, 1], {
      ...response(),
      upstream: { ...upstream, last_result: failed, can_approve: false },
      results: [failed, result],
    })
  })
  await waitFor(() =>
    expect(
      screen.getByRole('button', { name: 'Confirm admission' })
    ).toBeDisabled()
  )
  expect(
    screen.getByText(
      'The latest result or upstream state changed. Refresh and review it before approving.'
    )
  ).toBeInTheDocument()
})

it('keeps historical successful results inspectable but refuses admission after a newer failure', async () => {
  const failed = { ...result, id: 'r2', success: false, html: '' }
  mount({
    ...response(),
    upstream: { ...upstream, last_result: failed, can_approve: false },
    results: [failed, result],
    total: 2,
  })
  expect(
    await screen.findByRole('button', { name: 'Approve admission' })
  ).toBeDisabled()
  expect(
    screen
      .getAllByRole('button', { name: 'Inspect result' })
      .filter((button) => !button.hasAttribute('disabled'))
  ).toHaveLength(1)
})

it('disables mutations for read-only reviewers and preserves imported channels from deletion', async () => {
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true } })
  mount(
    {
      ...response(),
      upstream: { ...upstream, source_channel_id: 9, can_delete: false },
    },
    false,
    false
  )
  expect(
    await screen.findByRole('button', { name: 'Approve admission' })
  ).toBeDisabled()
  expect(
    screen.getByRole('switch', { name: 'Background monitoring' })
  ).toHaveAttribute('aria-disabled', 'true')
  await userEvent.click(
    screen.getByRole('switch', { name: 'Background monitoring' })
  )
  expect(post).not.toHaveBeenCalled()
  expect(
    screen.queryByRole('button', { name: 'Delete upstream' })
  ).not.toBeInTheDocument()
  expect(
    screen.getByText('Original channel #9 is preserved during quarantine.')
  ).toBeInTheDocument()
})

it('deletes an imported original channel only after its separate destructive confirmation', async () => {
  const remove = vi
    .spyOn(api, 'delete')
    .mockResolvedValue({ data: { success: true, data: { id: upstream.id } } })
  mount({
    ...response(),
    upstream: {
      ...upstream,
      source_channel_id: 9,
      can_delete: false,
      can_delete_source: true,
    },
  })
  await userEvent.click(
    await screen.findByRole('button', {
      name: 'Delete account and original channel',
    })
  )
  expect(remove).not.toHaveBeenCalled()
  expect(screen.getByRole('alertdialog')).toHaveAccessibleName(
    'Delete quarantined account and its original channel?'
  )
  expect(screen.getByRole('alertdialog')).toHaveTextContent(
    'original channel #9'
  )
  await userEvent.click(
    screen.getByRole('button', { name: 'Permanently delete both' })
  )
  await waitFor(() =>
    expect(remove).toHaveBeenCalledWith(
      '/api/channel/quarantine/17',
      expect.objectContaining({ params: { delete_source: true } })
    )
  )
})

it('never offers original-channel deletion for an already admitted account', async () => {
  mount({
    ...response(),
    upstream: {
      ...upstream,
      status: 'approved',
      source_channel_id: 9,
      can_delete_source: true,
    },
  })
  expect(
    await screen.findByRole('button', { name: 'Delete review history' })
  ).toBeInTheDocument()
  expect(
    screen.queryByRole('button', {
      name: 'Delete account and original channel',
    })
  ).not.toBeInTheDocument()
})

it('keeps ordinary quarantine deletion separate from deleting any original channel', async () => {
  const remove = vi
    .spyOn(api, 'delete')
    .mockResolvedValue({ data: { success: true, data: { id: upstream.id } } })
  mount(response())
  await userEvent.click(
    await screen.findByRole('button', { name: 'Delete upstream' })
  )
  expect(remove).not.toHaveBeenCalled()
  await userEvent.click(
    within(screen.getByRole('alertdialog')).getByRole('button', {
      name: 'Delete upstream',
    })
  )
  await waitFor(() =>
    expect(remove).toHaveBeenCalledWith(
      '/api/channel/quarantine/17',
      expect.not.objectContaining({ params: expect.anything() })
    )
  )
})

it('shows original HTML as escaped text while the restricted preview strips scripts', async () => {
  const raw =
    '<html><body><script>window.__untrusted = true</script><svg><circle/></svg></body></html>'
  mount({ ...response(), results: [{ ...result, html: raw }] })
  await userEvent.click(
    await screen.findByRole('button', { name: 'Inspect result' })
  )
  expect(screen.getByTitle('Expanded restricted HTML preview')).toHaveAttribute(
    'sandbox',
    ''
  )
  await userEvent.click(
    screen.getByRole('button', { name: 'Show original source' })
  )
  expect(screen.getByLabelText('Original HTML source')).toHaveTextContent(raw)
  expect(document.querySelector('script')).toBeNull()
})

it('loads six-result pages and switches to the requested historical page', async () => {
  const { get } = mount({ ...response(), total: 13 })
  await userEvent.click(await screen.findByRole('button', { name: 'Next' }))
  await waitFor(() =>
    expect(get).toHaveBeenLastCalledWith(
      '/api/channel/quarantine/17/results',
      expect.objectContaining({ params: { page: 2, size: 6 } })
    )
  )
})

it('disables unsupported imported-account monitoring while keeping the account isolated', async () => {
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true } })
  mount({
    ...response(),
    upstream: {
      ...upstream,
      status: 'paused',
      monitoring_enabled: false,
      monitoring_unavailable_reason: 'multikey_requires_split',
      source_channel_id: 9,
      can_delete: false,
      can_approve: false,
    },
  })
  expect(
    await screen.findByRole('switch', { name: 'Background monitoring' })
  ).toHaveAttribute('aria-disabled', 'true')
  await userEvent.click(
    screen.getByRole('switch', { name: 'Background monitoring' })
  )
  expect(post).not.toHaveBeenCalled()
  expect(
    screen.getByText('Monitoring is off. This upstream remains isolated.')
  ).toBeInTheDocument()
})

it('disables admission when refreshing previously successful results fails', async () => {
  const { get, client } = mount(response())
  expect(
    await screen.findByRole('button', { name: 'Approve admission' })
  ).toBeEnabled()
  get.mockRejectedValue(new Error('offline'))
  await act(async () => {
    await client.refetchQueries({
      queryKey: ['quarantine', 1, 'results', 17, 1],
    })
  })
  await waitFor(() =>
    expect(
      screen.getByRole('button', { name: 'Approve admission' })
    ).toBeDisabled()
  )
  expect(
    screen.getByText(
      'Refresh failed. Showing saved results; review actions are disabled until refresh succeeds.'
    )
  ).toBeInTheDocument()
})
