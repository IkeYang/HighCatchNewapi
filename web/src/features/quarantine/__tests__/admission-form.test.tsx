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
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import type { ReactNode } from 'react'
import { I18nextProvider } from 'react-i18next'
import { afterEach, beforeAll, expect, it, vi } from 'vitest'

import en from '@/i18n/locales/en.json'
import { api } from '@/lib/api'

import { addQuarantineUpstream } from '../api'
import { AddUpstreamDialog } from '../components/add-upstream-dialog'
import { MoveToQuarantineDialog } from '../components/move-to-quarantine-dialog'
import { quarantineFormDefaults, quarantineFormSchema } from '../lib/form'

const i18n = createInstance()
const clients: QueryClient[] = []
beforeAll(async () => { await i18n.init({ lng: 'en', resources: { en }, initAsync: false }) })
afterEach(() => { cleanup(); clients.forEach((client) => client.clear()); clients.length = 0; vi.restoreAllMocks() })
function wrapper() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  clients.push(client)
  return function Wrapper(props: { children: ReactNode }) { return <I18nextProvider i18n={i18n}><QueryClientProvider client={client}>{props.children}</QueryClientProvider></I18nextProvider> }
}

it('rejects credential-bearing URLs, empty groups and nonpositive multipliers', () => {
  const schema = quarantineFormSchema(i18n.t)
  const values = { ...quarantineFormDefaults, name: 'Example', base_url: 'https://example.test', key: 'test-key', multiplier: '0.135' }
  expect(schema.safeParse(values).success).toBe(true)
  expect(schema.safeParse({ ...values, base_url: 'https://user:password@example.test' }).success).toBe(false)
  expect(schema.safeParse({ ...values, base_url: 'https://example.test?key=secret' }).success).toBe(false)
  expect(schema.safeParse({ ...values, groups: [] }).success).toBe(false)
  expect(schema.safeParse({ ...values, multiplier: '0' }).success).toBe(false)
})

it('discards request-bearing errors so credentials never enter cached or displayed errors', async () => {
  vi.spyOn(api, 'post').mockRejectedValue({ config: { data: { key: 'secret-example' } }, response: { data: { message: 'secret-example' } } })
  const result = await addQuarantineUpstream({ name: 'Example', base_url: 'https://example.test', key: 'secret-example', groups: ['default'], multiplier: 0.1, protocol: 'responses' }).catch((error: unknown) => error)
  expect(result).toBeInstanceOf(Error)
  expect(String(result)).toBe('Error: Quarantine operation failed')
  expect(JSON.stringify(result)).not.toContain('secret-example')
})

it('adds an upstream with monitoring off and clears the key only after successful creation', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({ data: { success: true, data: ['default'] } })
  const post = vi.spyOn(api, 'post').mockResolvedValue({ data: { success: true, data: { id: 18 } } })
  const added = vi.fn()
  render(<AddUpstreamDialog canAdd onAdded={added} onClose={vi.fn()} />, { wrapper: wrapper() })
  fireEvent.change(screen.getByLabelText('Upstream name'), { target: { value: 'Example supplier' } })
  fireEvent.change(screen.getByLabelText('Base URL'), { target: { value: 'https://example.test' } })
  fireEvent.change(screen.getByLabelText('Upstream API key'), { target: { value: 'test-only-secret' } })
  fireEvent.change(screen.getByLabelText('Procurement multiplier'), { target: { value: '0.135' } })
  await userEvent.click(screen.getByRole('switch', { name: 'Start background monitoring' }))
  await userEvent.click(screen.getByRole('button', { name: 'Add to quarantine' }))
  await waitFor(() => expect(added).toHaveBeenCalledWith({ id: 18 }))
  expect(post).toHaveBeenCalledWith('/api/channel/quarantine', expect.objectContaining({ key: 'test-only-secret', multiplier: 0.135, monitoring_enabled: false, protocol: 'responses' }), expect.any(Object))
  expect(screen.getByLabelText('Upstream API key')).toHaveValue('')
  expect(clients[0].getMutationCache().getAll()).toHaveLength(0)
})

it('requires confirmation before importing an existing channel and preserves its identity', async () => {
  const post = vi.spyOn(api, 'post').mockResolvedValue({ data: { success: true, data: { id: 21, source_channel_id: 9 } } })
  const close = vi.fn()
  render(<MoveToQuarantineDialog channelId={9} channelName='Original supplier' channelExists canManage onClose={close} />, { wrapper: wrapper() })
  expect(post).not.toHaveBeenCalled()
  await userEvent.click(screen.getByRole('switch', { name: 'Start background monitoring' }))
  await userEvent.click(screen.getByRole('button', { name: 'Move to quarantine' }))
  await waitFor(() => expect(post).toHaveBeenCalledWith('/api/channel/quarantine/import', { channel_id: 9, monitoring_enabled: false }, expect.any(Object)))
  await waitFor(() => expect(close).toHaveBeenCalled())
})

it('disables importing if the channel disappears while confirmation is open', () => {
  const props = { channelId: 9, channelName: 'Original supplier', channelExists: true, canManage: true, onClose: vi.fn() }
  const view = render(<MoveToQuarantineDialog {...props} />, { wrapper: wrapper() })
  view.rerender(<MoveToQuarantineDialog {...props} channelExists={false} />)
  expect(screen.getByRole('button', { name: 'Move to quarantine' })).toBeDisabled()
})
