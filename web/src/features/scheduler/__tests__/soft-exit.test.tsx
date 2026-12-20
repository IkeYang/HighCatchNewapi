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
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import type { ReactNode } from 'react'
import { I18nextProvider } from 'react-i18next'
import { toast } from 'sonner'
import { afterEach, beforeAll, expect, it, vi } from 'vitest'

import en from '@/i18n/locales/en.json'
import fr from '@/i18n/locales/fr.json'
import ja from '@/i18n/locales/ja.json'
import ru from '@/i18n/locales/ru.json'
import viLocale from '@/i18n/locales/vi.json'
import zhTW from '@/i18n/locales/zh-TW.json'
import zh from '@/i18n/locales/zh.json'
import { api } from '@/lib/api'

import {
  ChannelStabilityStatus,
  SoftAdmissionStatus,
} from '../components/channel-stability-status'
import { HealthObservationChannelCard } from '../components/health-observation-channel'
import { RouteVisualization } from '../components/route-visualization'
import { SchedulerChannels } from '../components/scheduler-channels'
import { SoftExitButton } from '../components/soft-exit-button'
import { schedulerLabel } from '../lib/labels'
import type { RoutePlan, SchedulerChannel } from '../types'

const i18n = createInstance()
const clients: QueryClient[] = []
beforeAll(async () => {
  await i18n.init({
    lng: 'en',
    resources: { en, zhCN: zh, zhTW, fr, ja, ru, vi: viLocale },
    initAsync: false,
  })
})
afterEach(async () => {
  cleanup()
  clients.forEach((client) => client.clear())
  clients.length = 0
  vi.restoreAllMocks()
  await i18n.changeLanguage('en')
})

const channel: SchedulerChannel = {
  id: 12,
  name: 'Example account',
  status: 1,
  models: ['example-model'],
  groups: ['default'],
  priority: 1,
  weight: 1,
  rate: 0.1,
  rate_source: 'api',
  rate_fresh_until: 0,
  health: 'healthy',
  in_flight: 2,
  requests: 20,
  successes: 15,
  failures: 5,
  ewma_error: 0.25,
  consecutive_failures: 1,
  open_until: 0,
  last_seen: 0,
  cache_token_rate: null,
  avg_ttft_ms: null,
  selection_reason: 'lowest_rate',
  policy: {
    mode: 'manual',
    priority: 9,
    weight: 4,
    max_concurrency: 8,
    manual_rate: 0.12,
  },
}

function wrapper() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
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

it('requires confirmation and sends only the soft-exit flag without replacing policy', async () => {
  const put = vi.spyOn(api, 'put').mockResolvedValue({
    data: { success: true, data: { version: 2 } },
  })
  render(<SoftExitButton channel={channel} canOperate />, {
    wrapper: wrapper(),
  })
  const user = userEvent.setup()
  await user.tab()
  expect(
    screen.getByRole('button', { name: 'Soft exit Example account' })
  ).toHaveFocus()
  await user.keyboard('{Enter}')
  const dialog = await screen.findByRole('alertdialog')
  expect(dialog).toHaveTextContent(
    'Existing sessions stay on this channel while it remains enabled and compatible'
  )
  expect(dialog).toHaveTextContent('while it remains enabled and compatible')
  expect(put).not.toHaveBeenCalled()
  fireEvent.click(within(dialog).getByRole('button', { name: 'Soft exit' }))
  await waitFor(() =>
    expect(put).toHaveBeenCalledWith(
      '/api/channel/scheduler/channels/12/soft-exit',
      { enabled: true }
    )
  )
  await waitFor(() =>
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  )
})

