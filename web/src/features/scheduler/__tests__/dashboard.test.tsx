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
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import { createInstance } from 'i18next'
import type { ReactNode } from 'react'
import { I18nextProvider } from 'react-i18next'
import { afterEach, beforeAll, expect, it, vi } from 'vitest'

import en from '@/i18n/locales/en.json'
import zh from '@/i18n/locales/zh.json'
import { api } from '@/lib/api'

import { GroupHealth, IdleProbeStatus } from '../components/group-health'
import { ModelGroupHealthStatus } from '../components/model-group-health'
import { RecoveryStatus } from '../components/recovery-status'
import { RouteVisualization } from '../components/route-visualization'
import { SchedulerHistory } from '../components/scheduler-history'
import { SchedulerSummary } from '../components/scheduler-summary'
import { schedulerLabel } from '../lib/labels'
import type {
  SchedulerSnapshot,
  SchedulerChannel,
  RouteCandidate,
} from '../types'

const i18n = createInstance()
const clients: QueryClient[] = []
beforeAll(async () => {
  await i18n.init({ lng: 'en', resources: { en, zh }, initAsync: false })
})
afterEach(async () => {
  cleanup()
  clients.forEach((client) => client.clear())
  clients.length = 0
  vi.restoreAllMocks()
  await i18n.changeLanguage('en')
})

function wrapper() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  clients.push(client)
  return function Wrapper(props: { children: ReactNode }) {
    return (
      <I18nextProvider i18n={i18n}>
        <QueryClientProvider client={client}>
          {props.children}
        </QueryClientProvider>
      </I18nextProvider>
    )
  }
}

const summary: SchedulerSnapshot['summary'] = {
  channels: 2,
  enabled: 2,
  in_flight: 0,
  requests: 0,
  successes: 0,
  failures: 0,
  input_tokens: 0,
  cache_read_tokens: 0,
  cache_token_rate: 0,
}

const openChannel: SchedulerChannel = {
  id: 9,
  name: 'Circuit upstream',
  status: 1,
  models: ['gpt-6-astra'],
  groups: ['default'],
  priority: 0,
  weight: 1,
  rate: 0.12,
  rate_source: 'api',
  rate_fresh_until: 0,
  health: 'open',
  in_flight: 0,
  requests: 3,
  successes: 0,
  failures: 3,
  ewma_error: 1,
  consecutive_failures: 3,
  open_until: 0,
  last_seen: 0,
  cache_token_rate: null,
  avg_ttft_ms: null,
  selection_reason: 'circuit_open',
  policy: {
    mode: 'auto',
    priority: null,
    weight: null,
    max_concurrency: 0,
    manual_rate: null,
  },
  model_stats: [
    {
      model: 'gpt-6-astra',
      group: 'default',
      health: 'open',
      requests: 3,
      successes: 0,
      failures: 3,
      consecutive_failures: 3,
      recovery_reason: 'recovery_blocked_cheaper',
    },
  ],
}

it('offers manual detection beside an open circuit without opening its health dialog', async () => {
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true, data: { requested: true } } })
  render(<ModelGroupHealthStatus channel={openChannel} canOperate />, {
    wrapper: wrapper(),
  })
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: /Detect now/ }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/channel/scheduler/channels/9/probe',
      { model: 'gpt-6-astra', group: 'default' }
    )
  )
  expect(await screen.findByRole('status')).toHaveTextContent(
    'Detection queued'
  )
})

it('shows an eligible circuit ahead of unselected historical circuits in the channel summary', () => {
  const entry = openChannel.model_stats?.[0]
  if (!entry) throw new Error('Missing fixture model stats')
  const history = ['old-a', 'old-b', 'old-c'].map((model) => ({
    ...entry,
    model,
    recovery_reason: 'probe_model_not_selected',
  }))
  render(
    <ModelGroupHealthStatus
      channel={{ ...openChannel, model_stats: [...history, entry] }}
      canOperate
    />,
    { wrapper: wrapper() }
  )
  expect(
    screen.getByRole('button', { name: /Detect now.*gpt-6-astra/ })
  ).toBeEnabled()
})

it.each([
  ['read-only access', false, 'recovery_blocked_cheaper', false],
  ['unselected model', true, 'probe_model_not_selected', false],
  ['running probe', true, 'recovery_probe_in_flight', true],
  ['queued probe', true, 'manual_probe_requested', false],
])(
  'keeps manual detection visible but disabled for %s',
  (_label, canOperate, reason, inFlight) => {
    const stats = openChannel.model_stats?.[0]
    if (!stats) throw new Error('Missing fixture model stats')
    const entry = {
      ...stats,
      recovery_reason: reason,
      recovery_probe_in_flight: inFlight,
    }
    render(
      <ModelGroupHealthStatus
        channel={{ ...openChannel, model_stats: [entry] }}
        canOperate={canOperate}
      />,
      { wrapper: wrapper() }
    )
    expect(screen.getByRole('button', { name: /Detect now/ })).toBeDisabled()
  }
)

