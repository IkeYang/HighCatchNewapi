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
  render,
  screen,
  waitFor,
  fireEvent,
  cleanup,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, it, expect, vi } from 'vitest'

import { read, preview, change } from '../../pools/api'
import type { Pool, Rules } from '../../pools/types'
import type { Policy } from '../../quality/types'
import Strategy from '../Strategy'
import type { View, Settings } from '../types'

vi.mock('../../pools/api', () => ({
  read: vi.fn(),
  preview: vi.fn(),
  change: vi.fn(),
  operationKey: () => 'operation-new',
}))
const balanced: Policy = {
  alpha: 0.5,
  up: 0.7,
  y0: 2,
  y50: 10,
  y80: 35,
  y90: 75,
  top: 95,
  fastOn: true,
  fastX: 20,
  fastN: 1,
  fastCap: 8,
  stopOn: true,
  stopX: 20,
  stopN: 2,
  openN: 2,
  step: 50,
}
const conservative = { ...balanced, alpha: 0.65, step: 35 }
const aggressive = { ...balanced, alpha: 0.4, step: 65 }
const rules: Rules = {
  thresholds: {
    first_pct: 99,
    final_pct: 99.5,
    q_pct: 95,
    cache_pct: 80,
    cache_ideal_pct: 81,
    buffer_pp: 1,
    failure_buffer_pp: 2.4,
  },
  limits: {
    new_pct: 10,
    bad_pct: 0,
    cumulative_pct: [0, 5, 15, 30],
    avoid_consecutive_weak: true,
  },
  weights: { cost: 1, quality: 1, cache: 1, risk_lambda: 0.0006 },
  reserve_bp: 100,
}
const previous = { ...rules, weights: { ...rules.weights, cost: 2 } }
afterEach(() => {
  cleanup()
  vi.resetAllMocks()
})

async function desk(savedRules = rules) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0 } },
  })
  const cfg: Settings = {
    version: 5,
    models: ['M', 'N'],
    group: balanced,
    defaults: { R: balanced, F: balanced, K: balanced },
    enabled: true,
    presets: { balanced, conservative, aggressive, original: balanced },
    profile: 'balanced',
    rule_defaults: rules,
    profile_overrides: {},
    versions: [
      { version: 5, model: '*', policy: balanced, inherit: false },
      { version: 3, model: '*', policy: conservative, inherit: false },
    ],
  }
  const group = {
    pool_id: 'F',
    version: 5,
    defaults: savedRules,
    models: {},
    catalog: [],
  } as unknown as Pool
  const props: View = {
    id: 'F',
    group,
    userId: 7,
    sensitive: true,
    navigateTab: vi.fn(),
    reload: vi.fn(),
    study: vi.fn(),
    followPlan: vi.fn(),
    adjust: vi.fn(),
    locate: vi.fn(),
    name: 'M',
    cfg,
    rows: [],
    update: vi.fn(),
  }
  vi.mocked(read).mockResolvedValue({
    profiles: [
      {
        name: 'conservative',
        weights: { quality: 70, calibrated: 20, economy: 10 },
      },
      {
        name: 'balanced',
        weights: { quality: 35, calibrated: 40, economy: 25 },
      },
      {
        name: 'aggressive',
        weights: { quality: 10, calibrated: 20, economy: 70 },
      },
    ],
  })
  vi.mocked(preview).mockImplementation(async (_, body) => {
    const cmd = body as { operation: string; profile?: string }
    return {
      input_digest: `proof-${cmd.profile ?? cmd.operation}`,
      next:
        cmd.operation === 'rollback'
          ? { policy: conservative, profile: 'conservative', rules: previous }
          : cmd,
      targets: ['M'],
      metrics: {},
      missing_cache: {},
      channels: {},
      steps: [100, 0, 0, 100],
      walk: [
        [100, 8, 0, 0],
        [100, 8, 0, 0],
      ],
    }
  })
  vi.mocked(change).mockResolvedValue({ version: 6 })
  const user = userEvent.setup()
  render(
    <QueryClientProvider client={client}>
      <Strategy {...props} />
    </QueryClientProvider>
  )
  const apply = await screen.findByRole('button', { name: 'Apply to F' })
  await waitFor(() => expect(apply).toBeEnabled())
  return { user, apply, props }
}

