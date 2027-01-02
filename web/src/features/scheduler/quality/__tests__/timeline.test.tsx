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
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'

import { Timeline } from '../Timeline'
import type { Lane, Snapshot, Replay } from '../types'

const stamp = Date.UTC(2026, 0, 1, 2)
const data: Snapshot = {
  data_id: 'locked',
  source: 'monitor',
  version: 1,
  synced_ms: stamp,
  from_ms: stamp,
  to_ms: stamp + 3600000,
  dual_cadence: true,
  duplicates: 0,
  unmapped: 1,
  valid: 2,
  unknown: 0,
  gaps: ['missing_session'],
  accounts: [
    {
      id: 'A',
      channel_id: 1,
      account_id: 'A',
      actual_model: 'Model',
      historical: false,
    },
  ],
}

function draw(
  estimate = false,
  interval = 600000,
  location?: Snapshot['location']
) {
  const user = userEvent.setup()
  const result: Replay = {
    seq: 1,
    data_id: 'locked',
    digest: 'sample',
    gaps: ['missing_session'],
    rows: [100, 100, 0].map((x, i) => {
      const point = {
        x,
        h: x,
        mode: x === 0 ? 'stop' : 'live',
        why: 'normal',
        fast: 0,
        bad: 0,
        good: 0,
        entered: x === 0,
      }
      const lane: Lane = {
        id: 'A',
        in_monitoring_window: true,
        sent: 0,
        total: -1,
        observed: i !== 1,
        fp_observed: true,
        fingerprint: i === 0,
        current: estimate ? { ...point, p: 100 } : point,
        adjusted: estimate ? { ...point, p: 100 } : point,
      }
      return { at: stamp + i * interval, lanes: [lane] }
    }),
  }
  render(
    <Timeline
      data={
        estimate
          ? { ...data, source: 'lab_estimate', synced_ms: stamp + 1800000 }
          : { ...data, location }
      }
      result={result}
      focus='A'
      zone='Asia/Shanghai'
      example={false}
    />
  )
  return user
}
it('jumps to fingerprint warnings and then to a dual score without implying that a session was switched', async () => {
  const user = draw()
  const jump = screen.getByRole('button', { name: 'Next anomaly' })
  await user.click(jump)
  expect(screen.getByText(/#2 ·/)).toHaveTextContent('10:10:00')
  await user.click(screen.getByRole('button', { name: 'Next Pelican probe' }))
  expect(screen.getByText(/#3 ·/)).toHaveTextContent('10:20:00')
  expect(jump).toBeDisabled()
  expect(screen.getByText(/Confirmed rebindings/)).toHaveTextContent('Unknown')
})
it('explains why the share chart is empty without pretending an unknown share is zero', async () => {
  const user = draw()
  await user.click(screen.getByRole('combobox', { name: 'Chart metric' }))
  await user.click(await screen.findByRole('option', { name: 'Target share' }))
  expect(
    await screen.findByText(
      'Missing plan. Historical shares cannot be reconstructed.'
    )
  ).toBeVisible()
})

it('seeks to the end and returns to the first row without reloading the data', async () => {
  const user = draw()
  const last = screen.getByRole('button', { name: 'Last round' })
  await user.click(last)
  expect(last).toBeDisabled()
  expect(screen.getByText(/#3 ·/)).toHaveTextContent('10:20:00')
  await user.click(screen.getByRole('button', { name: 'First round' }))
  expect(screen.getByRole('button', { name: 'Previous round' })).toBeDisabled()
  expect(screen.getByText(/#1 ·/)).toHaveTextContent('10:00:00')
})

it('displays the equal-baseline time coverage and separates modeled exposure from session evidence', async () => {
  draw(true)
  expect(screen.getByText('Comparable time')).toBeVisible()
  expect(
    screen.getByText('Average target share during low scores')
  ).toBeVisible()
  expect(screen.getByText('Largest target shift (pp)')).toBeVisible()
  expect(screen.getByText(/Confirmed rebindings/)).toHaveTextContent('Unknown')
})

it('can inspect one hour around a moving cursor and return to the entire frozen trace', async () => {
  const user = draw(false, 3600000)
  await user.click(screen.getByRole('button', { name: 'Zoom to one hour' }))
  expect(screen.getByText(/10:00:00 — .*11:00:00/)).toHaveTextContent(
    '2 / 3 Timeline points'
  )
  await user.click(screen.getByRole('button', { name: 'Last round' }))
  expect(screen.getByText(/11:00:00 — .*12:00:00/)).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'Full timeline' }))
  expect(screen.getByText(/10:00:00 — .*12:00:00/)).toBeVisible()
  expect(screen.getByText(/#3 ·/)).toHaveTextContent('12:00:00')
})

it('does not imply a real migration was scheduled in an unbound monitor simulation', () => {
  draw()
  expect(screen.getByText(/Pending migration/)).toHaveTextContent(
    'Pending migration Unknown'
  )
  expect(screen.queryByText(/Paused · pending migration/)).toBeNull()
  expect(screen.getByText(/Simulated pause/)).toBeVisible()
})

it('starts at the verified Pelican row when opened from monitoring', () => {
  draw(false, 600000, { id: 'A', at: stamp + 1200000 })
  expect(screen.getByText(/#3 ·/)).toHaveTextContent('10:20:00')
  expect(screen.getByRole('button', { name: 'Last round' })).toBeDisabled()
})

it('keeps the full time and duration of a simulated pause inside its row on small displays', () => {
  draw()
  const pause = screen.getByRole('button', { name: /Simulated pause/ })
  expect(pause).toHaveClass('max-w-full', 'whitespace-normal')
  expect(pause).toHaveTextContent('10:20:00')
})

it('opens the recorded placement plan separately from the target at the cursor', async () => {
  const user = userEvent.setup()
  const onPlan = vi.fn()
  const state = {
    x: 100,
    h: 100,
    mode: 'live',
    why: 'normal',
    entered: false,
    bad: 0,
    fast: 0,
    good: 1,
  }
  const result: Replay = {
    seq: 2,
    data_id: 'locked',
    digest: 'sample',
    gaps: [],
    rows: [
      {
        at: stamp - 500,
        plan_id: 'outgoing',
        routing_version: 2,
        lanes: [
          {
            id: 'A',
            observed: false,
            planned: 40,
            sent: 0,
            total: 0,
            current: state,
            adjusted: state,
          },
        ],
      },
      {
        at: stamp,
        plan_id: 'incoming',
        routing_version: 3,
        plan_at_ms: stamp,
        overlap: [
          {
            plan_id: 'outgoing',
            routing_version: 2,
            plan_at_ms: stamp - 4000,
            first_ms: stamp + 10,
            last_ms: stamp + 95,
            id: 'A',
            sent: 2,
            planned: 40,
          },
        ],
        lanes: [
          {
            id: 'A',
            observed: false,
            planned: 60,
            sent: 3,
            total: 4,
            current: state,
            adjusted: state,
          },
        ],
      },
    ],
  }
  render(
    <Timeline
      data={{ ...data, from_ms: stamp - 500, source: 'dmit_v2' }}
      result={result}
      focus='A'
      zone='Asia/Shanghai'
      example={false}
      onPlan={onPlan}
    />
  )
  const next = screen.getByRole('button', { name: 'Next plan handover' })
  await user.click(next)
  expect(next).toBeDisabled()
  expect(screen.getByText('Placements under earlier plans')).toBeVisible()
  expect(screen.getByText(/PlanID incoming/)).toBeVisible()
  await user.click(screen.getByRole('button', { name: /PlanID outgoing/ }))
  expect(onPlan).toHaveBeenLastCalledWith({ id: 'outgoing', at: stamp + 10 })
  await user.click(
    screen.getByRole('button', { name: 'Open this dispatch plan' })
  )
  expect(onPlan).toHaveBeenLastCalledWith({ id: 'incoming', at: stamp })
})

it('switches the curve from a score button by keyboard while retaining the selected round', async () => {
  const user = draw()
  const weight = screen.getByRole('button', { name: /Final weight/ })
  const raw = screen.getByRole('button', { name: /Raw score/ })
  expect(weight).toHaveAttribute('aria-pressed', 'true')
  expect(weight).toHaveTextContent('100.00%')
  await user.click(screen.getByRole('button', { name: 'Last round' }))
  raw.focus()
  await user.keyboard('{Enter}')
  expect(raw).toHaveFocus()
  expect(raw).toHaveAttribute('aria-pressed', 'true')
  expect(raw).toHaveTextContent('0.00')
  expect(weight).toHaveAttribute('aria-pressed', 'false')
  expect(weight).toHaveTextContent('0.00%')
  expect(
    screen.getByRole('combobox', { name: 'Chart metric' })
  ).toHaveTextContent('Raw score')
  expect(screen.getByRole('group', { name: 'Raw score x' })).toBeVisible()
  expect(screen.getByText(/#3 ·/)).toHaveTextContent('10:20:00')
})

it('shows missing shares as a dash and allows returning from an empty metric', async () => {
  const user = draw()
  const target = screen.getByRole('button', { name: /Target share/ })
  expect(target).toHaveTextContent('—')
  await user.click(target)
  expect(target).toHaveAttribute('aria-pressed', 'true')
  expect(screen.getByText(/Missing plan/)).toBeVisible()
  await user.click(screen.getByRole('button', { name: /Final weight/ }))
  expect(screen.queryByText(/Missing plan/)).toBeNull()
  expect(screen.getByRole('group', { name: 'Final weight h' })).toBeVisible()
})
