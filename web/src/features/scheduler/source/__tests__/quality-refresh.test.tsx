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
import { cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { afterEach, beforeAll, expect, it, vi } from 'vitest'

import en from '@/i18n/locales/en.json'

import * as poolApi from '../../pools/api'
import { QualityRefreshControl } from '../QualityRefreshControl'

const i18n = i18next.createInstance()
beforeAll(async () => {
  await i18n.init({ lng: 'en', resources: { en }, initAsync: false })
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

const initial = {
  version: 2,
  enabled: true,
  interval_minutes: 5,
  min_interval_minutes: 5,
  max_interval_minutes: 360,
  last_attempt_at: 0,
  last_success_at: 0,
  last_status: 'waiting',
  last_error: '',
  scores: 0,
  running: false,
  queued: false,
  next_run_at: 0,
  rates_last_attempt_at: 0,
  rates_last_success_at: 0,
  rates_last_status: 'waiting',
  rates_last_error: '',
  rates_checked: 0,
  rates_available: 0,
  rates_manual_needed: 0,
  cache_last_success_at: 0,
  cache_groups_updated: 0,
  cooldown_until_at: 0,
}

function mount() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  return render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <QualityRefreshControl userId={9} />
      </QueryClientProvider>
    </I18nextProvider>
  )
}

it('saves the automatic pull switch and the edited interval', async () => {
  const user = userEvent.setup()
  const saved = {
    ...initial,
    version: 3,
    enabled: false,
    interval_minutes: 15,
  }
  vi.spyOn(poolApi, 'read')
    .mockResolvedValueOnce(initial)
    .mockResolvedValue(saved)
  const change = vi.spyOn(poolApi, 'change').mockResolvedValue(saved)
  vi.spyOn(poolApi, 'operationKey').mockReturnValue('test-idempotency-key')
  mount()
  const interval = await screen.findByRole('spinbutton', {
    name: 'Refresh interval in minutes',
  })
  const toggle = screen.getByRole('switch', { name: 'Automatic pull enabled' })
  expect(toggle).toBeChecked()
  await user.clear(interval)
  await user.type(interval, '15')
  await user.click(toggle)
  expect(
    screen.getByRole('switch', { name: 'Automatic pull disabled' })
  ).not.toBeChecked()
  expect(screen.getByRole('button', { name: 'Pull all now' })).toBeDisabled()
  await user.click(screen.getByRole('button', { name: 'Save interval' }))
  expect(change).toHaveBeenCalledWith(
    '/quality/refresh',
    'put',
    expect.objectContaining({
      base_version: 2,
      enabled: false,
      interval_minutes: 15,
    }),
    'test-idempotency-key'
  )
})

it('rejects an interval below the minimum before submitting it', async () => {
  const user = userEvent.setup()
  vi.spyOn(poolApi, 'read').mockResolvedValue(initial)
  const change = vi.spyOn(poolApi, 'change')
  mount()
  const interval = await screen.findByRole('spinbutton', {
    name: 'Refresh interval in minutes',
  })
  await user.clear(interval)
  await user.type(interval, '4')
  expect(interval).toHaveAttribute('aria-invalid', 'true')
  expect(await screen.findByRole('alert')).toBeVisible()
  expect(screen.getByRole('button', { name: 'Save interval' })).toBeDisabled()
  expect(change).not.toHaveBeenCalled()
})

it('queues one manual pull and disables duplicate requests while queued', async () => {
  const user = userEvent.setup()
  vi.spyOn(poolApi, 'read')
    .mockResolvedValueOnce(initial)
    .mockResolvedValue({ ...initial, queued: true })
  const change = vi
    .spyOn(poolApi, 'change')
    .mockResolvedValue({ version: 3, queued: true })
  vi.spyOn(poolApi, 'operationKey').mockReturnValue('test-idempotency-key')
  mount()
  expect(await screen.findByText('Cache and SUB group usage')).toBeVisible()
  expect(screen.getByText('Supplier prices')).toBeVisible()
  expect(screen.getByText('Quality scores from API')).toBeVisible()
  await user.click(await screen.findByRole('button', { name: 'Pull all now' }))
  expect(change).toHaveBeenCalledWith(
    '/quality/refresh/run',
    'post',
    expect.objectContaining({ base_version: 2 }),
    'test-idempotency-key'
  )
  expect(
    await screen.findByRole('button', { name: 'Pull queued' })
  ).toBeDisabled()
})

it('shows the cooldown and blocks another all-data request', async () => {
  vi.spyOn(poolApi, 'read').mockResolvedValue({
    ...initial,
    cooldown_until_at: Math.floor(Date.now() / 1000) + 30,
  })
  const change = vi.spyOn(poolApi, 'change')
  mount()
  const button = await screen.findByRole('button', {
    name: /Available in \d+ sec/,
  })
  expect(button).toBeDisabled()
  expect(change).not.toHaveBeenCalled()
})

it('explains a server cooldown conflict and reloads its remaining time', async () => {
  const user = userEvent.setup()
  const cooldownUntil = Math.floor(Date.now() / 1000) + 30
  vi.spyOn(poolApi, 'read')
    .mockResolvedValueOnce(initial)
    .mockResolvedValue({ ...initial, cooldown_until_at: cooldownUntil })
  const change = vi.spyOn(poolApi, 'change').mockRejectedValue({
    response: { status: 409 },
  })
  vi.spyOn(poolApi, 'operationKey').mockReturnValue('test-idempotency-key')
  mount()
  await user.click(await screen.findByRole('button', { name: 'Pull all now' }))
  expect(
    await screen.findByText(
      'A full data refresh is queued or was just completed. The refresh limit prevents duplicate requests.'
    )
  ).toBeVisible()
  expect(
    await screen.findByRole('button', { name: /Available in \d+ sec/ })
  ).toBeDisabled()
  expect(change).toHaveBeenCalledTimes(1)
})

it('shows safe failure feedback and keeps the interval value', async () => {
  const user = userEvent.setup()
  vi.spyOn(poolApi, 'read').mockResolvedValue(initial)
  vi.spyOn(poolApi, 'change').mockRejectedValue(
    new Error('fixture-only private provider response')
  )
  mount()
  await user.click(await screen.findByRole('button', { name: 'Pull all now' }))
  expect(
    await screen.findByText(
      'The quality request could not be saved. Reload and retry.'
    )
  ).toBeVisible()
  expect(
    screen.getByRole('spinbutton', { name: 'Refresh interval in minutes' })
  ).toHaveValue(5)
  expect(
    screen.queryByText('fixture-only private provider response')
  ).toBeNull()
})
