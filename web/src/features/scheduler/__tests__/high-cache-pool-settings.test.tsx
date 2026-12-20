/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as published by
the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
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

import { HighCachePoolSettings } from '../components/high-cache-pool-settings'
import type { HighCachePoolConfig } from '../types'

const i18n = createInstance()
const config: HighCachePoolConfig = {
  channel_ids: [12],
  probability_percent: 30,
  selection: 'effective_cost',
}
const channels = [
  { id: 12, name: 'Garden' },
  { id: 8, name: 'Duck' },
]
beforeAll(async () => {
  await i18n.init({ lng: 'en', resources: { en }, initAsync: false })
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})
function wrapper(props: { children: ReactNode }) {
  return <I18nextProvider i18n={i18n}>{props.children}</I18nextProvider>
}

it('saves the selected accounts, fractional probability and random mode together', async () => {
  const onSave = vi.fn().mockResolvedValue(undefined)
  render(
    <HighCachePoolSettings
      config={config}
      channels={channels}
      disabled={false}
      onSave={onSave}
    />,
    { wrapper }
  )
  await userEvent.click(
    screen.getByRole('combobox', { name: 'High cache account selection' })
  )
  await userEvent.click(await screen.findByRole('option', { name: '#8 Duck' }))
  await userEvent.keyboard('{Escape}')
  fireEvent.change(screen.getByLabelText('Pool probability a (%)'), {
    target: { value: '27.5' },
  })
  await userEvent.click(
    screen.getByRole('combobox', { name: 'Pool allocation mode' })
  )
  await userEvent.click(
    await screen.findByRole('option', {
      name: 'Uniform random with soft admission',
    })
  )
  await userEvent.click(
    screen.getByRole('button', { name: 'Save high cache pool' })
  )
  await waitFor(() =>
    expect(onSave).toHaveBeenCalledWith({
      channel_ids: [12, 8],
      probability_percent: 27.5,
      selection: 'random',
    })
  )
  expect(
    screen.getByRole('button', { name: 'Save high cache pool' })
  ).toBeDisabled()
})

it.each(['', '-1', '101'])(
  'rejects invalid probability %s without saving',
  async (value) => {
    const onSave = vi.fn()
    render(
      <HighCachePoolSettings
        config={config}
        channels={channels}
        disabled={false}
        onSave={onSave}
      />,
      { wrapper }
    )
    fireEvent.change(screen.getByLabelText('Pool probability a (%)'), {
      target: { value },
    })
    await userEvent.click(
      screen.getByRole('button', { name: 'Save high cache pool' })
    )
    expect(
      await screen.findByText('Enter a probability from 0 to 100 percent')
    ).toBeInTheDocument()
    expect(screen.getByLabelText('Pool probability a (%)')).toHaveAttribute(
      'aria-invalid',
      'true'
    )
    expect(onSave).not.toHaveBeenCalled()
  }
)

it('keeps unsaved edits on refresh and allows retry after a failed save', async () => {
  const onSave = vi
    .fn()
    .mockRejectedValueOnce(new Error('connection unavailable'))
    .mockResolvedValueOnce(undefined)
  const view = render(
    <HighCachePoolSettings
      config={config}
      channels={channels}
      disabled={false}
      onSave={onSave}
    />,
    { wrapper }
  )
  fireEvent.change(screen.getByLabelText('Pool probability a (%)'), {
    target: { value: '0' },
  })
  view.rerender(
    <HighCachePoolSettings
      config={{ ...config, probability_percent: 50 }}
      channels={channels}
      disabled={false}
      onSave={onSave}
    />
  )
  expect(screen.getByLabelText('Pool probability a (%)')).toHaveValue(0)
  await userEvent.click(
    screen.getByRole('button', { name: 'Save high cache pool' })
  )
  expect(await screen.findByRole('alert')).toBeInTheDocument()
  await userEvent.click(
    screen.getByRole('button', { name: 'Save high cache pool' })
  )
  await waitFor(() =>
    expect(onSave).toHaveBeenLastCalledWith({
      ...config,
      probability_percent: 0,
    })
  )
  await waitFor(() =>
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  )
})

it('keeps unavailable saved accounts visible and blocks editing without permission', () => {
  render(
    <HighCachePoolSettings
      config={config}
      channels={[]}
      disabled
      onSave={vi.fn()}
    />,
    { wrapper }
  )
  expect(screen.getByText('Unavailable account #12')).toBeInTheDocument()
  expect(
    screen.getByRole('combobox', { name: 'High cache account selection' })
  ).toBeDisabled()
  expect(screen.getByLabelText('Pool probability a (%)')).toBeDisabled()
  expect(
    screen.getByRole('combobox', { name: 'Pool allocation mode' })
  ).toBeDisabled()
  expect(
    screen.getByRole('button', { name: 'Save high cache pool' })
  ).toBeDisabled()
})

it('supports clearing the pool from the keyboard', async () => {
  const onSave = vi.fn().mockResolvedValue(undefined)
  render(
    <HighCachePoolSettings
      config={config}
      channels={channels}
      disabled={false}
      onSave={onSave}
    />,
    { wrapper }
  )
  await userEvent.click(
    screen.getByRole('combobox', { name: 'High cache account selection' })
  )
  await userEvent.keyboard('{Backspace}{Escape}')
  await userEvent.click(
    screen.getByRole('button', { name: 'Save high cache pool' })
  )
  await waitFor(() =>
    expect(onSave).toHaveBeenCalledWith({ ...config, channel_ids: [] })
  )
})