it('retains the manual detection action and explains a rejected request', async () => {
  vi.spyOn(api, 'post').mockResolvedValue({
    data: { success: false, message: 'Probe is unavailable' },
  })
  render(<ModelGroupHealthStatus channel={openChannel} canOperate />, {
    wrapper: wrapper(),
  })
  fireEvent.click(screen.getByRole('button', { name: /Detect now/ }))
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Probe is unavailable'
  )
  expect(screen.getByRole('button', { name: /Detect now/ })).toBeEnabled()
})

it('locks manual detection after the first successful confirmation so two follow-up checks run automatically', () => {
  const stats = openChannel.model_stats?.[0]
  if (!stats) throw new Error('Missing fixture model stats')
  const entry = {
    ...stats,
    health: 'half_open',
    recovery_stage: 1,
    recovery_reason: 'recovery_probe_success',
  }
  render(
    <ModelGroupHealthStatus
      channel={{ ...openChannel, model_stats: [entry] }}
      canOperate
    />,
    { wrapper: wrapper() }
  )
  expect(screen.getByRole('button', { name: /Detect now/ })).toBeDisabled()
  expect(
    screen.getByText(/Two automatic confirmations remain/)
  ).toBeInTheDocument()
})

it('renders a detection action for an excluded open route candidate', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: {
        model: 'gpt-6-astra',
        group: 'default',
        mode: 'auto',
        generated_at: 0,
        affinity_first: true,
        preview_only: true,
        groups: [
          {
            kind: 'isolated',
            rank: 0,
            candidates: [
              {
                channel_id: 9,
                name: 'Circuit upstream',
                effective_priority: 0,
                effective_weight: 1,
                native_priority: 0,
                native_weight: 1,
                rate: 0.12,
                rate_source: 'api',
                health: 'open',
                policy_mode: 'auto',
                in_flight: 0,
                max_concurrency: 0,
                reason: 'circuit_open',
                recovery_reason: 'recovery_blocked_cheaper',
              },
            ],
          },
        ],
      },
    },
  })
  render(
    <RouteVisualization
      channels={[openChannel]}
      autoRefresh={false}
      canOperate
    />,
    { wrapper: wrapper() }
  )
  expect(
    await screen.findByRole('button', { name: /Detect now/ })
  ).toBeEnabled()
})

it.each(['api', 'manual', 'unknown', 'stale', 'name_suffix_fallback'])(
  'keeps the manual rate action available for %s pricing',
  async (source) => {
    const get = vi.spyOn(api, 'get').mockResolvedValue({
      data: {
        success: true,
        data: {
          model: 'gpt-6-astra',
          group: 'default',
          mode: 'auto',
          generated_at: 0,
          affinity_first: true,
          preview_only: true,
          groups: [
            {
              kind: 'preferred',
              rank: 1,
              candidates: [
                {
                  channel_id: 17,
                  name: 'Unverified upstream',
                  effective_priority: 0,
                  effective_weight: 1,
                  native_priority: 0,
                  native_weight: 1,
                  rate: source === 'unknown' ? null : 0.07,
                  rate_source: source,
                  health: 'healthy',
                  policy_mode: 'auto',
                  in_flight: 0,
                  max_concurrency: 0,
                  reason: 'unverified_rate',
                },
              ],
            },
          ],
        },
      },
    })
    const onEdit = vi.fn()
    const channel: SchedulerChannel = {
      ...openChannel,
      id: 17,
      name: 'Unverified upstream',
      health: 'healthy',
      policy: {
        ...openChannel.policy,
        manual_rate: null,
      },
    }
    render(
      <RouteVisualization
        channels={[channel]}
        autoRefresh={false}
        canOperate
        onEdit={onEdit}
      />,
      { wrapper: wrapper() }
    )

    fireEvent.click(
      await screen.findByRole('button', { name: 'Set manual rate' })
    )
    expect(onEdit).toHaveBeenCalledWith(channel)
    expect(
      screen.getByText(
        'Blank uses the upstream price source. A manual rate overrides it until cleared.'
      )
    ).toBeInTheDocument()
    expect(get).toHaveBeenCalled()
  }
)

it('translates idle probe starts without labelling all background probes as recovery', async () => {
  expect(schedulerLabel('probe', i18n.t)).toBe('Background probe')
  expect(schedulerLabel('idle_probe_started', i18n.t)).toBe(
    'Idle keepalive started'
  )
  expect(schedulerLabel('recovery_probe_started', i18n.t)).toBe(
    'Recovery probe started'
  )
  expect(schedulerLabel('recovery_probe_in_flight', i18n.t)).toBe(
    'Recovery probe already running'
  )
  await i18n.changeLanguage('zh')
  expect(schedulerLabel('probe', i18n.t)).toBe('后台探测')
  expect(schedulerLabel('idle_probe_started', i18n.t)).toBe('空闲保活已开始')
})

