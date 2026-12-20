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
  act,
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
import { afterEach, beforeAll, expect, it, vi } from 'vitest'

import en from '@/i18n/locales/en.json'
import zh from '@/i18n/locales/zh.json'
import { api } from '@/lib/api'

import { HealthObservation } from '../components/health-observation'
import { HealthObservationSettings } from '../components/health-observation-settings'
import type { HealthObservationSnapshot } from '../health-observation-types'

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

function createWrapper() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  clients.push(client)
  return {
    client,
    wrapper: function Wrapper(props: { children: ReactNode }) {
      return (
        <I18nextProvider i18n={i18n}>
          <QueryClientProvider client={client}>
            {props.children}
          </QueryClientProvider>
        </I18nextProvider>
      )
    },
  }
}

function snapshot(): HealthObservationSnapshot {
  return {
    top_n: 5,
    interval_seconds: 7200,
    probe_models: ['gpt-6-astra'],
    unavailable_reason: '',
    channels: [
      {
        channel_id: 9,
        name: 'Primary account',
        rank: 1,
        models: ['gpt-6-astra'],
        groups: ['default'],
        in_flight: false,
        queued: false,
        last_probe_at: 1730000000,
        next_probe_at: 1730007200,
        result_count: 0,
        unavailable_reason: '',
      },
    ],
    results: [],
  }
}

function renderObservation(
  data: HealthObservationSnapshot = snapshot(),
  canOperate = true,
  canQuarantine = true
) {
  vi.spyOn(api, 'get').mockResolvedValue({ data: { success: true, data } })
  const setup = createWrapper()
  render(
    <HealthObservation
      autoRefresh={false}
      userId={7}
      canOperate={canOperate}
      canQuarantine={canQuarantine}
    />,
    { wrapper: setup.wrapper }
  )
  return setup
}

it('shows the default two-hour interval and saves edited minutes as seconds', async () => {
  const data = snapshot()
  const put = vi.spyOn(api, 'put').mockImplementation(async () => {
    data.interval_seconds = 2700
    data.channels[0].next_probe_at = 1730002700
    return { data: { success: true, data: {} } }
  })
  renderObservation(data)
  const input = await screen.findByRole('spinbutton', {
    name: 'Health observation interval (minutes)',
  })
  expect(input).toHaveValue(120)
  fireEvent.change(input, { target: { value: '45' } })
  const save = screen.getByRole('button', { name: 'Save observation interval' })
  await waitFor(() => expect(save).toBeEnabled())
  fireEvent.click(save)
  await waitFor(() =>
    expect(put).toHaveBeenCalledWith(
      '/api/channel/scheduler/health-observation/config',
      { interval_seconds: 2700 }
    )
  )
  await waitFor(() =>
    expect(
      screen.getByRole('button', { name: 'Save observation interval' })
    ).toBeDisabled()
  )
  expect(input).toHaveValue(45)
  expect(screen.getByText('Next health probe')).toBeInTheDocument()
})

it.each(['', '0', '1.5', '10081'])(
  'does not submit an invalid interval of %s minutes',
  async (value) => {
    const onSave = vi.fn()
    render(
      <HealthObservationSettings
        intervalSeconds={7200}
        disabled={false}
        onSave={onSave}
      />,
      { wrapper: createWrapper().wrapper }
    )
    fireEvent.change(screen.getByRole('spinbutton'), { target: { value } })
    expect(
      await screen.findByText('Enter a whole number from 1 to 10080 minutes')
    ).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: 'Save observation interval' })
    ).toBeDisabled()
    expect(onSave).not.toHaveBeenCalled()
  }
)

it('retains edited interval after a refresh and failed save, then allows retry', async () => {
  const onSave = vi
    .fn()
    .mockRejectedValueOnce(new Error('Storage is unavailable'))
    .mockResolvedValue(undefined)
  const setup = createWrapper()
  const view = render(
    <HealthObservationSettings
      intervalSeconds={7200}
      disabled={false}
      onSave={onSave}
    />,
    { wrapper: setup.wrapper }
  )
  fireEvent.change(screen.getByRole('spinbutton'), { target: { value: '45' } })
  view.rerender(
    <HealthObservationSettings
      intervalSeconds={3600}
      disabled={false}
      onSave={onSave}
    />
  )
  expect(screen.getByRole('spinbutton')).toHaveValue(45)
  await waitFor(() =>
    expect(
      screen.getByRole('button', { name: 'Save observation interval' })
    ).toBeEnabled()
  )
  fireEvent.click(
    screen.getByRole('button', { name: 'Save observation interval' })
  )
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Storage is unavailable'
  )
  expect(screen.getByRole('spinbutton')).toHaveValue(45)
  fireEvent.click(
    screen.getByRole('button', { name: 'Save observation interval' })
  )
  await waitFor(() => expect(onSave).toHaveBeenCalledTimes(2))
  expect(onSave).toHaveBeenLastCalledWith(2700)
})

