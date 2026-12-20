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
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import type { ReactNode } from 'react'
import { I18nextProvider } from 'react-i18next'
import { afterEach, beforeAll, expect, it, vi } from 'vitest'

import en from '@/i18n/locales/en.json'
import { api } from '@/lib/api'

import { setSchedulerConfig } from '../api'
import { ProbeModelSettings } from '../components/probe-model-settings'
import type { ProbeModelCatalog } from '../types'

const i18n = createInstance()
const clients: QueryClient[] = []
beforeAll(async () => {
  await i18n.init({ lng: 'en', resources: { en }, initAsync: false })
})
afterEach(() => {
  cleanup()
  clients.forEach((client) => client.clear())
  clients.length = 0
  vi.restoreAllMocks()
})
const catalog: ProbeModelCatalog = {
  models: ['gpt-6-astra', 'gpt-6-luna'],
  reasoning_effort: 'low',
  synced_at: 1793664000,
  sources: [
    {
      id: '1',
      name: 'Example supplier',
      kind: 'channel',
      models: ['gpt-6-astra', 'gpt-6-luna'],
      status: 'ok',
      checked_at: 1793664000,
    },
  ],
}
function wrapper() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  clients.push(client)
  return (props: { children: ReactNode }) => (
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        {props.children}
      </QueryClientProvider>
    </I18nextProvider>
  )
}
async function choose(model: string) {
  const user = userEvent.setup()
  const input = screen.getByRole('combobox', { name: 'Probe model selection' })
  await user.click(input)
  await user.type(input, model)
  await user.click(
    await screen.findByRole('option', { name: new RegExp('^' + model) })
  )
  // Base UI uses Escape on an already closed input to clear its selection.
  // Close the popup only if selection left it open.
  if (input.getAttribute('aria-expanded') === 'true')
    await user.keyboard('{Escape}')
}

it('shows the default single model and fixed low without automatically synchronizing upstreams', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: catalog },
  })
  const post = vi.spyOn(api, 'post')
  render(
    <ProbeModelSettings
      models={['gpt-6-astra']}
      userId={1}
      disabled={false}
      onSave={vi.fn()}
    />,
    { wrapper: wrapper() }
  )
  expect(await screen.findByText('1 probe models selected')).toBeInTheDocument()
  expect(screen.getByText('Reasoning effort: low')).toBeInTheDocument()
  expect(
    screen.getByRole('button', { name: 'Save probe models' })
  ).toBeDisabled()
  expect(post).not.toHaveBeenCalled()
})

it('synchronizes available names without selecting new models or overwriting an unsaved multi-selection', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: catalog },
  })
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({
      data: {
        success: true,
        data: { ...catalog, models: [...catalog.models, 'gpt-new'] },
      },
    })
  const save = vi.fn().mockResolvedValue(undefined)
  render(
    <ProbeModelSettings
      models={['gpt-6-astra']}
      userId={1}
      disabled={false}
      onSave={save}
    />,
    { wrapper: wrapper() }
  )
  await choose('gpt-6-luna')
  expect(screen.getByText('2 probe models selected')).toBeInTheDocument()
  await userEvent.click(
    screen.getByRole('button', { name: 'Sync upstream models' })
  )
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/channel/scheduler/probe-models/sync',
      {},
      expect.any(Object)
    )
  )
  await waitFor(() =>
    expect(
      screen.getByRole('button', { name: 'Sync upstream models' })
    ).toBeEnabled()
  )
  expect(screen.getByText('2 probe models selected')).toBeInTheDocument()
  expect(save).not.toHaveBeenCalled()
  await userEvent.click(
    screen.getByRole('button', { name: 'Save probe models' })
  )
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith(['gpt-6-astra', 'gpt-6-luna'])
  )
})

it('retains an unsaved selection when the saved policy refreshes and saves only the probe field', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: catalog },
  })
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true, data: { version: 2 } } })
  const onSave = (probe_models: string[]) =>
    setSchedulerConfig({ probe_models })
  const props = { models: ['gpt-6-astra'], userId: 1, disabled: false, onSave }
  const view = render(<ProbeModelSettings {...props} />, { wrapper: wrapper() })
  await choose('gpt-6-luna')
  view.rerender(
    <ProbeModelSettings {...props} models={['another-saved-model']} />
  )
  expect(screen.getByText('2 probe models selected')).toBeInTheDocument()
  await userEvent.click(
    screen.getByRole('button', { name: 'Save probe models' })
  )
  await waitFor(() =>
    expect(put).toHaveBeenCalledWith('/api/channel/scheduler/config', {
      probe_models: ['gpt-6-astra', 'gpt-6-luna'],
    })
  )
})

it('saves an explicit empty list to pause all probes instead of restoring the default model', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: catalog },
  })
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true, data: { version: 2 } } })
  render(
    <ProbeModelSettings
      models={['gpt-6-astra']}
      disabled={false}
      onSave={(probe_models) => setSchedulerConfig({ probe_models })}
    />,
    { wrapper: wrapper() }
  )
  await userEvent.click(
    screen.getByRole('button', { name: 'Clear probe selection' })
  )
  expect(
    screen.getByText(
      'No models selected: saving this selection pauses all automatic probes. Customer routing continues.'
    )
  ).toBeInTheDocument()
  await userEvent.click(
    screen.getByRole('button', { name: 'Save probe models' })
  )
  await waitFor(() =>
    expect(put).toHaveBeenCalledWith('/api/channel/scheduler/config', {
      probe_models: [],
    })
  )
})

it('preserves selected unavailable models and draft changes after sync or save failure', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: { ...catalog, models: [] } },
  })
  vi.spyOn(api, 'post').mockRejectedValue(new Error('offline'))
  const save = vi.fn().mockRejectedValue(new Error('offline'))
  render(
    <ProbeModelSettings
      models={['retired-upstream-name']}
      disabled={false}
      onSave={save}
    />,
    { wrapper: wrapper() }
  )
  await userEvent.click(
    screen.getByRole('button', { name: 'Sync upstream models' })
  )
  expect(
    await screen.findByText(
      'Could not synchronize upstream models. Existing names and your selection are retained.'
    )
  ).toBeInTheDocument()
  expect(screen.getByText('1 probe models selected')).toBeInTheDocument()
  await userEvent.click(
    screen.getByRole('button', { name: 'Clear probe selection' })
  )
  await userEvent.click(
    screen.getByRole('button', { name: 'Save probe models' })
  )
  expect(
    await screen.findByText(
      'Probe model selection was not saved. Your changes are retained; retry when ready.'
    )
  ).toBeInTheDocument()
  expect(screen.getByText('0 probe models selected')).toBeInTheDocument()
})

it('keeps policy mutations disabled for read-only users and shows partial source sync status', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: {
        ...catalog,
        sources: [{ ...catalog.sources[0], status: 'stale' }],
      },
    },
  })
  const save = vi.fn()
  const post = vi.spyOn(api, 'post')
  render(
    <ProbeModelSettings models={['gpt-6-astra']} disabled onSave={save} />,
    { wrapper: wrapper() }
  )
  expect(
    await screen.findByText(
      '1 upstreams could not be refreshed. Previous names are retained where available.'
    )
  ).toBeInTheDocument()
  expect(
    screen.getByRole('combobox', { name: 'Probe model selection' })
  ).toBeDisabled()
  expect(
    screen.getByRole('button', { name: 'Sync upstream models' })
  ).toBeDisabled()
  expect(
    screen.getByRole('button', { name: 'Clear probe selection' })
  ).toBeDisabled()
  expect(save).not.toHaveBeenCalled()
  expect(post).not.toHaveBeenCalled()
})