it('shows missing success and cache samples as unknown instead of zero percent', () => {
  render(<SchedulerSummary summary={summary} />, { wrapper: wrapper() })
  expect(screen.getAllByText('—')).toHaveLength(2)
  expect(screen.queryByText('0%')).not.toBeInTheDocument()
})

it('uses the aggregate token-weighted cache ratio and responds to language changes', async () => {
  render(
    <SchedulerSummary
      summary={{
        ...summary,
        requests: 4,
        successes: 3,
        failures: 1,
        input_tokens: 1000,
        cache_read_tokens: 850,
        cache_token_rate: 0.85,
      }}
    />,
    { wrapper: wrapper() }
  )
  expect(screen.getByText('85%')).toBeInTheDocument()
  expect(screen.getByText('75%')).toBeInTheDocument()
  await i18n.changeLanguage('zh')
  expect(await screen.findByText('输入缓存比例')).toBeInTheDocument()
})

it('retains deleted channel names and sends history filters and pagination to the server', async () => {
  const get = vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: {
        items: [
          {
            id: 91,
            timestamp: 1793599350,
            type: 'channel_deleted',
            channel_id: 12,
            channel_name: 'Retired upstream',
            reason: 'channel_removed',
          },
        ],
        page: 1,
        page_size: 20,
        total: 45,
      },
    },
  })
  render(<SchedulerHistory autoRefresh={false} userId={1} />, {
    wrapper: wrapper(),
  })
  expect(await screen.findByText('Retired upstream · #12')).toBeInTheDocument()
  fireEvent.change(screen.getByLabelText('Channel ID'), {
    target: { value: '12' },
  })
  fireEvent.click(screen.getByRole('button', { name: 'Apply filters' }))
  await waitFor(() =>
    expect(get).toHaveBeenLastCalledWith(
      '/api/channel/scheduler/history',
      expect.objectContaining({
        params: { page: 1, page_size: 20, channel_id: 12, type: undefined },
      })
    )
  )
  await waitFor(() =>
    expect(
      screen.getByRole('button', { name: 'Go to next page' })
    ).toBeEnabled()
  )
  fireEvent.click(screen.getByRole('button', { name: 'Go to next page' }))
  await waitFor(() =>
    expect(get).toHaveBeenLastCalledWith(
      '/api/channel/scheduler/history',
      expect.objectContaining({
        params: { page: 2, page_size: 20, channel_id: 12, type: undefined },
      })
    )
  )
})

it('shows a history read failure with an explicit retry action', async () => {
  vi.spyOn(api, 'get').mockRejectedValue(new Error('Offline'))
  render(<SchedulerHistory autoRefresh={false} userId={1} />, {
    wrapper: wrapper(),
  })
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Failed to load scheduling history'
  )
  expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled()
})

it('rejects a non-positive history channel filter without requesting it', () => {
  const get = vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: { items: [], page: 1, page_size: 20, total: 0 },
    },
  })
  render(<SchedulerHistory autoRefresh={false} userId={1} />, {
    wrapper: wrapper(),
  })
  fireEvent.change(screen.getByLabelText('Channel ID'), {
    target: { value: '-1' },
  })
  expect(screen.getByRole('button', { name: 'Apply filters' })).toBeDisabled()
  expect(get).not.toHaveBeenCalledWith(
    '/api/channel/scheduler/history',
    expect.objectContaining({
      params: expect.objectContaining({ channel_id: -1 }),
    })
  )
})

it.each([
  ['recovery_blocked_cheaper', 'Recovery paused: cheaper candidate available'],
  [
    'recovery_waiting_cheaper_confirmation',
    'Waiting for cheaper channel confirmation',
  ],
])(
  'shows recovery progress for %s without promising a stale deadline',
  (reason, message) => {
    render(
      <RecoveryStatus
        health='open'
        state={{
          recovery_stage: 1,
          recovery_reason: reason,
          next_probe_at: 1793599350,
        }}
      />,
      { wrapper: wrapper() }
    )
    expect(screen.getByText('Recovery checks: 1/3')).toBeInTheDocument()
    expect(screen.getByText(message)).toBeInTheDocument()
    expect(screen.queryByText(/Earliest probe:/)).not.toBeInTheDocument()
  }
)