it('queues a manual probe and disables repeat clicks while it is queued', async () => {
  const data = snapshot()
  const post = vi.spyOn(api, 'post').mockImplementation(async () => {
    data.channels[0].queued = true
    return { data: { success: true, data: { requested: true } } }
  })
  renderObservation(data)
  const button = await screen.findByRole('button', {
    name: 'Probe Primary account now',
  })
  await userEvent.click(button)
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/channel/scheduler/health-observation/channels/9/probe',
      {}
    )
  )
  expect(await screen.findByText('Queued')).toBeInTheDocument()
  expect(button).toBeDisabled()
})

it.each(['read-only', 'unselected', 'running', 'queued'])(
  'disables manual probes for %s state',
  async (state) => {
    const data = snapshot()
    if (state === 'unselected') data.probe_models = []
    if (state === 'running') data.channels[0].in_flight = true
    if (state === 'queued') data.channels[0].queued = true
    const post = vi.spyOn(api, 'post')
    renderObservation(data, state !== 'read-only')
    expect(
      await screen.findByRole('button', { name: 'Probe Primary account now' })
    ).toBeDisabled()
    expect(post).not.toHaveBeenCalled()
    if (state === 'unselected')
      expect(
        screen.getAllByText(
          'Choose a shared probe model to enable health observation'
        ).length
      ).toBeGreaterThan(0)
  }
)

it('requires explicit confirmation before quarantining an observed account', async () => {
  const data = snapshot()
  const post = vi.spyOn(api, 'post').mockImplementation(async () => {
    data.channels = []
    return { data: { success: true, data: { id: 42 } } }
  })
  renderObservation(data)
  await userEvent.click(
    await screen.findByRole('button', { name: 'Quarantine Primary account' })
  )
  const dialog = await screen.findByRole('alertdialog')
  expect(post).not.toHaveBeenCalled()
  expect(dialog).toHaveTextContent(
    'Move this account into quarantine while preserving its configuration and ID'
  )
  await userEvent.click(
    within(dialog).getByRole('button', { name: 'Move to quarantine' })
  )
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/channel/scheduler/health-observation/channels/9/quarantine',
      {}
    )
  )
  await waitFor(() =>
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  )
  expect(
    await screen.findByText('No eligible accounts to observe')
  ).toBeInTheDocument()
})

it('cancels quarantine without a request and preserves its button for later use', async () => {
  const post = vi.spyOn(api, 'post')
  renderObservation()
  await userEvent.click(
    await screen.findByRole('button', { name: 'Quarantine Primary account' })
  )
  await userEvent.click(
    within(await screen.findByRole('alertdialog')).getByRole('button', {
      name: 'Cancel',
    })
  )
  await waitFor(() =>
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  )
  expect(post).not.toHaveBeenCalled()
  expect(
    screen.getByRole('button', { name: 'Quarantine Primary account' })
  ).toBeEnabled()
})

it('blocks a pending quarantine confirmation if the account leaves the observation pool', async () => {
  const data = snapshot()
  const post = vi.spyOn(api, 'post')
  const setup = renderObservation(data)
  await userEvent.click(
    await screen.findByRole('button', { name: 'Quarantine Primary account' })
  )
  await act(async () => {
    setup.client.setQueryData(['scheduler', 7, 'health-observation'], {
      ...data,
      channels: [],
    })
  })
  const dialog = screen.getByRole('alertdialog')
  await waitFor(() =>
    expect(
      within(dialog).getByRole('button', {
        name: 'Move to quarantine',
      })
    ).toBeDisabled()
  )
  expect(within(dialog).getByRole('status')).toHaveTextContent(
    'This account is no longer available'
  )
  expect(post).not.toHaveBeenCalled()
})

it('keeps a failed quarantine confirmation open and shows the server error', async () => {
  vi.spyOn(api, 'post').mockResolvedValue({
    data: { success: false, message: 'Storage is unavailable' },
  })
  renderObservation()
  await userEvent.click(
    await screen.findByRole('button', { name: 'Quarantine Primary account' })
  )
  const dialog = await screen.findByRole('alertdialog')
  await userEvent.click(
    within(dialog).getByRole('button', { name: 'Move to quarantine' })
  )
  expect(await within(dialog).findByRole('alert')).toHaveTextContent(
    'Storage is unavailable'
  )
  expect(
    within(dialog).getByRole('button', { name: 'Move to quarantine' })
  ).toBeEnabled()
})

