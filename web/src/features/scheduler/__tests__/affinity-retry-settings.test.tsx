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

import { AffinityRetrySettings } from '../components/affinity-retry-settings'

const i18n = createInstance()

beforeAll(async () => {
  await i18n.init({ lng: 'en', resources: { en }, initAsync: false })
})

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

function wrapper() {
  return (props: { children: ReactNode }) => (
    <I18nextProvider i18n={i18n}>{props.children}</I18nextProvider>
  )
}

it('saves a changed affinity retry limit through the provided callback', async () => {
  const onSave = vi.fn().mockResolvedValue(undefined)
  render(
    <AffinityRetrySettings retries={10} disabled={false} onSave={onSave} />,
    { wrapper: wrapper() }
  )

  const input = screen.getByLabelText('Additional affinity retries')
  fireEvent.change(input, { target: { value: '3' } })
  await userEvent.click(
    screen.getByRole('button', { name: 'Save affinity retry limit' })
  )

  await waitFor(() => expect(onSave).toHaveBeenCalledWith(3))
  expect(
    screen.getByRole('button', { name: 'Save affinity retry limit' })
  ).toBeDisabled()
})

it('rejects a value outside the server-supported retry range', async () => {
  const onSave = vi.fn().mockResolvedValue(undefined)
  render(
    <AffinityRetrySettings retries={10} disabled={false} onSave={onSave} />,
    { wrapper: wrapper() }
  )

  fireEvent.change(screen.getByLabelText('Additional affinity retries'), {
    target: { value: '11' },
  })
  await userEvent.click(
    screen.getByRole('button', { name: 'Save affinity retry limit' })
  )

  expect(
    await screen.findByText('Enter a whole number from 1 to 10 retries')
  ).toBeInTheDocument()
  expect(onSave).not.toHaveBeenCalled()
})

it('keeps the setting read-only when operation permission is unavailable', () => {
  const onSave = vi.fn()
  render(<AffinityRetrySettings retries={10} disabled onSave={onSave} />, {
    wrapper: wrapper(),
  })

  expect(screen.getByLabelText('Additional affinity retries')).toBeDisabled()
  expect(
    screen.getByRole('button', { name: 'Save affinity retry limit' })
  ).toBeDisabled()
})