it('loads a complete curve on selection, previews without writing and applies once to the selected scope', async () => {
  const { user, apply, props } = await desk()
  await user.click(screen.getByRole('radio', { name: 'Aggressive' }))
  await waitFor(() => expect(apply).toBeEnabled())
  expect(preview).toHaveBeenLastCalledWith(
    '/pools/F/quality/preview',
    {
      operation: 'save',
      model: '*',
      base_version: 5,
      policy: aggressive,
      profile: 'aggressive',
    },
    expect.any(AbortSignal)
  )
  expect(change).not.toHaveBeenCalled()
  await user.click(apply)
  await waitFor(() => expect(props.update).toHaveBeenCalledOnce())
  expect(change).toHaveBeenCalledExactlyOnceWith(
    '/pools/F/quality/policy',
    'put',
    expect.objectContaining({
      operation: 'save',
      model: '*',
      base_version: 5,
      input_digest: 'proof-aggressive',
      policy: aggressive,
      profile: 'aggressive',
    }),
    'operation-new'
  )
  expect(apply).toBeDisabled()
})
it('shows the restored curve and constraints before writing and keeps them on further edits', async () => {
  const { user, apply } = await desk()
  await user.click(
    screen.getByRole('button', { name: 'Restore previous version' })
  )
  await waitFor(() => expect(apply).toBeEnabled())
  await user.click(screen.getByText('Advanced settings'))
  const step = screen.getByRole('spinbutton', { name: 'Recovery step (pp)' })
  expect(step).toHaveValue(35)
  expect(screen.getByRole('spinbutton', { name: 'Cost weight' })).toHaveValue(2)
  fireEvent.change(step, { target: { value: '36' } })
  await waitFor(() => expect(apply).toBeEnabled())
  expect(preview).toHaveBeenLastCalledWith(
    '/pools/F/quality/preview',
    expect.objectContaining({
      operation: 'save',
      rules: previous,
      profile: 'conservative',
      policy: { ...conservative, step: 36 },
    }),
    expect.any(AbortSignal)
  )
  expect(change).not.toHaveBeenCalled()
})
it('keeps each knot slider aligned with the graph and the numeric editor, including a flat segment', async () => {
  const { user, apply } = await desk()
  await user.click(screen.getByText('Advanced settings'))
  // Base UI hides the range input until the browser measures the thumb.
  function slider(name: string) {
    const input = screen
      .getAllByRole('slider', { hidden: true })
      .find((el) => el.getAttribute('aria-label') === name)
    if (!(input instanceof HTMLInputElement)) throw new Error(name)
    return input
  }
  for (const [x, min, max] of [
    [0, 1, 10],
    [50, 2, 35],
    [80, 10, 75],
    [90, 35, 99],
  ]) {
    const input = slider(`C(${x}) %`)
    expect(input).toHaveAttribute('min', String(min))
    expect(input).toHaveAttribute('max', String(max))
    expect(input).toBeEnabled()
  }
  const top = slider('Top · Full weight starts at')
  expect(top).toHaveAttribute('min', '91')
  expect(top).toHaveAttribute('max', '100')
  const mid = slider('C(50) %')
  mid.focus()
  await user.keyboard('{ArrowRight}')
  expect(screen.getByRole('spinbutton', { name: 'C(50) %' })).toHaveValue(11)
  expect(screen.getByRole('slider', { name: 'C(50)' })).toHaveAttribute(
    'aria-valuenow',
    '11'
  )
  const low = screen.getByRole('spinbutton', { name: 'C(0) %' })
  fireEvent.change(low, { target: { value: '11' } })
  fireEvent.change(screen.getByRole('spinbutton', { name: 'C(80) %' }), {
    target: { value: '11' },
  })
  expect(mid).toBeDisabled()
  await waitFor(() => expect(apply).toBeEnabled())
  fireEvent.change(low, { target: { value: '' } })
  expect(low).toHaveAttribute('aria-invalid', 'true')
  expect(apply).toBeDisabled()
  fireEvent.change(low, { target: { value: '5' } })
  expect(mid).toBeEnabled()
  expect(mid).toHaveAttribute('min', '5')
  expect(mid).toHaveAttribute('max', '11')
  expect(change).not.toHaveBeenCalled()
})