it('shows a failed probe request without losing the manual action', async () => {
  vi.spyOn(api, 'post').mockResolvedValue({
    data: { success: false, message: 'Probe unavailable' },
  })
  renderObservation()
  await userEvent.click(
    await screen.findByRole('button', { name: 'Probe Primary account now' })
  )
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Probe unavailable'
  )
  expect(
    screen.getByRole('button', { name: 'Probe Primary account now' })
  ).toBeEnabled()
})

it('shows latest HTML safely and never offers quarantine admission from observation', async () => {
  const data = snapshot()
  const result = {
    id: 'health-1',
    timestamp: 1730000000,
    latency_ms: 1000,
    model: 'gpt-6-astra',
    success: true,
    reason: 'completed',
    html: '<html><body><svg></svg><script>alert(1)</script></body></html>',
    input_tokens: 10,
    output_tokens: 20,
  }
  data.channels[0].last_result = result
  data.results = [{ ...result, channel_id: 9, channel_name: 'Primary account' }]
  renderObservation(data)
  expect(await screen.findByText('Latest result')).toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: 'Approve admission' })
  ).not.toBeInTheDocument()
  const thumbnail = screen.getByTitle('Restricted HTML preview health-1')
  expect(thumbnail).toHaveAttribute('sandbox', '')
  expect(thumbnail).not.toHaveAttribute(
    'srcdoc',
    expect.stringContaining('<script>')
  )
  await userEvent.click(screen.getByRole('button', { name: 'Inspect result' }))
  const dialog = await screen.findByRole('dialog')
  expect(
    within(dialog).getByTitle('Expanded restricted HTML preview')
  ).toHaveAttribute('sandbox', '')
  await userEvent.click(
    within(dialog).getByRole('button', { name: 'Show original source' })
  )
  expect(
    within(dialog).getByLabelText('Original HTML source')
  ).toHaveTextContent('<script>alert(1)</script>')
})

it('updates the dedicated health observation title when the interface language changes', async () => {
  renderObservation()
  expect(
    await screen.findByRole('heading', {
      name: 'Scheduling pool health observation',
    })
  ).toBeInTheDocument()
  await act(async () => {
    await i18n.changeLanguage('zh')
  })
  expect(
    screen.getByRole('heading', {
      name: '\u8c03\u5ea6\u6c60\u5065\u5eb7\u89c2\u5bdf',
    })
  ).toBeInTheDocument()
})

it('shows all five ranked accounts with individually named manual actions', async () => {
  const data = snapshot()
  const first = data.channels[0]
  data.channels = [9, 10, 11, 12, 13].map((id, index) => ({
    ...first,
    channel_id: id,
    rank: index + 1,
    name: 'Account ' + id,
  }))
  renderObservation(data)
  const accounts = await screen.findAllByRole('article', {
    name: /Observed account/,
  })
  expect(accounts).toHaveLength(5)
  expect(
    accounts.map((account) => within(account).getByRole('heading').textContent)
  ).toEqual([
    'Account 9',
    'Account 10',
    'Account 11',
    'Account 12',
    'Account 13',
  ])
  expect(within(accounts[4]).getByText('Scheduling rank 5')).toBeInTheDocument()
  expect(
    within(accounts[4]).getByRole('button', { name: 'Probe Account 13 now' })
  ).toBeEnabled()
})

it('requires sensitive-write permission for quarantine while retaining permitted probes', async () => {
  renderObservation(snapshot(), true, false)
  expect(
    await screen.findByRole('button', { name: 'Quarantine Primary account' })
  ).toBeDisabled()
  expect(
    screen.getByRole('button', { name: 'Probe Primary account now' })
  ).toBeEnabled()
})

it('keeps the last snapshot visible but disables mutations after a refresh failure', async () => {
  const setup = renderObservation()
  expect(
    await screen.findByRole('button', { name: 'Probe Primary account now' })
  ).toBeEnabled()
  vi.mocked(api.get).mockRejectedValueOnce(new Error('Connection unavailable'))
  await act(async () => {
    await setup.client.invalidateQueries({ queryKey: ['scheduler'] })
  })
  await waitFor(() =>
    expect(
      screen.getByRole('button', { name: 'Probe Primary account now' })
    ).toBeDisabled()
  )
  expect(
    screen.getByRole('button', { name: 'Quarantine Primary account' })
  ).toBeDisabled()
  expect(screen.getByRole('spinbutton')).toBeDisabled()
  expect(screen.getByRole('alert')).toHaveTextContent(
    'Showing the last received snapshot'
  )
})
