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
import { render, screen, within } from '@testing-library/react'
import { expect, it, vi } from 'vitest'

import { Rounds } from '../Rounds'
import type { Lane, State } from '../types'

const gold = Date.UTC(2026, 0, 1, 2)
const fingerprint = gold + 20 * 60_000
const state: State = {
  x: 100,
  h: 100,
  mode: 'live',
  why: 'full',
  fast: 0,
  bad: 0,
  good: 1,
  entered: false,
}

function show(overrides: Partial<Lane>) {
  const lane: Lane = {
    id: 'A',
    observed: false,
    fp_observed: true,
    pelican_ms: gold,
    fingerprint_ms: fingerprint,
    pelican: true,
    fingerprint: false,
    sent: 0,
    total: 0,
    current: state,
    adjusted: state,
    ...overrides,
  }
  render(
    <Rounds
      dualCadence
      accounts={[]}
      rows={[{ at: fingerprint, lanes: [lane] }]}
      focus=''
      selected={0}
      select={vi.fn()}
      zone='Asia/Shanghai'
    />
  )
  const [details, series] = screen.getAllByRole('table')
  return { details: within(details), series: within(series) }
}

it('keeps the last Pelican result separate when only the fingerprint fails', () => {
  const { details, series } = show({})
  expect(details.getByText(/Pelican · Passed/)).toHaveTextContent('10:00:00')
  expect(details.getByText(/Fingerprint · Failed/)).toHaveTextContent(
    '10:20:00'
  )
  expect(details.getByText(/Fingerprint only/)).toHaveTextContent('100.00')
  expect(details.getByText('Alert status unknown')).toBeVisible()
  expect(series.getByText('Fingerprint only')).toBeVisible()
  expect(series.queryByText('100.00')).toBeNull()
})

it('shows a zero at a dual probe and preserves review and alerts overnight', () => {
  const { details, series } = show({
    observed: true,
    pelican: false,
    alert: true,
    review: true,
    in_monitoring_window: false,
    adjusted: { ...state, x: 0, h: 0, mode: 'stop', why: 'severe' },
  })
  expect(details.getByText('Manual review required')).toBeVisible()
  expect(details.getByText('Alert still open')).toBeVisible()
  expect(details.getByText('Overnight break')).toBeVisible()
  expect(series.getByText('0.00')).toBeVisible()
})

it('marks a state update without a valid score separately from a new test', () => {
  const { details, series } = show({
    fp_observed: false,
    state_observed: true,
    adjusted: { ...state, x: undefined, mode: 'unknown', why: 'expired' },
  })
  expect(details.getByText(/No valid score/)).toBeVisible()
  expect(series.getByText('Status update')).toBeVisible()
  expect(series.queryByText('100.00')).toBeNull()
})

it('distinguishes a watch state from an open alert after a fingerprint update', () => {
  const { details } = show({ watch: true, alert: false, review: false })
  expect(details.getByText('Under observation')).toBeVisible()
  expect(details.queryByText('Alert still open')).toBeNull()
})
