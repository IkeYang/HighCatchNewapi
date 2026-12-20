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

import { updateQuarantineConfig } from '../api'
import { EditUpstreamDialog } from '../components/edit-upstream-dialog'
import type { QuarantineEditConfig } from '../types'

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
const config: QuarantineEditConfig = {
  id: 17,
  revision: 3,
  channel_type: 57,
  name: 'OAuth account',
  base_url: 'https://chatgpt.com',
  groups: ['default'],
  multiplier: 1,
  protocol: 'responses',
  models: ['gpt-6-astra'],
  model_mapping: {},
  max_concurrency: 4,
  priority: 1,
  weight: 0,
  has_key: true,
  credential_kind: 'oauth',
  monitoring_enabled: true,
  proxy: {
    enabled: true,
    protocol: 'http',
    host: 'proxy.example',
    port: 443,
    username: 'proxy-user',
    has_password: true,
  },
}
function mount(canManage = true) {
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
  const onSaved = vi.fn()
  const onClose = vi.fn()
  render(
    <EditUpstreamDialog
      upstreamId={17}
      userId={1}
      canManage={canManage}
      onSaved={onSaved}
      onClose={onClose}
    />,
    { wrapper }
  )
  return { client, onSaved, onClose }
}
function mockConfig() {
  return vi.spyOn(api, 'get').mockImplementation(async (url) => ({
    data: {
      success: true,
      data: String(url).endsWith('/config') ? config : ['default'],
    },
  }))
}

it('editing a proxy host preserves omitted credentials and leaves the account identity unchanged', async () => {
  mockConfig()
  const put = vi.spyOn(api, 'put').mockResolvedValue({
    data: {
      success: true,
      data: { id: 17, name: 'Renamed account', status: 'pending' },
    },
  })
  const mounted = mount()
  await screen.findByDisplayValue('OAuth account')
  fireEvent.change(screen.getByLabelText('Upstream name'), {
    target: { value: 'Renamed account' },
  })
  fireEvent.change(screen.getByLabelText('Proxy host'), {
    target: { value: 'new.proxy.example' },
  })
  await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() => expect(mounted.onSaved).toHaveBeenCalled())
  const payload = put.mock.calls[0][1] as Record<string, unknown>
  expect(put.mock.calls[0][0]).toBe('/api/channel/quarantine/17/config')
  expect(payload).toMatchObject({
    revision: 3,
    name: 'Renamed account',
    max_concurrency: 4,
    models: ['gpt-6-astra'],
    proxy: { enabled: true, host: 'new.proxy.example', username: 'proxy-user' },
  })
  expect(payload).not.toHaveProperty('key')
  expect(payload.proxy).not.toHaveProperty('password')
  expect(payload).not.toHaveProperty('channel_type')
  expect(mounted.client.getMutationCache().getAll()).toHaveLength(0)
})

it('successful credential replacement clears transient secrets without placing them in query caches', async () => {
  mockConfig()
  vi.spyOn(api, 'put').mockResolvedValue({
    data: { success: true, data: { id: 17, status: 'paused' } },
  })
  const mounted = mount()
  await screen.findByDisplayValue('OAuth account')
  const key = '{"access_token":"replacement-secret","account_id":"account-id"}'
  fireEvent.change(
    screen.getByLabelText('Replacement OAuth credentials (JSON)'),
    { target: { value: key } }
  )
  fireEvent.change(screen.getByLabelText('Proxy password'), {
    target: { value: 'proxy-replacement-secret' },
  })
  await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() => expect(mounted.onSaved).toHaveBeenCalled())
  expect(
    screen.getByLabelText('Replacement OAuth credentials (JSON)')
  ).toHaveValue('')
  expect(screen.getByLabelText('Proxy password')).toHaveValue('')
  expect(
    JSON.stringify(
      mounted.client
        .getQueryCache()
        .getAll()
        .map((query) => query.state.data)
    )
  ).not.toContain('replacement-secret')
  expect(mounted.client.getMutationCache().getAll()).toHaveLength(0)
})

