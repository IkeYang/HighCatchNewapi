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
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import type { ReactNode } from 'react'
import { I18nextProvider } from 'react-i18next'
import { afterEach, beforeAll, expect, it, vi } from 'vitest'

import en from '@/i18n/locales/en.json'
import { api } from '@/lib/api'

import { setSchedulerConfig } from '../api'
import { ChannelPolicyDialog } from '../components/channel-policy-dialog'
import { CircuitBreakerSettings } from '../components/circuit-breaker-settings'
import { IdleProbeStatus } from '../components/group-health'
import { RecoverySettings } from '../components/recovery-settings'
import type { SchedulerChannel } from '../types'

const i18n = createInstance()
beforeAll(async () => {
  await i18n.init({ lng: 'en', resources: { en }, initAsync: false })
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

const channel: SchedulerChannel = {
  id: 12,
  name: 'Example channel',
  status: 1,
  models: ['example-model'],
  groups: ['default'],
  priority: 1,
  weight: 1,
  rate: 0.135,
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

function wrapper() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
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

it('keeps an unsaved policy draft when refreshed channel data arrives', () => {
  const props = {
    channel,
    schedulerMode: 'manual' as const,
    channelExists: true,
    canOperate: true,
    onClose: vi.fn(),
  }
  const view = render(<ChannelPolicyDialog {...props} />, {
    wrapper: wrapper(),
  })
  fireEvent.change(screen.getByLabelText('Weight override'), {
    target: { value: '7' },
  })
  view.rerender(
    <ChannelPolicyDialog
      {...props}
      channel={{ ...channel, policy: { ...channel.policy, weight: 88 } }}
    />
  )
  expect(screen.getByLabelText('Weight override')).toHaveValue('7')
})

it('disables saving when a channel is removed while its editor is open', () => {
  const props = {
    channel,
    schedulerMode: 'manual' as const,
    channelExists: true,
    canOperate: true,
    onClose: vi.fn(),
  }
  const view = render(<ChannelPolicyDialog {...props} />, {
    wrapper: wrapper(),
  })
  view.rerender(<ChannelPolicyDialog {...props} channelExists={false} />)
  expect(screen.getByRole('button', { name: 'Save policy' })).toBeDisabled()
  expect(screen.getByRole('alert')).toHaveTextContent(
    'This channel was deleted'
  )
})

it('preserves the form and exposes a rejected server save', async () => {
  vi.spyOn(api, 'put').mockResolvedValue({
    data: { success: false, message: 'Policy storage unavailable' },
  })
  const close = vi.fn()
  render(
    <ChannelPolicyDialog
      channel={channel}
      schedulerMode='manual'
      channelExists
      canOperate
      onClose={close}
    />,
    { wrapper: wrapper() }
  )
  fireEvent.change(screen.getByLabelText('Manual procurement rate'), {
    target: { value: '0.135' },
  })
  await userEvent.click(screen.getByRole('button', { name: 'Save policy' }))
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Policy storage unavailable'
  )
  expect(screen.getByLabelText('Manual procurement rate')).toHaveValue('0.135')
  expect(close).not.toHaveBeenCalled()
})

it('saves explicit zero and nullable overrides and closes only after success', async () => {
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true, data: { version: 2 } } })
  const close = vi.fn()
  render(
    <ChannelPolicyDialog
      channel={channel}
      schedulerMode='manual'
      channelExists
      canOperate
      onClose={close}
    />,
    { wrapper: wrapper() }
  )
  fireEvent.change(screen.getByLabelText('Weight override'), {
    target: { value: '0' },
  })
  await userEvent.click(screen.getByRole('button', { name: 'Save policy' }))
  await waitFor(() => expect(close).toHaveBeenCalledOnce())
  expect(put).toHaveBeenCalledWith('/api/channel/scheduler/channels/12', {
    mode: 'auto',
    priority: null,
    weight: 0,
    manual_rate: null,
    max_concurrency: 2,
    reason: '',
  })
})

it.each([
  { initial: null, input: '0.08', expected: 0.08 },
  { initial: 0.08, input: '', expected: null },
])(
  'saves manual rate $input in automatic mode without changing other policies',
  async ({ initial, input, expected }) => {
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true, data: { version: 2 } } })
    const close = vi.fn()
    render(
      <ChannelPolicyDialog
        channel={{
          ...channel,
          policy: { ...channel.policy, manual_rate: initial },
        }}
        schedulerMode='auto'
        channelExists
        canOperate
        onClose={close}
      />,
      { wrapper: wrapper() }
    )
    fireEvent.change(screen.getByLabelText('Manual procurement rate'), {
      target: { value: input },
    })
    await userEvent.click(screen.getByRole('button', { name: 'Save policy' }))
    await waitFor(() => expect(close).toHaveBeenCalledOnce())
    expect(put).toHaveBeenCalledWith('/api/channel/scheduler/channels/12', {
      ...channel.policy,
      manual_rate: expected,
      reason: '',
    })
  }
)