it('renders server-ranked routing tiers without reordering by native priority', async () => {
  const baseChannel: SchedulerChannel = {
    id: 1,
    name: 'Expensive upstream',
    status: 1,
    models: ['example-model'],
    groups: ['default'],
    priority: 99,
    weight: 1,
    rate: 0.2,
    rate_source: 'api',
    rate_fresh_until: 0,
    health: 'healthy',
    in_flight: 0,
    requests: 1,
    successes: 1,
    failures: 0,
    ewma_error: 0,
    consecutive_failures: 0,
    open_until: 0,
    last_seen: 0,
    cache_token_rate: null,
    avg_ttft_ms: null,
    selection_reason: 'lowest_rate',
    policy: {
      mode: 'auto',
      priority: null,
      weight: null,
      max_concurrency: 2,
      manual_rate: null,
    },
  }
  const cheaperChannel = {
    ...baseChannel,
    id: 2,
    name: 'Cheaper upstream',
    priority: 1,
    rate: 0.1,
  }
  const baseCandidate: RouteCandidate = {
    channel_id: 1,
    name: baseChannel.name,
    effective_priority: 0,
    effective_weight: 1,
    native_priority: 99,
    native_weight: 1,
    rate: 0.2,
    rate_source: 'api',
    health: 'healthy',
    policy_mode: 'auto',
    in_flight: 0,
    max_concurrency: 2,
    reason: 'lowest_rate',
  }
  const get = vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: {
        model: 'example-model',
        group: 'default',
        mode: 'auto',
        generated_at: 1793599350,
        affinity_first: true,
        preview_only: true,
        groups: [
          {
            kind: 'preferred',
            rank: 1,
            candidates: [
              {
                ...baseCandidate,
                channel_id: 2,
                name: cheaperChannel.name,
                rate: 0.1,
                native_priority: 1,
              },
            ],
          },
          { kind: 'backup', rank: 2, candidates: [baseCandidate] },
        ],
      },
    },
  })
  render(
    <RouteVisualization
      channels={[baseChannel, cheaperChannel]}
      autoRefresh={false}
      userId={1}
    />,
    { wrapper: wrapper() }
  )
  const cheaper = await screen.findByText('Cheaper upstream', { exact: false })
  const expensive = screen.getByText('Expensive upstream', { exact: false })
  expect(
    cheaper.compareDocumentPosition(expensive) &
      Node.DOCUMENT_POSITION_FOLLOWING
  ).toBeTruthy()
  expect(screen.getByText('Preferred tier')).toBeInTheDocument()
  expect(screen.getByText('Backup tier')).toBeInTheDocument()
  const flow = screen.getByRole('region', {
    name: 'New-session routing flow. Scroll horizontally to see more tiers.',
  })
  expect(flow).toHaveAttribute('tabindex', '0')
  expect(flow).toHaveClass('overflow-x-auto')
  expect(get).toHaveBeenCalledWith(
    '/api/channel/scheduler/routes',
    expect.objectContaining({
      params: { model: 'example-model', group: 'default' },
    })
  )
})

it('distinguishes unverified group candidates from verified availability', () => {
  render(
    <GroupHealth
      plan={{
        model: 'gpt-6-astra',
        group: 'default',
        mode: 'auto',
        generated_at: 0,
        affinity_first: true,
        preview_only: true,
        groups: [],
        readiness: 'unverified',
        healthy_candidates: 0,
        idle_probe_top_n: 2,
        idle_probe_interval_minutes: 30,
      }}
    />,
    { wrapper: wrapper() }
  )
  expect(screen.getByRole('status')).toHaveTextContent(
    'Group availability awaits verification'
  )
  expect(screen.getByRole('status')).toHaveTextContent(
    '0 candidates succeeded within 30 minutes'
  )
  expect(
    screen.queryByText('Group has recent successful candidates')
  ).not.toBeInTheDocument()
})

it('shows model-group idle probe failures and the Beijing-time schedule', () => {
  render(
    <IdleProbeStatus
      state={{
        idle_probe_monitored: true,
        idle_probe_failures: 2,
        idle_probe_next_at: 1793664000,
        idle_probe_reason: 'idle_probe_waiting_interval',
      }}
    />,
    { wrapper: wrapper() }
  )
  expect(
    screen.getByText('Consecutive probe failures: 2/3')
  ).toBeInTheDocument()
  expect(
    screen.getByText('Waiting for idle health interval')
  ).toBeInTheDocument()
  expect(
    screen.getByText('Idle health checks (Beijing time)')
  ).toBeInTheDocument()
})

it('explains why an unselected model is skipped without implying a scheduled probe', () => {
  render(
    <IdleProbeStatus
      state={{
        idle_probe_monitored: false,
        idle_probe_next_at: 0,
        idle_probe_reason: 'probe_model_not_selected',
      }}
    />,
    { wrapper: wrapper() }
  )
  expect(
    screen.getByText('Automatic probes skipped: model not selected')
  ).toBeInTheDocument()
  expect(
    screen.queryByText(/Consecutive probe failures/)
  ).not.toBeInTheDocument()
  expect(screen.queryByText(/Earliest probe/)).not.toBeInTheDocument()
})
