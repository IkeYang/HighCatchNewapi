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
import { afterEach, beforeAll, expect, it, vi } from 'vitest'

import en from '@/i18n/locales/en.json'
import { api } from '@/lib/api'

import type { SchedulerRateStats } from '../api'
import { RateStatistics } from '../components/rate-statistics'
import {
  ratePickerDate,
  ratePickerTimestamp,
  ratePresetRange,
} from '../lib/rate-stats-time'

const i18n = createInstance()
beforeAll(async () => {
  await i18n.init({ lng: 'en', resources: { en }, initAsync: false })
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

function setup(data: Partial<SchedulerRateStats> = {}) {
  const stats: SchedulerRateStats = {
    start: 0,
    end: 1,
    requests: 2,
    tokens: 4000000,
    rated_tokens: 4000000,
    unknown_tokens: 0,
    data_export_enabled: true,
    average_rate: 0.08,
    accounts: [
      { channel_id: 1, name: 'A', rate: 0.05, requests: 1, tokens: 1000000 },
      { channel_id: 2, name: 'B', rate: 0.09, requests: 1, tokens: 3000000 },
    ],
    ...data,
  }
  const request = vi
    .spyOn(api, 'get')
    .mockResolvedValue({ data: { success: true, data: stats } })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0 } },
  })
  function wrapper(props: { children: ReactNode }) {
    return (
      <I18nextProvider i18n={i18n}>
        <QueryClientProvider client={client}>
          {props.children}
        </QueryClientProvider>
      </I18nextProvider>
    )
  }
  render(<RateStatistics userId={1} />, { wrapper })
  return request
}

it('uses Beijing calendar boundaries and round-trips custom picker times', () => {
  const now = Date.parse('2026-11-16T00:00:00+08:00')
  expect(ratePresetRange('today', now)).toEqual({
    start: now / 1000,
    end: now / 1000 + 1,
  })
  expect(ratePresetRange('yesterday', now)).toEqual({
    start: now / 1000 - 86400,
    end: now / 1000,
  })
  expect(ratePresetRange('week', now).start).toBe(now / 1000 - 6 * 86400)
  expect(ratePresetRange('month', now).start).toBe(now / 1000 - 29 * 86400)
  const timestamp = Date.parse('2026-11-15T23:59:59+08:00') / 1000
  const date = ratePickerDate(timestamp)
  expect(date.getDate()).toBe(15)
  expect(date.getHours()).toBe(23)
  expect(ratePickerTimestamp(date)).toBe(timestamp)
  expect(ratePickerTimestamp(undefined)).toBeNaN()
})

it('shows the weighted equivalent and each account consumption share', async () => {
  setup()
  expect(
    await screen.findByText('Equivalent to 0.08× for 4 M tokens')
  ).toBeInTheDocument()
  expect(screen.getByText('25%')).toBeInTheDocument()
  expect(screen.getByText('75%')).toBeInTheDocument()
  expect(screen.getByRole('table')).toBeInTheDocument()
})

it('queries the selected preset and prevents submitting an empty custom range', async () => {
  const request = setup()
  await screen.findByText('Equivalent to 0.08× for 4 M tokens')
  await userEvent.click(screen.getByRole('button', { name: 'Yesterday' }))
  await waitFor(() =>
    expect(request.mock.lastCall?.[1]?.params).toEqual(
      ratePresetRange('yesterday')
    )
  )
  expect(screen.getByRole('button', { name: 'Yesterday' })).toHaveAttribute(
    'aria-pressed',
    'true'
  )
  await userEvent.click(
    screen.getByRole('button', { name: 'Custom time range' })
  )
  const start = within(screen.getByRole('group', { name: 'Start time' }))
  const end = within(screen.getByRole('group', { name: 'End time' }))
  fireEvent.change(start.getByLabelText('Time'), {
    target: { value: '01:00:00' },
  })
  fireEvent.change(end.getByLabelText('Time'), {
    target: { value: '02:00:00' },
  })
  await userEvent.click(
    screen.getByRole('button', { name: 'Apply time range' })
  )
  await waitFor(() => {
    const params = request.mock.lastCall?.[1]?.params as {
      start: number
      end: number
    }
    expect(params.end - params.start).toBe(90000)
  })
  await userEvent.click(end.getByRole('button', { name: 'Clear' }))
  expect(
    screen.getByRole('button', { name: 'Apply time range' })
  ).toBeDisabled()
  expect(screen.getByRole('alert')).toHaveTextContent(
    'Select an end time after the start time.'
  )
})

it('shows missing-rate coverage without presenting unknown tokens as zero rate', async () => {
  setup({ unknown_tokens: 100, tokens: 4000100 })
  expect(
    await screen.findByText(/Accounts without a known rate: 100 tokens/)
  ).toBeInTheDocument()
  expect(
    screen.getByText('Equivalent to 0.08× for 4 M tokens')
  ).toBeInTheDocument()
})

it('shows an empty state and no numeric average for a period without usage', async () => {
  setup({
    requests: 0,
    tokens: 0,
    rated_tokens: 0,
    average_rate: null,
    accounts: [],
  })
  expect(
    await screen.findByText('No consumption in this time range')
  ).toBeInTheDocument()
  expect(screen.queryByText(/Equivalent to/)).not.toBeInTheDocument()
})

it('shows loading and retryable failure without a partial result', async () => {
  const request = setup()
  await screen.findByText('Equivalent to 0.08× for 4 M tokens')
  let rejectRequest: (error: Error) => void = () => {}
  request.mockImplementationOnce(
    () =>
      new Promise((_resolve, reject) => {
        rejectRequest = reject
      })
  )
  await userEvent.click(
    screen.getByRole('button', { name: 'Refresh statistics' })
  )
  expect(
    await screen.findByText('Loading rate statistics...')
  ).toBeInTheDocument()
  rejectRequest(new Error('database unavailable'))
  expect(
    await screen.findByText('Failed to load rate statistics')
  ).toBeInTheDocument()
  expect(
    screen.queryByText('Equivalent to 0.08× for 4 M tokens')
  ).not.toBeInTheDocument()
  await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
  expect(
    await screen.findByText('Equivalent to 0.08× for 4 M tokens')
  ).toBeInTheDocument()
})