it('keeps operation controls disabled for a read-only operator', () => {
  render(
    <ChannelPolicyDialog
      channel={channel}
      schedulerMode='manual'
      channelExists
      canOperate={false}
      onClose={vi.fn()}
    />,
    { wrapper: wrapper() }
  )
  expect(screen.getByRole('button', { name: 'Save policy' })).toBeDisabled()
  expect(screen.getByLabelText('Weight override')).toBeDisabled()
})

it('disables inactive automatic overrides while keeping procurement and capacity editable', () => {
  render(
    <ChannelPolicyDialog
      channel={channel}
      schedulerMode='auto'
      channelExists
      canOperate
      onClose={vi.fn()}
    />,
    { wrapper: wrapper() }
  )
  expect(screen.getByLabelText('Priority override')).toBeDisabled()
  expect(screen.getByLabelText('Weight override')).toBeDisabled()
  expect(screen.getByLabelText('Manual procurement rate')).toBeEnabled()
  expect(screen.getByLabelText('Maximum in-flight requests')).toBeEnabled()
  expect(screen.getByRole('alert')).toHaveTextContent('retained but inactive')
})

it('saves all four circuit breaker limits as one independent configuration patch', async () => {
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true, data: { version: 2 } } })
  render(
    <CircuitBreakerSettings
      settings={{
        consecutive_failure_threshold: 3,
        error_rate_window: 20,
        error_rate_threshold_percent: 50,
        idle_probe_failure_threshold: 3,
      }}
      disabled={false}
      onSave={setSchedulerConfig}
    />,
    { wrapper: wrapper() }
  )
  fireEvent.change(
    screen.getByLabelText('Consecutive request failures to open circuit'),
    { target: { value: '5' } }
  )
  fireEvent.change(screen.getByLabelText('Recent request window (count)'), {
    target: { value: '40' },
  })
  fireEvent.change(
    screen.getByLabelText('Failure rate threshold (at least %)'),
    { target: { value: '60' } }
  )
  fireEvent.change(
    screen.getByLabelText('Consecutive idle probe failures to open circuit'),
    { target: { value: '2' } }
  )
  await userEvent.click(
    screen.getByRole('button', { name: 'Save circuit breaker conditions' })
  )
  await waitFor(() =>
    expect(put).toHaveBeenCalledWith('/api/channel/scheduler/config', {
      consecutive_failure_threshold: 5,
      error_rate_window: 40,
      error_rate_threshold_percent: 60,
      idle_probe_failure_threshold: 2,
    })
  )
  expect(put).toHaveBeenCalledTimes(1)
})

it.each([
  ['Consecutive request failures to open circuit', '0'],
  ['Recent request window (count)', '1001'],
  ['Failure rate threshold (at least %)', '101'],
  ['Consecutive idle probe failures to open circuit', '1.5'],
])(
  'rejects invalid circuit breaker input %s = %s before saving',
  async (label, value) => {
    const save = vi.fn().mockResolvedValue(undefined)
    render(
      <CircuitBreakerSettings
        settings={{
          consecutive_failure_threshold: 3,
          error_rate_window: 20,
          error_rate_threshold_percent: 50,
          idle_probe_failure_threshold: 3,
        }}
        disabled={false}
        onSave={save}
      />,
      { wrapper: wrapper() }
    )
    fireEvent.change(screen.getByLabelText(label), { target: { value } })
    await userEvent.click(
      screen.getByRole('button', { name: 'Save circuit breaker conditions' })
    )
    await waitFor(() =>
      expect(screen.getByLabelText(label)).toHaveAttribute(
        'aria-invalid',
        'true'
      )
    )
    expect(save).not.toHaveBeenCalled()
  }
)

it('retains a circuit breaker draft across refresh and rejected save, then allows retry', async () => {
  const settings = {
    consecutive_failure_threshold: 3,
    error_rate_window: 20,
    error_rate_threshold_percent: 50,
    idle_probe_failure_threshold: 3,
  }
  const save = vi
    .fn()
    .mockRejectedValueOnce(new Error('save rejected'))
    .mockResolvedValueOnce(undefined)
  const view = render(
    <CircuitBreakerSettings
      settings={settings}
      disabled={false}
      onSave={save}
    />,
    { wrapper: wrapper() }
  )
  fireEvent.change(screen.getByLabelText('Recent request window (count)'), {
    target: { value: '30' },
  })
  view.rerender(
    <CircuitBreakerSettings
      settings={{ ...settings, error_rate_window: 25 }}
      disabled={false}
      onSave={save}
    />
  )
  expect(screen.getByLabelText('Recent request window (count)')).toHaveValue(30)
  await userEvent.click(
    screen.getByRole('button', { name: 'Save circuit breaker conditions' })
  )
  await waitFor(() => expect(screen.getByRole('alert')).toBeInTheDocument())
  expect(screen.getByLabelText('Recent request window (count)')).toHaveValue(30)
  await userEvent.click(
    screen.getByRole('button', { name: 'Save circuit breaker conditions' })
  )
  await waitFor(() => expect(save).toHaveBeenCalledTimes(2))
  expect(save).toHaveBeenLastCalledWith({ ...settings, error_rate_window: 30 })
})