it('turning off the proxy explicitly clears it and discards any entered proxy password', async () => {
  mockConfig()
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true, data: { id: 17 } } })
  mount()
  await screen.findByDisplayValue('OAuth account')
  fireEvent.change(screen.getByLabelText('Proxy password'), {
    target: { value: 'discard-me' },
  })
  await userEvent.click(screen.getByRole('switch', { name: 'Use proxy' }))
  expect(screen.getByLabelText('Proxy password')).toBeDisabled()
  await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() => expect(put).toHaveBeenCalled())
  expect(put.mock.calls[0][1]).toMatchObject({ proxy: { enabled: false } })
  expect(JSON.stringify(put.mock.calls[0][1])).not.toContain('discard-me')
})

it('a stale revision blocks resubmission until the current configuration is reloaded', async () => {
  const get = mockConfig()
  const put = vi.spyOn(api, 'put').mockRejectedValue({
    response: { status: 409, data: { message: 'secret-from-error' } },
    config: { data: { key: 'secret-from-error' } },
  })
  mount()
  await screen.findByDisplayValue('OAuth account')
  fireEvent.change(screen.getByLabelText('Proxy password'), {
    target: { value: 'transient-secret' },
  })
  await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
  await screen.findByText(
    'This account changed while you were editing. Reload its configuration before saving again.'
  )
  expect(screen.getByRole('button', { name: 'Save changes' })).toBeDisabled()
  expect(screen.queryByText('secret-from-error')).not.toBeInTheDocument()
  get.mockImplementation(async (url) => ({
    data: {
      success: true,
      data: String(url).endsWith('/config')
        ? { ...config, revision: 4 }
        : ['default'],
    },
  }))
  await userEvent.click(
    screen.getByRole('button', { name: 'Reload configuration' })
  )
  await waitFor(() =>
    expect(screen.getByRole('button', { name: 'Save changes' })).toBeEnabled()
  )
  expect(screen.getByLabelText('Proxy password')).toHaveValue('')
  expect(put).toHaveBeenCalledTimes(1)
})

it('configuration load failures show a retry action and never expose an editable empty form', async () => {
  vi.spyOn(api, 'get').mockRejectedValue(new Error('unavailable'))
  mount()
  await screen.findByText('Could not load account configuration')
  expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled()
  expect(screen.queryByLabelText('Upstream name')).not.toBeInTheDocument()
})

it('proxy-only edits preserve an existing unknown price without requiring an invented multiplier', async () => {
  vi.spyOn(api, 'get').mockImplementation(async (url) => ({
    data: {
      success: true,
      data: String(url).endsWith('/config')
        ? { ...config, multiplier: 0 }
        : ['default'],
    },
  }))
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true, data: { id: 17 } } })
  mount()
  await screen.findByDisplayValue('OAuth account')
  fireEvent.change(screen.getByLabelText('Proxy host'), {
    target: { value: 'another.proxy.example' },
  })
  await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() => expect(put).toHaveBeenCalled())
  expect(put.mock.calls[0][1]).not.toHaveProperty('multiplier')
})

it('users without sensitive-write permission cannot fetch or submit account configuration', () => {
  const get = mockConfig()
  mount(false)
  expect(get).not.toHaveBeenCalled()
  expect(
    screen.queryByRole('button', { name: 'Save changes' })
  ).not.toBeInTheDocument()
})

it('edit API errors discard credential-bearing transport data', async () => {
  vi.spyOn(api, 'put').mockRejectedValue({
    config: { data: { key: 'never-cache-me' } },
    response: { data: { message: 'never-cache-me' } },
  })
  const error = await updateQuarantineConfig(17, {
    revision: 3,
    name: 'Edited',
  }).catch((value: unknown) => value)
  expect(error).toBeInstanceOf(Error)
  expect(String(error)).not.toContain('never-cache-me')
  expect(JSON.stringify(error)).not.toContain('never-cache-me')
})

it('an unsynced account can update its proxy while its model list is still empty', async () => {
  vi.spyOn(api, 'get').mockImplementation(async (url) => ({
    data: {
      success: true,
      data: String(url).endsWith('/config')
        ? { ...config, models: [] }
        : ['default'],
    },
  }))
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true, data: { id: 17 } } })
  mount()
  await screen.findByDisplayValue('OAuth account')
  fireEvent.change(screen.getByLabelText('Proxy host'), {
    target: { value: 'working.proxy.example' },
  })
  await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() => expect(put).toHaveBeenCalled())
  expect(put.mock.calls[0][1]).toMatchObject({
    models: [],
    proxy: { host: 'working.proxy.example' },
  })
})