it('rejects a decreasing curve, allows undo and hands off the candidate without changing the group', async () => {
  const { user, apply, props } = await desk()
  await user.click(screen.getByText('Advanced settings'))
  fireEvent.change(screen.getByRole('spinbutton', { name: 'C(50) %' }), {
    target: { value: '83' },
  })
  expect(apply).toBeDisabled()
  expect(screen.getByRole('alert')).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'Undo' }))
  await waitFor(() => expect(apply).toBeEnabled())
  await user.click(screen.getByRole('button', { name: 'Replay real history' }))
  expect(props.study).toHaveBeenCalledWith(
    expect.objectContaining({
      model: 'M',
      profile: 'balanced',
      policy: balanced,
      scope: '*',
      version: 5,
    })
  )
  expect(change).not.toHaveBeenCalled()
})

it('rejects cleared values and inconsistent cache constraints without writing any preview', async () => {
  const { user, apply } = await desk()
  await user.click(screen.getByText('Advanced settings'))
  const floor = screen.getByRole('spinbutton', { name: 'Cache floor (%)' })
  fireEvent.change(floor, { target: { value: '' } })
  expect(apply).toBeDisabled()
  expect(
    screen.getByRole('button', { name: 'Save custom scheme' })
  ).toBeDisabled()
  fireEvent.change(floor, { target: { value: '82' } })
  expect(apply).toBeDisabled()
  fireEvent.change(floor, { target: { value: '79' } })
  await waitFor(() => expect(apply).toBeEnabled())
  expect(preview).toHaveBeenLastCalledWith(
    '/pools/F/quality/preview',
    expect.objectContaining({
      rules: { ...rules, thresholds: { ...rules.thresholds, cache_pct: 79 } },
    }),
    expect.any(AbortSignal)
  )
  expect(change).not.toHaveBeenCalled()
})

it('shows saved custom long-term settings and copies them with the curve, preserving the source', async () => {
  const { user } = await desk(previous)
  expect(screen.getAllByText('Custom').length).toBeGreaterThan(0)
  await user.click(screen.getByRole('combobox', { name: 'Target model' }))
  await user.click(await screen.findByRole('option', { name: 'N' }))
  await user.click(screen.getByRole('button', { name: 'Copy to model' }))
  await waitFor(() => expect(change).toHaveBeenCalledOnce())
  expect(change).toHaveBeenCalledWith(
    '/pools/F/quality/policy',
    'put',
    expect.objectContaining({
      model: 'N',
      policy: balanced,
      profile: 'balanced',
      rules: previous,
    }),
    'operation-new'
  )
})

it('makes the compared weight at each knot readable without hovering the curve', async () => {
  const { user } = await desk()
  expect(screen.getByRole('group', { name: 'Score to weight' })).toBeVisible()
  expect(
    screen.getByRole('group', { name: 'Simulated decline and recovery' })
  ).toBeVisible()
  const details = screen.getByText('Smoothed score · Current / Preview')
  await user.click(details)
  expect(screen.getByText('S = 50').nextElementSibling).toHaveTextContent(
    '10% → 10%'
  )
  expect(screen.getByText('S = 95').nextElementSibling).toHaveTextContent(
    '100% → 100%'
  )
  expect(change).not.toHaveBeenCalled()
})