it('disables circuit breaker edits for read-only access', () => {
  render(
    <CircuitBreakerSettings
      settings={{
        consecutive_failure_threshold: 3,
        error_rate_window: 20,
        error_rate_threshold_percent: 50,
        idle_probe_failure_threshold: 3,
      }}
      disabled
      onSave={vi.fn()}
    />,
    { wrapper: wrapper() }
  )
  for (const input of screen.getAllByRole('spinbutton')) {
    expect(input).toBeDisabled()
  }
  expect(
    screen.getByRole('button', { name: 'Save circuit breaker conditions' })
  ).toBeDisabled()
})

it('shows the configured idle failure threshold on routing cards', () => {
  render(
    <IdleProbeStatus
      state={{
        idle_probe_monitored: true,
        idle_probe_failures: 2,
        idle_probe_failure_threshold: 5,
      }}
    />,
    { wrapper: wrapper() }
  )
  expect(
    screen.getByText('Consecutive probe failures: 2/5')
  ).toBeInTheDocument()
  expect(
    screen.queryByText('Consecutive probe failures: 2/3')
  ).not.toBeInTheDocument()
})

it('renders the first-event timeout with an accessible label and saves valid seconds', async () => {
  const save = vi.fn().mockResolvedValue(undefined)
  render(
    <RecoverySettings
      minutes={30}
      disabled={false}
      onSave={vi.fn()}
      firstEventSeconds={20}
      onSaveFirstEvent={save}
    />,
    { wrapper: wrapper() }
  )
  const input = screen.getByLabelText('First upstream event timeout (seconds)')
  fireEvent.change(input, { target: { value: '15' } })
  await userEvent.click(
    screen.getByRole('button', { name: 'Save first event timeout' })
  )
  await waitFor(() => expect(save).toHaveBeenCalledWith(15))
})

it('retains the first-event timeout draft and shows a rejected save', async () => {
  const save = vi.fn().mockRejectedValue(new Error('Timeout save unavailable'))
  render(
    <RecoverySettings
      minutes={30}
      disabled={false}
      onSave={vi.fn()}
      firstEventSeconds={20}
      onSaveFirstEvent={save}
    />,
    { wrapper: wrapper() }
  )
  const input = screen.getByLabelText('First upstream event timeout (seconds)')
  fireEvent.change(input, { target: { value: '15' } })
  await userEvent.click(
    screen.getByRole('button', { name: 'Save first event timeout' })
  )
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Timeout save unavailable'
  )
  expect(input).toHaveValue(15)
})

it('keeps an edited recovery interval when polling returns a new configuration', () => {
  const onSave = vi.fn().mockResolvedValue(undefined)
  const view = render(
    <RecoverySettings minutes={30} disabled={false} onSave={onSave} />,
    { wrapper: wrapper() }
  )
  fireEvent.change(screen.getByLabelText('Peak recovery interval (minutes)'), {
    target: { value: '45' },
  })
  view.rerender(
    <RecoverySettings minutes={60} disabled={false} onSave={onSave} />
  )
  expect(screen.getByLabelText('Peak recovery interval (minutes)')).toHaveValue(
    45
  )
})

it('keeps the interval draft and displays a failed save', async () => {
  const onSave = vi
    .fn()
    .mockRejectedValue(new Error('Configuration storage unavailable'))
  render(<RecoverySettings minutes={30} disabled={false} onSave={onSave} />, {
    wrapper: wrapper(),
  })
  fireEvent.change(screen.getByLabelText('Peak recovery interval (minutes)'), {
    target: { value: '45' },
  })
  await userEvent.click(
    screen.getByRole('button', { name: 'Save recovery interval' })
  )
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Configuration storage unavailable'
  )
  expect(screen.getByLabelText('Peak recovery interval (minutes)')).toHaveValue(
    45
  )
})

it.each(['0', '1441', '1.5'])(
  'rejects an invalid recovery interval %s before a write',
  async (value) => {
    const onSave = vi.fn().mockResolvedValue(undefined)
    render(<RecoverySettings minutes={30} disabled={false} onSave={onSave} />, {
      wrapper: wrapper(),
    })
    fireEvent.change(
      screen.getByLabelText('Peak recovery interval (minutes)'),
      { target: { value } }
    )
    await userEvent.click(
      screen.getByRole('button', { name: 'Save recovery interval' })
    )
    expect(onSave).not.toHaveBeenCalled()
  }
)

it('updates mode and recovery interval independently without overwriting the other setting', async () => {
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true, data: { version: 3 } } })
  await setSchedulerConfig({ mode: 'auto' })
  expect(put).toHaveBeenLastCalledWith('/api/channel/scheduler/config', {
    mode: 'auto',
  })
  await setSchedulerConfig({ peak_recovery_interval_minutes: 45 })
  expect(put).toHaveBeenLastCalledWith('/api/channel/scheduler/config', {
    peak_recovery_interval_minutes: 45,
  })
})
