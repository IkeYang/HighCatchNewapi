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
import { fireEvent, render, screen } from '@testing-library/react'
import { it, expect, vi } from 'vitest'

import { TechnicalEvents } from '../TechnicalEvents'

const rows = [1000, 2000, 3000].map((at) => ({ at, lanes: [] }))
it('hides missing evidence and keeps normal placements separate from other routing records', () => {
  const props = { zone: 'UTC', select: vi.fn() }
  const view = render(<TechnicalEvents {...props} result={{ rows }} />)
  expect(view.container).toBeEmptyDOMElement()
  const counts = {
    normal: 20,
    affinity: 5,
    retry: 4,
    rescue: 3,
    canceled: 2,
    shadow: 1,
    other: 0,
    technical: 1,
    recovered: 0,
  }
  view.rerender(<TechnicalEvents {...props} result={{ rows, counts }} />)
  expect(
    screen.getByText('Normal first placements').nextElementSibling
  ).toHaveTextContent('20')
  expect(
    screen.getByText('Existing affinity').nextElementSibling
  ).toHaveTextContent('5')
  expect(
    screen.getByText('Completed on another channel').nextElementSibling
  ).toHaveTextContent('0')
})
it('pages technical failures and selects only the latest round at or before each attempt', () => {
  const select = vi.fn()
  const faults = [500, 1000, 1000, 1500, 1800, 2999].map((at, i) => ({
    at,
    channel_id: i + 10,
    ...(i === 5 ? { recovered_to: 99, completed_ms: 4010 } : {}),
  }))
  render(
    <TechnicalEvents zone='UTC' select={select} result={{ rows, faults }} />
  )
  expect(screen.getByRole('button', { name: /#10/ })).toBeDisabled()
  fireEvent.click(screen.getByRole('button', { name: /#11/ }))
  expect(select).toHaveBeenCalledWith(0)
  expect(screen.queryByText(/#99/)).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Next' }))
  const last = screen.getByRole('button', { name: /#15/ })
  expect(last).toHaveTextContent('#99')
  expect(last).toHaveTextContent('00:00:04')
  fireEvent.click(last)
  expect(select).toHaveBeenLastCalledWith(1)
})