it('restores full scheduling from manual soft exit in one click without confirmation', async () => {
  const put = vi.spyOn(api, 'put').mockResolvedValue({
    data: { success: true, data: { version: 3 } },
  })
  render(
    <SoftExitButton
      channel={{ ...channel, policy: { ...channel.policy, mode: 'drain' } }}
      canOperate
    />,
    { wrapper: wrapper() }
  )
  fireEvent.click(
    screen.getByRole('button', {
      name: 'Restore full scheduling for Example account',
    })
  )
  await waitFor(() =>
    expect(put).toHaveBeenCalledWith(
      '/api/channel/scheduler/channels/12/restore-admission'
    )
  )
  expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
})

it('keeps one-click full scheduling restoration retryable after a server rejection', async () => {
  const success = vi.spyOn(toast, 'success')
  const error = vi.spyOn(toast, 'error')
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValueOnce({
      data: { success: false, message: 'Storage is unavailable' },
    })
    .mockResolvedValueOnce({ data: { success: true, data: { version: 4 } } })
  render(
    <SoftExitButton
      channel={{ ...channel, policy: { ...channel.policy, mode: 'drain' } }}
      canOperate
    />,
    { wrapper: wrapper() }
  )
  const button = screen.getByRole('button', {
    name: 'Restore full scheduling for Example account',
  })
  fireEvent.click(button)
  await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
  await waitFor(() => expect(button).toBeEnabled())
  expect(error).toHaveBeenCalledWith('Storage is unavailable')
  expect(success).not.toHaveBeenCalled()
  fireEvent.click(button)
  await waitFor(() => expect(put).toHaveBeenCalledTimes(2))
})

it.each([0, 25, 50])(
  'offers one-click restoration at %i percent automatic admission and preserves manual soft exit',
  async (percent) => {
    const put = vi.spyOn(api, 'put').mockResolvedValue({
      data: { success: true, data: { version: 4 } },
    })
    render(
      <SoftExitButton
        channel={{ ...channel, soft_admission_percent: percent }}
        canOperate
      />,
      { wrapper: wrapper() }
    )
    expect(
      screen.getByRole('button', { name: 'Soft exit Example account' })
    ).toBeEnabled()
    const restore = screen.getByRole('button', {
      name: 'Restore full scheduling for Example account',
    })
    expect(restore).toHaveTextContent('Restore full scheduling')
    expect(
      screen.getByText(/New failures can trigger protection again/)
    ).toBeInTheDocument()
    const user = userEvent.setup()
    restore.focus()
    await user.keyboard('{Enter}')
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith(
        '/api/channel/scheduler/channels/12/restore-admission'
      )
    )
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  }
)

it.each(['open', 'half_open'])(
  'offers restoration for legacy %s circuit protection even when soft admission is full',
  (health) => {
    render(<SoftExitButton channel={{ ...channel, health }} canOperate />, {
      wrapper: wrapper(),
    })
    expect(
      screen.getByRole('button', {
        name: 'Restore full scheduling for Example account',
      })
    ).toBeEnabled()
  }
)

it('hides restoration when admission is already full and the account is healthy', () => {
  render(<SoftExitButton channel={channel} canOperate />, {
    wrapper: wrapper(),
  })
  expect(
    screen.queryByRole('button', {
      name: 'Restore full scheduling for Example account',
    })
  ).not.toBeInTheDocument()
  expect(
    screen.getByRole('button', { name: 'Soft exit Example account' })
  ).toBeEnabled()
})

it('offers restoration when a model group remains restricted despite full aggregate admission', () => {
  render(
    <SoftExitButton
      channel={{
        ...channel,
        soft_admission_percent: 100,
        model_stats: [
          {
            model: 'example-model',
            group: 'default',
            health: 'healthy',
            requests: 4,
            successes: 3,
            failures: 1,
            consecutive_failures: 1,
            soft_admission_percent: 50,
          },
        ],
      }}
      canOperate
    />,
    { wrapper: wrapper() }
  )
  expect(
    screen.getByRole('button', {
      name: 'Restore full scheduling for Example account',
    })
  ).toBeEnabled()
})

it('invalidates the scheduler snapshot, route plan and health observation after restoration', async () => {
  vi.spyOn(api, 'put').mockResolvedValue({
    data: { success: true, data: { version: 4 } },
  })
  const Wrapper = wrapper()
  const client = clients[0]
  const keys = [
    ['scheduler', 1, 'snapshot'],
    ['scheduler', 1, 'routes', 'example-model', 'default'],
    ['scheduler', 1, 'health-observation'],
  ]
  keys.forEach((key) => client.setQueryData(key, { version: 3 }))
  render(
    <SoftExitButton
      channel={{ ...channel, soft_admission_percent: 0 }}
      canOperate
    />,
    { wrapper: Wrapper }
  )
  fireEvent.click(
    screen.getByRole('button', {
      name: 'Restore full scheduling for Example account',
    })
  )
  await waitFor(() =>
    keys.forEach((key) =>
      expect(client.getQueryState(key)?.isInvalidated).toBe(true)
    )
  )
})

it('blocks restore and manual exit across views of the same account while restoration is pending', async () => {
  let resolveResponse!: (result: {
    data: { success: boolean; data: { version: number } }
  }) => void
  const response = new Promise<{
    data: { success: boolean; data: { version: number } }
  }>((resolve) => {
    resolveResponse = resolve
  })
  const put = vi.spyOn(api, 'put').mockReturnValue(response)
  const limited = { ...channel, soft_admission_percent: 25 }
  render(
    <>
      <SoftExitButton channel={limited} canOperate />
      <SoftExitButton channel={limited} canOperate />
    </>,
    { wrapper: wrapper() }
  )
  const restore = screen.getAllByRole('button', {
    name: 'Restore full scheduling for Example account',
  })
  fireEvent.click(restore[0])
  fireEvent.click(restore[1])
  await waitFor(() =>
    screen.getAllByRole('button').forEach((button) => {
      expect(button).toBeDisabled()
    })
  )
  expect(put).toHaveBeenCalledTimes(1)
  resolveResponse({ data: { success: true, data: { version: 4 } } })
  await waitFor(() =>
    screen.getAllByRole('button').forEach((button) => {
      expect(button).toBeEnabled()
    })
  )
})

it.each(['en', 'zhCN', 'zhTW', 'fr', 'ja', 'ru', 'vi'])(
  'translates the restore action and protection explanation for %s',
  async (language) => {
    await i18n.changeLanguage(language)
    render(
      <SoftExitButton
        channel={{ ...channel, soft_admission_percent: 0 }}
        canOperate
      />,
      { wrapper: wrapper() }
    )
    const key = 'Restore full scheduling'
    expect(i18n.exists(key)).toBe(true)
    expect(
      screen.getByRole('button', {
        name: i18n.t('Restore full scheduling for {{name}}', {
          name: channel.name,
        }),
      })
    ).toHaveTextContent(i18n.t(key))
    expect(
      screen.getByText(
        i18n.t(
          'Restores 100% new-session admission for all models and groups. New failures can trigger protection again.'
        )
      )
    ).toBeInTheDocument()
  }
)

it.each([
  { canOperate: false, status: 1, mode: 'auto' as const },
  { canOperate: true, status: 2, mode: 'auto' as const },
  { canOperate: true, status: 3, mode: 'auto' as const },
  { canOperate: true, status: 4, mode: 'auto' as const },
  { canOperate: true, status: 1, mode: 'paused' as const },
])(
  'disables soft exit when permissions or channel status disallow it: %j',
  (state) => {
    render(
      <SoftExitButton
        channel={{
          ...channel,
          status: state.status,
          soft_admission_percent: 0,
          policy: { ...channel.policy, mode: state.mode },
        }}
        canOperate={state.canOperate}
      />,
      { wrapper: wrapper() }
    )
    screen.getAllByRole('button').forEach((button) => {
      expect(button).toBeDisabled()
    })
  }
)

it('blocks a restore action when a refresh shows the account is quarantined', () => {
  const put = vi.spyOn(api, 'put')
  const limited = { ...channel, soft_admission_percent: 0 }
  const view = render(<SoftExitButton channel={limited} canOperate />, {
    wrapper: wrapper(),
  })
  view.rerender(
    <SoftExitButton channel={{ ...limited, status: 4 }} canOperate />
  )
  const restore = screen.getByRole('button', {
    name: 'Restore full scheduling for Example account',
  })
  expect(restore).toBeDisabled()
  fireEvent.click(restore)
  expect(put).not.toHaveBeenCalled()
})

it('blocks a stale confirmation when a refresh shows that the account was disabled', async () => {
  const put = vi.spyOn(api, 'put')
  const view = render(<SoftExitButton channel={channel} canOperate />, {
    wrapper: wrapper(),
  })
  fireEvent.click(
    screen.getByRole('button', { name: 'Soft exit Example account' })
  )
  await screen.findByRole('alertdialog')
  view.rerender(
    <SoftExitButton channel={{ ...channel, status: 2 }} canOperate />
  )
  const dialog = screen.getByRole('alertdialog')
  expect(
    within(dialog).getByRole('button', { name: 'Soft exit' })
  ).toBeDisabled()
  expect(within(dialog).getByRole('status')).toHaveTextContent(
    'no longer available'
  )
  expect(put).not.toHaveBeenCalled()
})

it('prevents duplicate saves from multiple views and allows retry after a server rejection', async () => {
  type Result = {
    data: { success: boolean; message?: string; data?: { version: number } }
  }
  let resolveResponse!: (result: Result) => void
  const response = new Promise<Result>((resolve) => {
    resolveResponse = resolve
  })
  const put = vi
    .spyOn(api, 'put')
    .mockReturnValueOnce(response)
    .mockResolvedValueOnce({ data: { success: true, data: { version: 3 } } })
  render(
    <>
      <SoftExitButton channel={channel} canOperate />
      <SoftExitButton channel={channel} canOperate />
    </>,
    { wrapper: wrapper() }
  )
  fireEvent.click(
    screen.getAllByRole('button', { name: 'Soft exit Example account' })[0]
  )
  const dialog = await screen.findByRole('alertdialog')
  fireEvent.click(within(dialog).getByRole('button', { name: 'Soft exit' }))
  await waitFor(() => {
    screen
      .getAllByRole('button', {
        name: 'Soft exit Example account',
        hidden: true,
      })
      .forEach((button) => expect(button).toBeDisabled())
    expect(
      within(dialog).getByRole('button', { name: 'Soft exit' })
    ).toBeDisabled()
  })
  resolveResponse({
    data: { success: false, message: 'Storage is unavailable' },
  })
  expect(await within(dialog).findByRole('alert')).toHaveTextContent(
    'Storage is unavailable'
  )
  const retry = within(dialog).getByRole('button', {
    name: 'Soft exit',
  })
  await waitFor(() => expect(retry).toBeEnabled())
  fireEvent.click(retry)
  await waitFor(() =>
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  )
  expect(put).toHaveBeenCalledTimes(2)
})

it('shows zero admission separately from a manual drain and displays the buffer expiry', () => {
  render(
    <ChannelStabilityStatus
      channel={{
        ...channel,
        policy: { ...channel.policy, mode: 'drain' },
        soft_admission_percent: 0,
        soft_state: 'draining',
        delivery_buffer_ms: 1000,
        delivery_buffer_until: 1793862000,
        soft_next_recovery_at: 1793860800,
      }}
    />,
    { wrapper: wrapper() }
  )
  expect(screen.getByText('Manual soft exit')).toBeInTheDocument()
  expect(screen.getByText('Automatic soft exit')).toBeInTheDocument()
  expect(
    screen.getByText('Most restricted model admission: 0%')
  ).toBeInTheDocument()
  expect(screen.getByText('1-second delivery buffer')).toBeInTheDocument()
  expect(
    screen.getByText(/Buffer ends after a quiet period/)
  ).toBeInTheDocument()
})

it.each(['zhCN', 'zhTW'])(
  'renders admission and Beijing recovery time for %s',
  async (language) => {
    await i18n.changeLanguage(language)
    render(
      <SoftAdmissionStatus
        state={{
          soft_admission_percent: 25,
          soft_state: 'reduced',
          soft_next_recovery_at: 1793860800,
        }}
      />,
      { wrapper: wrapper() }
    )
    expect(screen.getByText(/25%/)).toBeInTheDocument()
    expect(screen.getByText(/2026/)).toBeInTheDocument()
  }
)

it('provides restore and soft-exit actions that wrap within a narrow observed account card', () => {
  render(
    <HealthObservationChannelCard
      channel={{
        channel_id: 12,
        name: channel.name,
        rank: 1,
        models: ['example-model'],
        groups: ['default'],
        in_flight: false,
        queued: false,
        last_probe_at: 0,
        next_probe_at: 0,
        result_count: 0,
        unavailable_reason: '',
      }}
      routingChannel={{ ...channel, soft_admission_percent: 25 }}
      canSoftExit
      canProbe
      canQuarantine
      submitting={false}
      unavailableReason=''
      onProbe={() => undefined}
      onQuarantine={() => undefined}
    />,
    { wrapper: wrapper() }
  )
  expect(
    screen.getByRole('button', { name: 'Soft exit Example account' })
  ).toBeEnabled()
  expect(
    screen.getByRole('button', { name: 'Soft exit Example account' })
  ).toHaveClass('max-w-full', 'whitespace-normal', 'h-auto')
  const restore = screen.getByRole('button', {
    name: 'Restore full scheduling for Example account',
  })
  expect(restore).toBeEnabled()
  expect(restore).toHaveClass('max-w-full', 'whitespace-normal', 'h-auto')
  expect(restore).toHaveAccessibleDescription(
    /New failures can trigger protection again/
  )
})

it('provides the shared restore action in the scheduler account list', () => {
  render(
    <SchedulerChannels
      channels={[{ ...channel, soft_admission_percent: 0 }]}
      canOperate
      isFetching={false}
      schedulerMode='auto'
      onEdit={() => undefined}
    />,
    { wrapper: wrapper() }
  )
  expect(
    screen.getByRole('button', {
      name: 'Restore full scheduling for Example account',
    })
  ).toBeEnabled()
})

it('provides the shared restore action for an automatically excluded route candidate', async () => {
  const plan: RoutePlan = {
    model: 'example-model',
    group: 'default',
    mode: 'auto',
    generated_at: 0,
    affinity_first: true,
    preview_only: false,
    groups: [
      {
        kind: 'isolated',
        rank: 1,
        candidates: [
          {
            channel_id: channel.id,
            name: channel.name,
            effective_priority: 1,
            effective_weight: 1,
            native_priority: 1,
            native_weight: 1,
            rate: 0.1,
            rate_source: 'api',
            health: 'healthy',
            policy_mode: 'auto',
            in_flight: 0,
            max_concurrency: 0,
            reason: 'soft_auto_drain',
            soft_admission_percent: 0,
          },
        ],
      },
    ],
  }
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: plan },
  })
  render(
    <RouteVisualization
      channels={[{ ...channel, soft_admission_percent: 0 }]}
      autoRefresh={false}
      canOperate
    />,
    { wrapper: wrapper() }
  )
  expect(
    await screen.findByRole('button', {
      name: 'Restore full scheduling for Example account',
    })
  ).toBeEnabled()
})

it('labels an administrator restoration as a manual scheduling change', () => {
  expect(schedulerLabel('manual_admission_restored', i18n.t)).toBe(
    'Full scheduling manually restored'
  )
})
